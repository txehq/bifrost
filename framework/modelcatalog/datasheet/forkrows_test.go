package datasheet

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/capsohq/bifrost/core/schemas"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// upstreamFliqRowsSnapshotPath holds the upstream datasheet rows of every model in fliqModels, and
// every upstream row of a model forkRows names, under any provider and mode.
const upstreamFliqRowsSnapshotPath = "testdata/upstream_fliq_rows.json"

type upstreamFliqRowsSnapshot struct {
	Source  string                     `json:"source"`
	Fetched string                     `json:"fetched"`
	Rows    map[string]json.RawMessage `json:"rows"`
}

// fliqModel is a model fliq sells or will sell, under the provider and the name Bifrost receives
// it (txe tokun/internal/sitecatalog/data/fliq.json: upstream_model, else api_model), with the
// request types it is sold for and the official prices its row must carry.
type fliqModel struct {
	provider     schemas.ModelProvider
	model        string
	requestTypes []schemas.RequestType
	official     map[string]float64 // cost key (the row's JSON name) to the official price
	source       string             // where the official prices were read, and when
}

var (
	video      = []schemas.RequestType{schemas.VideoGenerationRequest}
	imageGen   = []schemas.RequestType{schemas.ImageGenerationRequest}
	imageEdits = []schemas.RequestType{schemas.ImageGenerationRequest, schemas.ImageEditRequest}
	imageTasks = []schemas.RequestType{schemas.ImageGenerationTaskRequest, schemas.ImageEditTaskRequest}
)

const (
	byteplusPricing   = "ai.byteplus.com/ark/region:ap-southeast-1/docs/model-pricing.md, read 2026-11-30"
	modelarkPricing   = "ai.byteplus.com/ark/region:ap-southeast-1/docs/model-pricing.md, read 2026-12-04"
	geminiPricing     = "aistudio.google.com/docs/pricing, read 2026-11-30 (research TXE-9104 §4.2)"
	openaiPricing     = "developers.openai.com/api/docs/pricing, read 2026-11-30 (research TXE-9104 §4.1)"
	vertexPricing     = "cloud.google.com/vertex-ai/generative-ai/pricing (model-garden/pricing, Veo), read 2026-11-30 (research TXE-9104 §4.2); video with audio"
	klingPricing      = "kling.ai/document-api/pricing/base/video, Balance view, read 2026-11-30 (research TXE-9104 §4.3)"
	klingImagePricing = "kling.ai/document-api/pricing/base/image, Balance view, read 2026-11-30 (research TXE-9104 §4.3)"
)

// gptImagePrices are gpt-image-2.6's and 2.5's per-token prices, the same for sunburst and flare.
var gptImagePrices = map[string]float64{
	"input_cost_per_token":              5e-06,
	"cache_read_input_token_cost":       1.25e-06,
	"input_cost_per_image_token":        8e-06,
	"cache_read_input_image_token_cost": 2e-06,
	"output_cost_per_image_token":       3e-05,
}

