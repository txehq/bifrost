package bifrost

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/capsohq/bifrost/core/schemas"
	"github.com/tidwall/gjson"
)

// seedreamArkAnswer is Ark's /images/generations answer for a Seedream 5.5 image with one
// reference image: the image's WxH, and usage as Ark reports it.
const seedreamArkAnswer = `{"model":"dola-seedream-5-5-261028","created":1764835200,"data":[{"url":"https://ark-content.example/seedream/1.png","size":"2048x2048"}],"usage":{"generated_images":1,"output_tokens":16384,"total_tokens":16384}}`

// TestModelArkSeedreamAnswersAsBytePlusDoes is TXE-10000: fliq falls back from the byteplus pool
// to Bifrost's built-in modelark provider, which serves BytePlus's own Ark host. For the same
// Seedream generation or edit, modelark (and volcengine, its Volcengine-compatible sibling) sends
// Ark the body byteplus sends, Seedream-only extra params included, and returns the answer
// byteplus returns through the whole pipeline: the same data, size, model and usage
// (generated_images, output_tokens, total_tokens, the request's input images). Red before:
// modelark's ImageGeneration used OpenAI's image handler, which sent OpenAI's body and read
// Ark's usage as OpenAI's, and its ImageEdit was unsupported.
func TestModelArkSeedreamAnswersAsBytePlusDoes(t *testing.T) {
	var mu sync.Mutex
	bodies := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/api/v3/images/generations" {
			http.Error(w, `{"error":{"code":"NotFound","message":"no route `+r.URL.Path+`"}}`, http.StatusNotFound)
			return
		}
		mu.Lock()
		bodies[r.Header.Get("Authorization")] = string(body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, seedreamArkAnswer)
	}))
	t.Cleanup(server.Close)

	providers := []schemas.ModelProvider{schemas.BytePlus, schemas.ModelArk, schemas.Volcengine}
	account := NewMockAccount()
	for _, provider := range providers {
		baseURL := server.URL + "/api/v3" // volcengine and modelark take a base URL that ends in /api/v3
		if provider == schemas.BytePlus {
			baseURL = server.URL // byteplus takes the bare host
		}
		account.AddProviderWithBaseURL(provider, 1, 10, baseURL)
		account.SetKeysForProvider(provider, []schemas.Key{{ID: "k-" + string(provider), Name: string(provider), Value: *schemas.NewSecretVar("ark-" + string(provider)), Weight: 1, Models: []string{"*"}}})
	}
	client, initErr := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewNoOpLogger()})
	if initErr != nil {
		t.Fatalf("Init failed: %v", initErr)
	}
	t.Cleanup(client.Shutdown)

	const model = "dola-seedream-5-5-261028"
	const reference = "https://cdn.example/reference.png"
	extraParams := func() map[string]any {
		return map[string]any{"watermark": false, "optimize_prompt_options": map[string]any{"mode": "standard"}}
	}
	calls := map[string]func(*schemas.BifrostContext, schemas.ModelProvider) (*schemas.BifrostImageGenerationResponse, *schemas.BifrostError){
		"generation": func(ctx *schemas.BifrostContext, provider schemas.ModelProvider) (*schemas.BifrostImageGenerationResponse, *schemas.BifrostError) {
			return client.ImageGenerationRequest(ctx, &schemas.BifrostImageGenerationRequest{
				Provider: provider,
				Model:    model,
				Input:    &schemas.ImageGenerationInput{Prompt: "a lighthouse at dusk"},
				Params: &schemas.ImageGenerationParameters{
					Size:         schemas.Ptr("2048x2048"),
					OutputFormat: schemas.Ptr("png"),
					Background:   schemas.Ptr("transparent"),
					InputImages:  []string{reference},
					ExtraParams:  extraParams(),
				},
			})
		},
		"edit": func(ctx *schemas.BifrostContext, provider schemas.ModelProvider) (*schemas.BifrostImageGenerationResponse, *schemas.BifrostError) {
			return client.ImageEditRequest(ctx, &schemas.BifrostImageEditRequest{
				Provider: provider,
				Model:    model,
				Input:    &schemas.ImageEditInput{Prompt: "make it night", Images: []schemas.ImageInput{{URL: reference}}},
				Params: &schemas.ImageEditParameters{
					Size:         schemas.Ptr("2048x2048"),
					OutputFormat: schemas.Ptr("png"),
					Background:   schemas.Ptr("transparent"),
					ExtraParams:  extraParams(),
				},
			})
		},
	}

	// The answer as the caller reads it, without the fields that name the provider or time the call.
	answer := func(resp *schemas.BifrostImageGenerationResponse) string {
		copied := *resp
		copied.ExtraFields = schemas.BifrostResponseExtraFields{}
		out, err := json.Marshal(copied)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			var wantBody, wantAnswer string
			var wantInputImages int
			for _, provider := range providers {
				ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
				resp, bifrostErr := call(ctx, provider)
				ctx.Cancel()
				if bifrostErr != nil {
					t.Fatalf("%s: %+v", provider, bifrostErr.Error)
				}
				mu.Lock()
				body := bodies["Bearer ark-"+string(provider)]
				mu.Unlock()
				got := answer(resp)
				if provider == schemas.BytePlus {
					// The reference: Ark's body, and Ark's members and usage on the answer.
					if gjson.Get(body, "background").String() != "transparent" || gjson.Get(body, "output_format").String() != "png" ||
						gjson.Get(body, "image").String() != reference && gjson.Get(body, "image.0").String() != reference ||
						gjson.Get(body, "watermark").Type != gjson.False || gjson.Get(body, "optimize_prompt_options.mode").String() != "standard" {
						t.Fatalf("byteplus sent %s, want Ark's body with the reference image and the Seedream-only fields", body)
					}
					if resp.ImageGenerationResponseParameters == nil || resp.Size != "2048x2048" || len(resp.Data) != 1 || resp.Usage == nil ||
						resp.Usage.OutputImages == nil || *resp.Usage.OutputImages != 1 || resp.Usage.OutputTokens != 16384 || resp.Usage.TotalTokens != 16384 ||
						resp.Usage.NumInputImages != 1 {
						t.Fatalf("byteplus answered %s (input images %d), want Ark's image, size and usage", got, numInputImages(resp))
					}
					wantBody, wantAnswer, wantInputImages = body, got, numInputImages(resp)
					continue
				}
				if body != wantBody {
					t.Errorf("%s sent Ark\n%s\nbyteplus sent\n%s", provider, body, wantBody)
				}
				if got != wantAnswer || numInputImages(resp) != wantInputImages {
					t.Errorf("%s answered\n%s (input images %d)\nbyteplus answered\n%s (input images %d)", provider, got, numInputImages(resp), wantAnswer, wantInputImages)
				}
				if resp.ExtraFields.Provider != provider {
					t.Errorf("%s's answer names provider %q", provider, resp.ExtraFields.Provider)
				}
			}
		})
	}

	// Seedream's group generation is asked for through n alone (TXE-7304): its own extra param is
	// refused on every Ark host the same way, before a key is chosen and with nothing sent to Ark.
	t.Run("group generation through its extra param", func(t *testing.T) {
		var want *schemas.BifrostError
		for _, provider := range providers {
			mu.Lock()
			clear(bodies)
			mu.Unlock()
			ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
			_, bifrostErr := client.ImageGenerationRequest(ctx, &schemas.BifrostImageGenerationRequest{
				Provider: provider,
				Model:    model,
				Input:    &schemas.ImageGenerationInput{Prompt: "a lighthouse at dusk"},
				Params:   &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"sequential_image_generation": "auto"}},
			})
			ctx.Cancel()
			if bifrostErr == nil || bifrostErr.Error == nil {
				t.Fatalf("%s accepted sequential_image_generation as an extra param", provider)
			}
			mu.Lock()
			sent := len(bodies)
			mu.Unlock()
			if sent != 0 {
				t.Errorf("%s sent the refused request to Ark", provider)
			}
			if want == nil {
				want = bifrostErr
				continue
			}
			if bifrostErr.ExtraFields.ErrorType != want.ExtraFields.ErrorType || bifrostErr.Error.Message != want.Error.Message {
				t.Errorf("%s refused it as %q %q, byteplus as %q %q", provider, bifrostErr.ExtraFields.ErrorType, bifrostErr.Error.Message, want.ExtraFields.ErrorType, want.Error.Message)
			}
		}
	})
}

func numInputImages(resp *schemas.BifrostImageGenerationResponse) int {
	if resp.Usage == nil {
		return 0
	}
	return resp.Usage.NumInputImages
}