// fliqModels is every model fliq sells or will sell on Google, OpenAI, Vertex, BytePlus and the
// Jimeng proxy (TXE-9111), Kling's video models (TXE-9110) and Kling's image models (TXE-9122).
var fliqModels = []fliqModel{
	{schemas.Kling, "kling-image-4.0", imageTasks, map[string]float64{
		"input_cost_per_image": 0.003, "output_cost_per_image_2K": 0.063, "output_cost_per_image_4K": 0.094, "output_cost_per_image_8K": 0.157,
	}, klingImagePricing},
	{schemas.Kling, "kling-image-4.0-long", imageTasks, map[string]float64{
		"output_cost_per_image_webpage_1K": 0.549, "output_cost_per_image_webpage_2K": 0.596,
		"output_cost_per_image_ecommerce_short_1K": 0.235, "output_cost_per_image_ecommerce_short_2K": 0.282,
		"output_cost_per_image_ecommerce_medium_1K": 0.470, "output_cost_per_image_ecommerce_medium_2K": 0.549,
		"output_cost_per_image_ecommerce_long_1K": 0.784, "output_cost_per_image_ecommerce_long_2K": 0.862,
	}, klingImagePricing},
	{schemas.Kling, "kling-image-v3", imageTasks, map[string]float64{"output_cost_per_image": 0.028}, klingImagePricing},
	{schemas.Kling, "kling-image-v3-omni", imageTasks, map[string]float64{
		"output_cost_per_image_1K": 0.028, "output_cost_per_image_2K": 0.028, "output_cost_per_image_4K": 0.056,
	}, klingImagePricing},
	{schemas.Kling, "kling-image-o1", imageTasks, map[string]float64{"output_cost_per_image": 0.028}, klingImagePricing},
	{schemas.Kling, "kling-image-v2-1", imageTasks, map[string]float64{
		"output_cost_per_image": 0.014, "output_cost_per_image_with_input_images": 0.028, "output_cost_per_image_with_multiple_input_images": 0.056,
	}, klingImagePricing},
	{schemas.BytePlus, "dreamina-seedance-2-5-260628", video, map[string]float64{"output_cost_per_video_token": 1.07e-05}, byteplusPricing},
	{schemas.BytePlus, "dreamina-seedance-2-5-flash-261115", video, map[string]float64{"output_cost_per_video_token": 7e-06}, byteplusPricing},
	{schemas.BytePlus, "jimeng-video-seedance-2.5-flash", video, map[string]float64{"output_cost_per_video_token": 7e-06}, byteplusPricing},
	{schemas.BytePlus, "dreamina-seedance-2-0-260128", video, map[string]float64{"output_cost_per_video_token": 7e-06}, byteplusPricing},
	{schemas.BytePlus, "dreamina-seedance-2-0-fast-260128", video, map[string]float64{"output_cost_per_video_token": 5.6e-06}, byteplusPricing},
	{schemas.BytePlus, "dreamina-seedance-2-0-mini-260615", video, map[string]float64{"output_cost_per_video_token": 3.5e-06}, byteplusPricing},
	// fliq's official-API fallback (TXE-10000): the same Seedance and Seedream models under their
	// official ids on the modelark provider, priced from byteplus's rows.
	{schemas.ModelArk, "dreamina-seedance-2-5-260628", video, map[string]float64{"output_cost_per_video_token": 1.07e-05}, modelarkPricing},
	{schemas.ModelArk, "dreamina-seedance-2-5-flash-261115", video, map[string]float64{"output_cost_per_video_token": 7e-06}, modelarkPricing},
	{schemas.ModelArk, "dreamina-seedance-2-0-260128", video, map[string]float64{"output_cost_per_video_token": 7e-06}, modelarkPricing},
	{schemas.ModelArk, "dreamina-seedance-2-0-fast-260128", video, map[string]float64{"output_cost_per_video_token": 5.6e-06}, modelarkPricing},
	{schemas.ModelArk, "dreamina-seedance-2-0-mini-260615", video, map[string]float64{"output_cost_per_video_token": 3.5e-06}, modelarkPricing},
	{schemas.ModelArk, "dola-seedream-5-5-261028", imageEdits, map[string]float64{
		"output_cost_per_image_1K": 0.02, "output_cost_per_image_2K": 0.035, "output_cost_per_image_4K": 0.079, "input_cost_per_image": 0.008,
	}, modelarkPricing},
	{schemas.ModelArk, "dola-seedream-5-0-pro-260628", imageEdits, map[string]float64{
		"output_cost_per_image_1K": 0.045, "output_cost_per_image_2K": 0.09, "input_cost_per_image": 0.003, "free_input_images": 1,
	}, modelarkPricing},
	{schemas.ModelArk, "dola-seedream-5-0-flash-260915", imageEdits, map[string]float64{"output_cost_per_image": 0.018}, modelarkPricing},
	{schemas.ModelArk, "seedream-5-0-lite-260128", imageEdits, map[string]float64{"output_cost_per_image": 0.035}, modelarkPricing},
	{"jimeng", "jimeng-image-5.5", imageGen, map[string]float64{
		"output_cost_per_image_1K": 0.02, "output_cost_per_image_2K": 0.035, "output_cost_per_image_4K": 0.079, "input_cost_per_image": 0.008,
	}, byteplusPricing},
	{"jimeng", "jimeng-image-5.0-pro", imageGen, map[string]float64{
		"output_cost_per_image_1K": 0.045, "output_cost_per_image_2K": 0.09, "input_cost_per_image": 0.003, "free_input_images": 1,
	}, byteplusPricing},
	{"jimeng", "jimeng-image-5.0-flash", imageGen, map[string]float64{"output_cost_per_image": 0.018}, byteplusPricing},
	{"jimeng", "jimeng-image-5.0-lite", imageGen, map[string]float64{"output_cost_per_image": 0.035}, byteplusPricing},
	{schemas.Gemini, "gemini-nano-banana-2.1", imageEdits, map[string]float64{"input_cost_per_token": 1.5e-06, "output_cost_per_image_token": 3e-05}, geminiPricing},
	{schemas.Gemini, "gemini-3.1-flash-image", imageEdits, map[string]float64{"input_cost_per_token": 5e-07, "output_cost_per_image_token": 6e-05}, geminiPricing},
	{schemas.Gemini, "gemini-3.1-flash-lite-image", imageEdits, map[string]float64{"input_cost_per_token": 2.5e-07, "output_cost_per_image_token": 3e-05}, geminiPricing},
	{schemas.Gemini, "gemini-3-pro-image", imageEdits, map[string]float64{"input_cost_per_token": 2e-06, "output_cost_per_image_token": 1.2e-04}, geminiPricing},
	{schemas.Gemini, "gemini-omni-1.2-flash", video, map[string]float64{"input_cost_per_token": 1.5e-06, "output_cost_per_video_token": 1.2e-05}, geminiPricing},
	{schemas.OpenAI, "gpt-image-2.6-sunburst", imageEdits, gptImagePrices, openaiPricing},
	{schemas.OpenAI, "gpt-image-2.6-flare", imageEdits, gptImagePrices, openaiPricing},
	{schemas.OpenAI, "gpt-image-2.5-sunburst", imageEdits, gptImagePrices, openaiPricing},
	{schemas.OpenAI, "gpt-image-2.5-flare", imageEdits, gptImagePrices, openaiPricing},
	{schemas.Vertex, "veo-3.1-generate-001", video, map[string]float64{"output_cost_per_second": 0.4, "output_cost_per_second_4k": 0.6}, vertexPricing},
	{schemas.Vertex, "veo-3.1-fast-generate-001", video, map[string]float64{"output_cost_per_second": 0.1, "output_cost_per_second_1080p": 0.12, "output_cost_per_second_4k": 0.3}, vertexPricing},
	{schemas.Vertex, "veo-3.1-lite-generate-001", video, map[string]float64{"output_cost_per_second": 0.05, "output_cost_per_second_1080p": 0.08}, vertexPricing},
	{schemas.Kling, "kling-4.0", video, map[string]float64{
		"output_cost_per_video_per_second_720p": 0.157, "output_cost_per_video_per_second_1080p": 0.235, "output_cost_per_video_per_second_4k": 0.549,
		"output_cost_per_video_per_second_720p_video_in": 0.094, "output_cost_per_video_per_second_1080p_video_in": 0.141, "output_cost_per_video_per_second_4k_video_in": 0.329,
		"output_cost_per_video_per_second_1080p_hdr": 0.047, "output_cost_per_video_per_second_4k_hdr": 0.078, "input_video_minimum_billed_seconds_per_output_second": 1,
	}, klingPricing},
	{schemas.Kling, "kling-4.0-flash", video, map[string]float64{
		"output_cost_per_video_per_second_720p": 0.094, "output_cost_per_video_per_second_720p_video_in": 0.063, "input_video_minimum_billed_seconds_per_output_second": 1,
	}, klingPricing},
	{schemas.Kling, "kling-3.0-turbo", video, map[string]float64{"output_cost_per_video_per_second_720p": 0.112, "output_cost_per_video_per_second_1080p": 0.14}, klingPricing},
	{schemas.Kling, "kling-3.0", video, map[string]float64{
		"output_cost_per_video_per_second_720p": 0.084, "output_cost_per_video_per_second_1080p": 0.112, "output_cost_per_video_per_second_4k": 0.42,
		"output_cost_per_video_per_second_720p_audio": 0.126, "output_cost_per_video_per_second_1080p_audio": 0.168, "output_cost_per_video_per_second_4k_audio": 0.42,
	}, klingPricing},
	{schemas.Kling, "kling-3.0-omni", video, map[string]float64{
		"output_cost_per_video_per_second_720p": 0.084, "output_cost_per_video_per_second_1080p": 0.112, "output_cost_per_video_per_second_4k": 0.42,
		"output_cost_per_video_per_second_720p_audio": 0.112, "output_cost_per_video_per_second_1080p_audio": 0.14, "output_cost_per_video_per_second_4k_audio": 0.42,
		"output_cost_per_video_per_second_720p_video_in": 0.126, "output_cost_per_video_per_second_1080p_video_in": 0.168, "output_cost_per_video_per_second_4k_video_in": 0.42,
	}, klingPricing},
	{schemas.Kling, "kling-o1", video, map[string]float64{
		"output_cost_per_video_per_second_720p": 0.084, "output_cost_per_video_per_second_1080p": 0.112,
		"output_cost_per_video_per_second_720p_video_in": 0.126, "output_cost_per_video_per_second_1080p_video_in": 0.168,
	}, klingPricing},
	{schemas.Kling, "kling-2.6", video, map[string]float64{
		"output_cost_per_video_per_second_720p": 0.042, "output_cost_per_video_per_second_1080p": 0.07,
		"output_cost_per_video_per_second_1080p_audio": 0.14, "output_cost_per_video_per_second_1080p_audio_voice": 0.168,
	}, klingPricing},
	{schemas.Kling, "kling-2.5-turbo", video, map[string]float64{"output_cost_per_video_per_second_720p": 0.042, "output_cost_per_video_per_second_1080p": 0.07}, klingPricing},
}

// fliqAnswer is an answer of the shape the vendor returns for a request of requestType: video
// tokens where the vendor reports them, a rendered length and size for Veo, image tokens for
// Gemini and OpenAI, and one delivered image at 2K for the Jimeng proxy, which reports no usage.
func fliqAnswer(m fliqModel, requestType schemas.RequestType) *schemas.BifrostResponse {
	extra := schemas.BifrostResponseExtraFields{RequestType: requestType, RoutingInfo: routingInfoFor(m.provider, m.model)}
	switch {
	case requestType == schemas.VideoGenerationRequest && m.provider == schemas.Kling:
		// Kling's task object: the clip's duration and Units, no size (core/providers/kling).
		return &schemas.BifrostResponse{VideoGenerationResponse: &schemas.BifrostVideoGenerationResponse{
			Status: schemas.VideoStatusCompleted, Seconds: schemas.Ptr("5.1"),
			Usage:  &schemas.VideoUsage{OutputSeconds: schemas.Ptr(5.1), VendorCost: &schemas.VendorCost{Amount: 3.5, Unit: schemas.VendorCostUnitUnit}},
			Videos: []schemas.VideoOutput{{ContentType: "video/mp4"}}, ExtraFields: extra,
		}}
	case requestType == schemas.VideoGenerationRequest && m.provider == schemas.Vertex:
		return &schemas.BifrostResponse{VideoGenerationResponse: &schemas.BifrostVideoGenerationResponse{
			Status: schemas.VideoStatusCompleted, Seconds: schemas.Ptr("8"), Size: "1280x720",
			Videos: []schemas.VideoOutput{{ContentType: "video/mp4"}}, ExtraFields: extra,
		}}
	case requestType == schemas.VideoGenerationRequest:
		return &schemas.BifrostResponse{VideoGenerationResponse: &schemas.BifrostVideoGenerationResponse{
			Status: schemas.VideoStatusCompleted, Usage: &schemas.VideoUsage{OutputTokens: schemas.Ptr(108900), InputTokens: schemas.Ptr(1210)},
			Videos: []schemas.VideoOutput{{ContentType: "video/mp4"}}, ExtraFields: extra,
		}}
	case requestType == schemas.ImageGenerationTaskRequest || requestType == schemas.ImageEditTaskRequest:
		// Kling's image task create: billed for the image it asks for, at the 2K tier every Kling
		// image model offers; Kling reports nothing at submission.
		params := &schemas.ImageGenerationResponseParameters{Resolution: "2K"}
		if m.model == "kling-image-4.0-long" {
			params.LongImageSkill = "webpage"
		}
		return &schemas.BifrostResponse{ImageTaskResponse: &schemas.BifrostImageTaskResponse{
			Status: schemas.VideoStatusQueued, Data: []schemas.TaskArtifact{}, BilledImages: 1,
			BilledParameters: params, ExtraFields: extra,
		}}
	case m.provider == "jimeng":
		return &schemas.BifrostResponse{ImageGenerationResponse: &schemas.BifrostImageGenerationResponse{
			Data:                              []schemas.ImageData{{URL: "https://example.invalid/1.png"}},
			ImageGenerationResponseParameters: &schemas.ImageGenerationResponseParameters{Size: "2048x2048"},
			ExtraFields:                       extra,
		}}
	case m.provider == schemas.ModelArk:
		// Ark's Seedream answer through byteplus's converter (core/providers/byteplus
		// ToBifrostImageUsage): one image at 2K from one reference image, with Ark's usage.
		return &schemas.BifrostResponse{ImageGenerationResponse: &schemas.BifrostImageGenerationResponse{
			Data:                              []schemas.ImageData{{URL: "https://example.invalid/1.png"}},
			ImageGenerationResponseParameters: &schemas.ImageGenerationResponseParameters{Size: "2048x2048"},
			Usage: &schemas.ImageUsage{
				OutputTokens: 16384, TotalTokens: 16384, OutputImages: schemas.Ptr(1), NumInputImages: 1,
				OutputTokensDetails: &schemas.ImageTokenDetails{NImages: 1, ImageTokens: 16384},
			},
			ExtraFields: extra,
		}}
	default:
		return &schemas.BifrostResponse{ImageGenerationResponse: &schemas.BifrostImageGenerationResponse{
			Data:        []schemas.ImageData{{URL: "https://example.invalid/1.png"}},
			Usage:       &schemas.ImageUsage{InputTokens: 300, OutputTokens: 1120, TotalTokens: 1420},
			ExtraFields: extra,
		}}
	}
}

// fliqStore is a store loaded the way the gateway loads the datasheet: the committed upstream
// rows with the fork's corrections to them (applyUpstreamRateCorrections), through datasheetRows,
// which adds the fork's rows.
func fliqStore(t *testing.T) (*Store, upstreamFliqRowsSnapshot) {
	t.Helper()
	if source := os.Getenv("UPSTREAM_DATASHEET_FILE"); source != "" {
		writeUpstreamFliqRowsSnapshot(t, source)
	}
	raw, err := os.ReadFile(upstreamFliqRowsSnapshotPath)
	require.NoError(t, err)
	var snapshot upstreamFliqRowsSnapshot
	require.NoError(t, json.Unmarshal(raw, &snapshot))
	entries := make(map[string]Entry, len(snapshot.Rows))
	for key, row := range snapshot.Rows {
		var entry Entry
		require.NoError(t, json.Unmarshal(row, &entry), key)
		entries[key] = entry
	}
	applyUpstreamRateCorrections(entries)
	s := testStoreWithPricing(nil)
	rows, _ := datasheetRows(entries)
	s.applyPricingRows(rows)
	return s, snapshot
}

// TestEveryFliqModelResolvesAPrice is TXE-9111's acceptance: every model fliq sells or will sell
// resolves Priced for each request type it is sold for, through the lookup the unpriced-model
// budget gate reads (PriceStatus, plugins/governance/unpricedbudget.go), so a request under a
// dollar budget is never refused with model_unpriced; the answer the vendor returns prices above
// $0; and the resolved row carries the official prices.
//
// Regenerate the snapshot from a datasheet downloaded by hand (tests run offline):
//
//	curl -sSL -o /tmp/datasheet.json https://getbifrost.ai/datasheet
//	UPSTREAM_DATASHEET_FILE=/tmp/datasheet.json UPSTREAM_DATASHEET_FETCHED=YYYY-MM-DD go test ./modelcatalog/datasheet/ -run TestEveryFliqModelResolvesAPrice
func TestEveryFliqModelResolvesAPrice(t *testing.T) {
	s, _ := fliqStore(t)
	for _, m := range fliqModels {
		for _, requestType := range m.requestTypes {
			t.Run(string(m.provider)+"/"+m.model+"/"+string(requestType), func(t *testing.T) {
				require.Equal(t, Priced, s.PriceStatus(m.provider, m.model, requestType, nil), "the budget gate would refuse it with model_unpriced")
				assert.Greater(t, s.CalculateCost(fliqAnswer(m, requestType), nil), 0.0, "the vendor's answer prices at $0")

				row := s.resolvePricing(routingInfoFor(m.provider, m.model), requestType, LookupScopes{})
				require.NotNil(t, row)
				encoded, err := json.Marshal(row)
				require.NoError(t, err)
				var fields map[string]any
				require.NoError(t, json.Unmarshal(encoded, &fields))
				for key, want := range m.official {
					got, ok := fields[key].(float64)
					if assert.True(t, ok, "the row carries no %s; official %g (%s)", key, want, m.source) {
						assert.InDelta(t, want, got, want*1e-9, "%s: official %g (%s)", key, want, m.source)
					}
				}
			})
		}
	}
}

// TestEveryForkRowIsAFliqModel keeps forkRows to the rows TXE-9111's acceptance proves: each one
// is a model in fliqModels, on the provider it is filed under or one priced from that provider's
// rows (modelark from byteplus's), with its evidence written.
func TestEveryForkRowIsAFliqModel(t *testing.T) {
	for _, f := range forkRows {
		row := f.row()
		assert.NotEmpty(t, strings.TrimSpace(f.evidence), "%s/%s has no evidence", row.Provider, row.Model)
		assert.True(t, slices.ContainsFunc(fliqModels, func(m fliqModel) bool {
			return datasheetProviderOf(m.provider) == row.Provider && m.model == row.Model
		}), "%s/%s is not in fliqModels", row.Provider, row.Model)
	}
}

// datasheetProviderOf is the provider the datasheet files provider's rows under.
func datasheetProviderOf(provider schemas.ModelProvider) string {
	if name, ok := datasheetProviderNames[provider]; ok {
		return name
	}
	return string(provider)
}

// TestForkRowsAreMissingUpstream takes a fork row out once upstream publishes the same model,
// provider and mode: from then on upstream's row is the one used (datasheetRows), and the fork row
// does nothing. It reads the committed snapshot, which holds every upstream row of a model a fork
// row names.
func TestForkRowsAreMissingUpstream(t *testing.T) {
	_, snapshot := fliqStore(t)
	upstream := map[string]string{}
	for key, raw := range snapshot.Rows {
		var entry Entry
		require.NoError(t, json.Unmarshal(raw, &entry), key)
		row := convertEntryToTablePricing(key, entry)
		upstream[makeKey(row.Model, row.Provider, row.Mode)] = key
	}
	for _, f := range forkRows {
		row := f.row()
		if key, published := upstream[makeKey(row.Model, row.Provider, row.Mode)]; published {
			t.Errorf("upstream now publishes %s (snapshot fetched %s), the row forkRows adds for %s/%s in %s: remove the fork row, and check upstream's prices against its evidence", key, snapshot.Fetched, row.Provider, row.Model, row.Mode)
		}
	}
}

// TestForkRowsGiveWayToUpstream: a fork row joins the datasheet only where upstream has no row of
// the same model, provider and mode, so a row upstream publishes later is the one priced.
func TestForkRowsGiveWayToUpstream(t *testing.T) {
	upstreamRate := 8e-06
	rows, added := datasheetRows(map[string]Entry{
		"byteplus/dreamina-seedance-2-5-flash-261115": {Provider: "byteplus", Mode: "video_generation", Options: Options{OutputCostPerVideoToken: &upstreamRate}},
		"gemini/gemini-omni-1.2-flash":                {Provider: "gemini", Mode: "chat", Options: Options{OutputCostPerToken: schemas.Ptr(9e-06)}},
	})
	assert.NotContains(t, added, "byteplus/dreamina-seedance-2-5-flash-261115 video_generation")
	assert.Contains(t, added, "gemini/gemini-omni-1.2-flash video_generation", "a row upstream files in another mode does not cover the fork's")
	var flash, omniModes []string
	for _, row := range rows {
		switch row.Model {
		case "dreamina-seedance-2-5-flash-261115":
			flash = append(flash, row.Provider+" "+row.Mode)
			assert.Equal(t, upstreamRate, *row.OutputCostPerVideoToken, "upstream's row is the one kept")
		case "gemini-omni-1.2-flash":
			omniModes = append(omniModes, row.Mode)
		}
	}
	assert.Equal(t, []string{"byteplus video_generation"}, flash)
	assert.ElementsMatch(t, []string{"chat", "video_generation"}, omniModes)
}

// TestProxyNameRowsPriceButAreNotListed: a name only the Jimeng proxy serves is priced under the
// provider the proxy is configured as (TestEveryFliqModelResolvesAPrice), and is offered neither
// as one of that provider's models nor as a base model, so a deployment that calls BytePlus itself
// is not shown a name BytePlus refuses. The fork's rows for official ids are listed like upstream's.
func TestProxyNameRowsPriceButAreNotListed(t *testing.T) {
	s, _ := fliqStore(t)
	baseModels := s.DistinctBaseModelNames()
	for _, f := range forkRows {
		row := f.row()
		provider := schemas.ModelProvider(row.Provider)
		listed := slices.Contains(s.DatasheetModelsForProvider(provider), row.Model)
		assert.Equal(t, !f.proxyName, listed, "%s/%s listed", row.Provider, row.Model)
		if f.proxyName {
			assert.Equal(t, row.Model, s.BaseModelName(row.Model), "%s/%s is indexed under a base model", row.Provider, row.Model)
		} else {
			assert.Contains(t, baseModels, row.BaseModel, "%s/%s's base model is not listed", row.Provider, row.Model)
		}
	}
	assert.Contains(t, s.DatasheetModelsForProvider(schemas.BytePlus), "dreamina-seedance-2-5-260628", "upstream's rows are still listed")
}

func writeUpstreamFliqRowsSnapshot(t *testing.T, source string) {
	t.Helper()
	raw, err := os.ReadFile(source)
	require.NoError(t, err)
	var datasheet map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &datasheet))
	wanted := map[string]bool{}
	for _, m := range fliqModels {
		wanted[datasheetProviderOf(m.provider)+"|"+m.model] = true
	}
	forkModels := map[string]bool{}
	for _, f := range forkRows {
		forkModels[f.model] = true
	}
	rows := map[string]json.RawMessage{}
	for _, key := range sortedKeys(datasheet) {
		var entry Entry
		if json.Unmarshal(datasheet[key], &entry) != nil {
			continue
		}
		row := convertEntryToTablePricing(key, entry)
		if wanted[row.Provider+"|"+row.Model] || forkModels[row.Model] {
			rows[key] = datasheet[key]
		}
	}
	out, err := json.MarshalIndent(upstreamFliqRowsSnapshot{
		Source:  "https://getbifrost.ai/datasheet",
		Fetched: os.Getenv("UPSTREAM_DATASHEET_FETCHED"),
		Rows:    rows,
	}, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Clean(upstreamFliqRowsSnapshotPath), append(out, '\n'), 0o644))
	t.Logf("wrote %d upstream rows to %s", len(rows), upstreamFliqRowsSnapshotPath)
}
