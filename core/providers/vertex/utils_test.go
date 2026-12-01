package vertex

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bytedance/sonic"
	"github.com/capsohq/bifrost/core/providers/anthropic"
	"github.com/capsohq/bifrost/core/providers/gemini"
	providerUtils "github.com/capsohq/bifrost/core/providers/utils"
	"github.com/capsohq/bifrost/core/schemas"
	"github.com/tidwall/gjson"
	"github.com/valyala/fasthttp"
	"golang.org/x/oauth2"
)

func TestGetVertexAPIHost(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		region   string
		expected string
	}{
		{
			name:     "global endpoint",
			region:   "global",
			expected: "aiplatform.googleapis.com",
		},
		{
			name:     "us multi-region pool endpoint",
			region:   "us",
			expected: "aiplatform.us.rep.googleapis.com",
		},
		{
			name:     "eu multi-region pool endpoint",
			region:   "eu",
			expected: "aiplatform.eu.rep.googleapis.com",
		},
		{
			name:     "single region endpoint",
			region:   "us-central1",
			expected: "us-central1-aiplatform.googleapis.com",
		},
		{
			name:     "single european region endpoint",
			region:   "europe-west1",
			expected: "europe-west1-aiplatform.googleapis.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			actual := getVertexAPIHost(tt.region)
			if actual != tt.expected {
				t.Fatalf("expected %q, got %q", tt.expected, actual)
			}
		})
	}
}

func TestVertexGeminiImageURLSchemesAllowGCS(t *testing.T) {
	result, err := gemini.ToGeminiChatCompletionRequestWithImageURLSchemes(nil, &schemas.BifrostChatRequest{
		Model: "gemini-3-flash-preview",
		Input: []schemas.ChatMessage{
			{
				Role: schemas.ChatMessageRoleUser,
				Content: &schemas.ChatMessageContent{
					ContentBlocks: []schemas.ChatContentBlock{
						{
							Type: schemas.ChatContentBlockTypeImage,
							ImageURLStruct: &schemas.ChatInputImage{
								URL: "gs://my-bucket/xxx.png",
							},
						},
					},
				},
			},
		},
	}, geminiImageURLSchemes...)
	if err != nil {
		t.Fatalf("expected Vertex Gemini schemes to allow gs:// image URLs, got: %v", err)
	}
	if len(result.Contents) != 1 || len(result.Contents[0].Parts) != 1 || result.Contents[0].Parts[0].FileData == nil {
		t.Fatalf("expected one fileData part, got %#v", result.Contents)
	}
	if result.Contents[0].Parts[0].FileData.FileURI != "gs://my-bucket/xxx.png" {
		t.Fatalf("expected gs:// fileUri, got %q", result.Contents[0].Parts[0].FileData.FileURI)
	}
}

func TestIsVertexMultiRegionEndpoint(t *testing.T) {
	t.Parallel()

	tests := []struct {
		region   string
		expected bool
	}{
		{region: "us", expected: true},
		{region: "eu", expected: true},
		{region: "global", expected: false},
		{region: "us-central1", expected: false},
		{region: "europe-west1", expected: false},
	}

	for _, tt := range tests {
		t.Run(tt.region, func(t *testing.T) {
			t.Parallel()

			actual := isVertexMultiRegionEndpoint(tt.region)
			if actual != tt.expected {
				t.Fatalf("expected %v, got %v", tt.expected, actual)
			}
		})
	}
}

func TestGetVertexModelListingAPIHost(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		region   string
		expected string
	}{
		{
			name:     "global listing endpoint",
			region:   "global",
			expected: "aiplatform.googleapis.com",
		},
		{
			name:     "us multi-region uses standard listing endpoint",
			region:   "us",
			expected: "aiplatform.googleapis.com",
		},
		{
			name:     "eu multi-region uses standard listing endpoint",
			region:   "eu",
			expected: "aiplatform.googleapis.com",
		},
		{
			name:     "single region listing endpoint",
			region:   "us-central1",
			expected: "us-central1-aiplatform.googleapis.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			actual := getVertexModelListingAPIHost(tt.region)
			if actual != tt.expected {
				t.Fatalf("expected %q, got %q", tt.expected, actual)
			}
		})
	}
}

func TestGetVertexPublisherModelURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		region   string
		expected string
	}{
		{
			name:     "global raw predict",
			region:   "global",
			expected: "https://aiplatform.googleapis.com/v1/projects/project-123/locations/global/publishers/anthropic/models/claude-opus-4-7:rawPredict",
		},
		{
			name:     "us multi-region raw predict",
			region:   "us",
			expected: "https://aiplatform.us.rep.googleapis.com/v1/projects/project-123/locations/us/publishers/anthropic/models/claude-opus-4-7:rawPredict",
		},
		{
			name:     "eu multi-region raw predict",
			region:   "eu",
			expected: "https://aiplatform.eu.rep.googleapis.com/v1/projects/project-123/locations/eu/publishers/anthropic/models/claude-opus-4-7:rawPredict",
		},
		{
			name:     "single region raw predict",
			region:   "us-central1",
			expected: "https://us-central1-aiplatform.googleapis.com/v1/projects/project-123/locations/us-central1/publishers/anthropic/models/claude-opus-4-7:rawPredict",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			actual := getVertexPublisherModelURL(tt.region, "v1", "project-123", "anthropic", "claude-opus-4-7", ":rawPredict")
			if actual != tt.expected {
				t.Fatalf("expected %q, got %q", tt.expected, actual)
			}
		})
	}
}

func TestGetVertexModelAwareAPIHost(t *testing.T) {
	// IsVertexMultiRegionOnlyModel asks the resolver for (Vertex, model).
	providerUtils.SetCapabilityResolver(func(provider schemas.ModelProvider, model string) *schemas.ModelCapabilities {
		if provider != schemas.Vertex {
			return nil
		}
		switch model {
		case "claude-opus-4-7":
			return &schemas.ModelCapabilities{IsVertexMultiRegionOnly: schemas.Ptr(true)}
		case "claude-sonnet-4-5":
			return &schemas.ModelCapabilities{IsVertexMultiRegionOnly: schemas.Ptr(false)}
		}
		return nil
	})
	t.Cleanup(func() { providerUtils.SetCapabilityResolver(nil) })

	tests := []struct {
		name              string
		region            string
		model             string
		forceSingleRegion bool
		expected          string
	}{
		{
			name:     "global endpoint ignores model flag",
			region:   "global",
			model:    "claude-opus-4-7",
			expected: "aiplatform.googleapis.com",
		},
		{
			name:     "us multi-region always uses rep host (flagged model)",
			region:   "us",
			model:    "claude-opus-4-7",
			expected: "aiplatform.us.rep.googleapis.com",
		},
		{
			name:     "eu multi-region always uses rep host (flagged model)",
			region:   "eu",
			model:    "claude-opus-4-7",
			expected: "aiplatform.eu.rep.googleapis.com",
		},
		{
			name:     "us multi-region always uses rep host (unflagged model)",
			region:   "us",
			model:    "claude-sonnet-4-5",
			expected: "aiplatform.us.rep.googleapis.com",
		},
		{
			name:     "eu multi-region always uses rep host (unknown model)",
			region:   "eu",
			model:    "some-unknown-model",
			expected: "aiplatform.eu.rep.googleapis.com",
		},
		{
			name:     "single region promotes flagged model to us multi-region pool",
			region:   "us-central1",
			model:    "claude-opus-4-7",
			expected: "aiplatform.us.rep.googleapis.com",
		},
		{
			name:     "single region promotes flagged model to eu multi-region pool",
			region:   "europe-west1",
			model:    "claude-opus-4-7",
			expected: "aiplatform.eu.rep.googleapis.com",
		},
		{
			name:     "asia region does NOT promote flagged model (no pool)",
			region:   "asia-southeast1",
			model:    "claude-opus-4-7",
			expected: "asia-southeast1-aiplatform.googleapis.com",
		},
		{
			name:     "me region does NOT promote flagged model (no pool)",
			region:   "me-west1",
			model:    "claude-opus-4-7",
			expected: "me-west1-aiplatform.googleapis.com",
		},
		{
			name:     "single region keeps standard host for unflagged model",
			region:   "us-central1",
			model:    "claude-sonnet-4-5",
			expected: "us-central1-aiplatform.googleapis.com",
		},
		{
			name:              "force single region skips us pool promotion for flagged model",
			region:            "us-east5",
			model:             "claude-opus-4-7",
			forceSingleRegion: true,
			expected:          "us-east5-aiplatform.googleapis.com",
		},
		{
			name:              "force single region skips eu pool promotion for flagged model",
			region:            "europe-west1",
			model:             "claude-opus-4-7",
			forceSingleRegion: true,
			expected:          "europe-west1-aiplatform.googleapis.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			actual := getVertexModelAwareAPIHost(tt.region, tt.model, tt.forceSingleRegion, nil)
			if actual != tt.expected {
				t.Fatalf("expected %q, got %q", tt.expected, actual)
			}
		})
	}
}

func TestGetVertexModelAwarePublisherModelURL(t *testing.T) {
	// IsVertexMultiRegionOnlyModel asks the resolver for (Vertex, model).
	providerUtils.SetCapabilityResolver(func(provider schemas.ModelProvider, model string) *schemas.ModelCapabilities {
		if provider == schemas.Vertex && model == "claude-opus-4-7" {
			return &schemas.ModelCapabilities{IsVertexMultiRegionOnly: schemas.Ptr(true)}
		}
		return nil
	})
	t.Cleanup(func() { providerUtils.SetCapabilityResolver(nil) })

	tests := []struct {
		name              string
		region            string
		model             string
		forceSingleRegion bool
		expected          string
	}{
		{
			name:     "us multi-region flagged model gets rep host URL",
			region:   "us",
			model:    "claude-opus-4-7",
			expected: "https://aiplatform.us.rep.googleapis.com/v1/projects/project-123/locations/us/publishers/anthropic/models/claude-opus-4-7:rawPredict",
		},
		{
			name:     "eu multi-region flagged model gets rep host URL",
			region:   "eu",
			model:    "claude-opus-4-7",
			expected: "https://aiplatform.eu.rep.googleapis.com/v1/projects/project-123/locations/eu/publishers/anthropic/models/claude-opus-4-7:rawPredict",
		},
		{
			name:     "us multi-region unflagged model still gets rep host URL",
			region:   "us",
			model:    "claude-3-5-sonnet",
			expected: "https://aiplatform.us.rep.googleapis.com/v1/projects/project-123/locations/us/publishers/anthropic/models/claude-3-5-sonnet:rawPredict",
		},
		{
			name:     "single region flagged model gets promoted to us pool",
			region:   "us-central1",
			model:    "claude-opus-4-7",
			expected: "https://aiplatform.us.rep.googleapis.com/v1/projects/project-123/locations/us/publishers/anthropic/models/claude-opus-4-7:rawPredict",
		},
		{
			name:     "single region europe flagged model gets promoted to eu pool",
			region:   "europe-west1",
			model:    "claude-opus-4-7",
			expected: "https://aiplatform.eu.rep.googleapis.com/v1/projects/project-123/locations/eu/publishers/anthropic/models/claude-opus-4-7:rawPredict",
		},
		{
			name:     "single region unflagged model keeps standard host",
			region:   "us-central1",
			model:    "claude-3-5-sonnet",
			expected: "https://us-central1-aiplatform.googleapis.com/v1/projects/project-123/locations/us-central1/publishers/anthropic/models/claude-3-5-sonnet:rawPredict",
		},
		{
			name:              "force single region keeps flagged model on requested region host and path",
			region:            "us-east5",
			model:             "claude-opus-4-7",
			forceSingleRegion: true,
			expected:          "https://us-east5-aiplatform.googleapis.com/v1/projects/project-123/locations/us-east5/publishers/anthropic/models/claude-opus-4-7:rawPredict",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			actual := getVertexModelAwarePublisherModelURL(tt.region, "v1", "project-123", "anthropic", tt.model, ":rawPredict", tt.forceSingleRegion, nil)
			if actual != tt.expected {
				t.Fatalf("expected %q, got %q", tt.expected, actual)
			}
		})
	}
}

func TestVertexRegionToPool(t *testing.T) {
	t.Parallel()

	tests := []struct {
		region       string
		expectedPool string
		expectedOK   bool
	}{
		{region: "us-central1", expectedPool: "us", expectedOK: true},
		{region: "us-east1", expectedPool: "us", expectedOK: true},
		{region: "us-east5", expectedPool: "us", expectedOK: true},
		{region: "europe-west1", expectedPool: "eu", expectedOK: true},
		{region: "europe-west4", expectedPool: "eu", expectedOK: true},
		{region: "asia-southeast1", expectedPool: "", expectedOK: false},
		{region: "me-west1", expectedPool: "", expectedOK: false},
		{region: "southamerica-east1", expectedPool: "", expectedOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.region, func(t *testing.T) {
			t.Parallel()

			pool, ok := vertexRegionToPool(tt.region)
			if ok != tt.expectedOK {
				t.Fatalf("expected ok=%v, got ok=%v", tt.expectedOK, ok)
			}
			if pool != tt.expectedPool {
				t.Fatalf("expected %q, got %q", tt.expectedPool, pool)
			}
		})
	}
}

// TestResolveVertexProjectID_AliasOverride verifies the per-alias ProjectID
// override lets one Vertex credential serve deployments across distinct GCP
// projects.
func TestResolveVertexProjectID_AliasOverride(t *testing.T) {
	keyProject := "key-level-project"
	aliasProject := "alias-level-project"
	key := schemas.Key{
		VertexKeyConfig: &schemas.VertexKeyConfig{
			ProjectID: *schemas.NewSecretVar(keyProject),
		},
	}

	if got := resolveVertexProjectID(nil, key); got != keyProject {
		t.Errorf("nil ctx: got %q, want key-level %q", got, keyProject)
	}

	ctx := schemas.NewBifrostContext(nil, schemas.NoDeadline)
	if got := resolveVertexProjectID(ctx, key); got != keyProject {
		t.Errorf("empty ctx: got %q, want key-level %q", got, keyProject)
	}

	ctx.SetValue(schemas.BifrostContextKeyResolvedAlias, &schemas.ResolvedAlias{
		Key: "best-claude",
		Config: &schemas.AliasConfig{
			ModelID: "claude-sonnet-4-5",
			VertexAliasCfg: &schemas.VertexAliasCfg{
				ProjectID: schemas.NewSecretVar(aliasProject),
			},
		},
	})
	if got := resolveVertexProjectID(ctx, key); got != aliasProject {
		t.Errorf("alias override should win: got %q, want %q", got, aliasProject)
	}

	// Empty alias ProjectID falls through to key-level.
	ctx2 := schemas.NewBifrostContext(nil, schemas.NoDeadline)
	ctx2.SetValue(schemas.BifrostContextKeyResolvedAlias, &schemas.ResolvedAlias{
		Key: "x",
		Config: &schemas.AliasConfig{
			ModelID: "x",
			VertexAliasCfg: &schemas.VertexAliasCfg{
				ProjectID: schemas.NewSecretVar(""),
			},
		},
	})
	if got := resolveVertexProjectID(ctx2, key); got != keyProject {
		t.Errorf("empty alias ProjectID should fall through: got %q, want %q", got, keyProject)
	}
}

// TestResolveVertexRegion_AliasOverride verifies the top-level
// AliasConfig.Region override for Vertex.
func TestResolveVertexRegion_AliasOverride(t *testing.T) {
	keyRegion := "us-central1"
	aliasRegion := "us-east5"
	key := schemas.Key{
		VertexKeyConfig: &schemas.VertexKeyConfig{
			Region: *schemas.NewSecretVar(keyRegion),
		},
	}

	if got := resolveVertexRegion(nil, key); got != keyRegion {
		t.Errorf("nil ctx: got %q, want %q", got, keyRegion)
	}

	ctx0 := schemas.NewBifrostContext(nil, schemas.NoDeadline)
	if got := resolveVertexRegion(ctx0, key); got != keyRegion {
		t.Errorf("empty ctx: got %q, want key-level %q", got, keyRegion)
	}

	ctx := schemas.NewBifrostContext(nil, schemas.NoDeadline)
	ctx.SetValue(schemas.BifrostContextKeyResolvedAlias, &schemas.ResolvedAlias{
		Key: "best-claude",
		Config: &schemas.AliasConfig{
			ModelID: "claude-sonnet-4-5",
			Region:  schemas.NewSecretVar(aliasRegion),
		},
	})
	if got := resolveVertexRegion(ctx, key); got != aliasRegion {
		t.Errorf("alias Region should win: got %q, want %q", got, aliasRegion)
	}

	ctx2 := schemas.NewBifrostContext(nil, schemas.NoDeadline)
	ctx2.SetValue(schemas.BifrostContextKeyResolvedAlias, &schemas.ResolvedAlias{
		Key: "x",
		Config: &schemas.AliasConfig{
			ModelID: "x",
			Region:  schemas.NewSecretVar(""),
		},
	})
	if got := resolveVertexRegion(ctx2, key); got != keyRegion {
		t.Errorf("empty alias Region should fall through: got %q, want %q", got, keyRegion)
	}
}

// TestResolveVertexProjectNumber_AliasOverride mirrors the ProjectID test.
func TestResolveVertexProjectNumber_AliasOverride(t *testing.T) {
	keyNumber := "111111"
	aliasNumber := "222222"
	key := schemas.Key{
		VertexKeyConfig: &schemas.VertexKeyConfig{
			ProjectNumber: *schemas.NewSecretVar(keyNumber),
		},
	}

	if got := resolveVertexProjectNumber(nil, key); got != keyNumber {
		t.Errorf("nil ctx: got %q, want %q", got, keyNumber)
	}

	ctx0 := schemas.NewBifrostContext(nil, schemas.NoDeadline)
	if got := resolveVertexProjectNumber(ctx0, key); got != keyNumber {
		t.Errorf("empty ctx: got %q, want key-level %q", got, keyNumber)
	}

	ctx := schemas.NewBifrostContext(nil, schemas.NoDeadline)
	ctx.SetValue(schemas.BifrostContextKeyResolvedAlias, &schemas.ResolvedAlias{
		Key: "x",
		Config: &schemas.AliasConfig{
			ModelID: "x",
			VertexAliasCfg: &schemas.VertexAliasCfg{
				ProjectNumber: schemas.NewSecretVar(aliasNumber),
			},
		},
	})
	if got := resolveVertexProjectNumber(ctx, key); got != aliasNumber {
		t.Errorf("alias ProjectNumber should win: got %q, want %q", got, aliasNumber)
	}

	ctx2 := schemas.NewBifrostContext(nil, schemas.NoDeadline)
	ctx2.SetValue(schemas.BifrostContextKeyResolvedAlias, &schemas.ResolvedAlias{
		Key: "x",
		Config: &schemas.AliasConfig{
			ModelID: "x",
			VertexAliasCfg: &schemas.VertexAliasCfg{
				ProjectNumber: schemas.NewSecretVar(""),
			},
		},
	})
	if got := resolveVertexProjectNumber(ctx2, key); got != keyNumber {
		t.Errorf("empty alias ProjectNumber should fall through: got %q, want %q", got, keyNumber)
	}
}

// TestResolveVertexForceSingleRegion_AliasOverride verifies the per-alias
// VertexAliasCfg.ForceSingleRegion (*bool) override: an explicit alias-level
// value wins over the key-level bool — including an alias false overriding a key
// true — while a nil alias value falls through to the key-level bool.
func TestResolveVertexForceSingleRegion_AliasOverride(t *testing.T) {
	keyForceTrue := schemas.Key{
		VertexKeyConfig: &schemas.VertexKeyConfig{ForceSingleRegion: true},
	}
	keyForceFalse := schemas.Key{
		VertexKeyConfig: &schemas.VertexKeyConfig{ForceSingleRegion: false},
	}

	// nil ctx uses the key-level value.
	if got := resolveVertexForceSingleRegion(nil, keyForceTrue); !got {
		t.Errorf("nil ctx: got %v, want key-level true", got)
	}

	// empty ctx (no resolved alias) uses the key-level value.
	ctx0 := schemas.NewBifrostContext(nil, schemas.NoDeadline)
	if got := resolveVertexForceSingleRegion(ctx0, keyForceFalse); got {
		t.Errorf("empty ctx: got %v, want key-level false", got)
	}

	// Alias-level true overrides key-level false.
	ctxTrue := schemas.NewBifrostContext(nil, schemas.NoDeadline)
	ctxTrue.SetValue(schemas.BifrostContextKeyResolvedAlias, &schemas.ResolvedAlias{
		Key: "best-claude",
		Config: &schemas.AliasConfig{
			ModelID:        "claude-opus-4-7",
			VertexAliasCfg: &schemas.VertexAliasCfg{ForceSingleRegion: schemas.Ptr(true)},
		},
	})
	if got := resolveVertexForceSingleRegion(ctxTrue, keyForceFalse); !got {
		t.Errorf("alias true should win over key false: got %v, want true", got)
	}

	// Alias-level false overrides key-level true (explicit set beats nil).
	ctxFalse := schemas.NewBifrostContext(nil, schemas.NoDeadline)
	ctxFalse.SetValue(schemas.BifrostContextKeyResolvedAlias, &schemas.ResolvedAlias{
		Key: "best-claude",
		Config: &schemas.AliasConfig{
			ModelID:        "claude-opus-4-7",
			VertexAliasCfg: &schemas.VertexAliasCfg{ForceSingleRegion: schemas.Ptr(false)},
		},
	})
	if got := resolveVertexForceSingleRegion(ctxFalse, keyForceTrue); got {
		t.Errorf("alias false should win over key true: got %v, want false", got)
	}

	// Alias present but ForceSingleRegion nil falls through to the key-level value.
	ctxNil := schemas.NewBifrostContext(nil, schemas.NoDeadline)
	ctxNil.SetValue(schemas.BifrostContextKeyResolvedAlias, &schemas.ResolvedAlias{
		Key: "best-claude",
		Config: &schemas.AliasConfig{
			ModelID:        "claude-opus-4-7",
			VertexAliasCfg: &schemas.VertexAliasCfg{ForceSingleRegion: nil},
		},
	})
	if got := resolveVertexForceSingleRegion(ctxNil, keyForceTrue); !got {
		t.Errorf("nil alias value should fall through to key true: got %v, want true", got)
	}
}

// TestGeminiImageURLSchemesContract pins the exact allowlist that Vertex passes
// into the Gemini converter. vertex.go reuses geminiImageURLSchemes across
// ChatCompletion / ChatCompletionStream / Responses / ResponsesStream / CountTokens,
// so a regression that drops "gs" (or accidentally adds e.g. "file") is caught
// here without having to drive each provider entrypoint end-to-end.
func TestGeminiImageURLSchemesContract(t *testing.T) {
	want := []string{"http", "https", "gs"}
	if !reflect.DeepEqual(geminiImageURLSchemes, want) {
		t.Fatalf("geminiImageURLSchemes = %v, want %v", geminiImageURLSchemes, want)
	}
}

func TestVertexServiceTierHeaderValue_Gemini35FlashLiteFlex(t *testing.T) {
	t.Parallel()

	flex := schemas.BifrostServiceTierFlex
	if got := vertexServiceTierHeaderValue("global", "gemini-3.5-flash-lite", flex); got != "flex" {
		t.Fatalf("expected flex header for gemini-3.5-flash-lite on global, got %q", got)
	}
	if got := vertexServiceTierHeaderValue("us-central1", "gemini-3.5-flash-lite", flex); got != "" {
		t.Fatalf("expected no flex header outside global region, got %q", got)
	}
}

// TestClassifyURLSource pins the capability matrix this provider implements. Vertex
// serves model families with different source support -- Claude-on-Vertex takes base64
// only, Gemini-on-Vertex takes fileData.fileUri for gs:// and http(s) alike -- so the same
// URL is downloaded for one and forwarded for the other. Getting this wrong is invisible
// until a live request fails, which is how the gs:// regression shipped.
func TestClassifyURLSource(t *testing.T) {
	t.Parallel()

	const (
		geminiFamily = vertexURLSourceFamilyGemini
		claudeFamily = vertexURLSourceFamilyAnthropic
		otherFamily  = vertexURLSourceFamilyOther
	)
	tests := []struct {
		name   string
		url    string
		family vertexURLSourceFamily
		want   urlSourceDisposition
	}{
		// TXE-6535, contract C4 agreement four: a URL reaches the vendor as a URL.
		{name: "https to gemini is forwarded", url: "https://example.com/a.pdf", family: geminiFamily, want: urlSourceForward},
		{name: "http to gemini is forwarded", url: "http://example.com/a.pdf", family: geminiFamily, want: urlSourceForward},
		{name: "gcs to gemini is forwarded", url: "gs://bucket/clip.mp4", family: geminiFamily, want: urlSourceForward},
		{name: "data uri to gemini is forwarded", url: "data:image/png;base64,iVBORw0KGgo=", family: geminiFamily, want: urlSourceForward},

		{name: "https to claude is fetched", url: "https://example.com/a.pdf", family: claudeFamily, want: urlSourceFetchHTTP},
		{name: "http to claude is fetched", url: "http://example.com/a.pdf", family: claudeFamily, want: urlSourceFetchHTTP},
		{name: "gcs to claude is fetched from storage", url: "gs://bucket/clip.mp4", family: claudeFamily, want: urlSourceFetchGCS},
		{name: "data uri to claude is forwarded", url: "data:image/png;base64,iVBORw0KGgo=", family: claudeFamily, want: urlSourceForward},

		// Partner models on the OpenAI-compatible endpoint keep what they had.
		{name: "https to a partner model is fetched", url: "https://example.com/a.png", family: otherFamily, want: urlSourceFetchHTTP},
		{name: "gcs to a partner model is forwarded", url: "gs://bucket/a.png", family: otherFamily, want: urlSourceForward},

		// Schemes bifrost cannot fetch are still handed to the provider rather than
		// rejected here: bifrost does not decide what the provider accepts, and the
		// provider's own answer is the authoritative one.
		{name: "s3 is forwarded for gemini", url: "s3://bucket/a.pdf", family: geminiFamily, want: urlSourceForward},
		{name: "s3 is forwarded for claude", url: "s3://bucket/a.pdf", family: claudeFamily, want: urlSourceForward},
		{name: "file scheme is forwarded", url: "file:///etc/passwd", family: geminiFamily, want: urlSourceForward},
		{name: "scheme-less value is forwarded", url: "bucket/a.pdf", family: geminiFamily, want: urlSourceForward},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := classifyURLSource(tt.url, tt.family); got != tt.want {
				t.Fatalf("classifyURLSource(%q, family=%v) = %v, want %v", tt.url, tt.family, got, tt.want)
			}
		})
	}

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	for model, want := range map[string]vertexURLSourceFamily{
		"gemini-3.8-flash":     geminiFamily,
		"gemma-3-27b-it":       geminiFamily,
		"1234567890":           geminiFamily, // tuned model or endpoint id
		"claude-sonnet-4-6":    claudeFamily,
		"mistral-large-2411":   otherFamily,
		"llama-4-maverick-17b": otherFamily,
	} {
		if got := vertexURLSourceFamilyOf(ctx, model); got != want {
			t.Errorf("vertexURLSourceFamilyOf(%q) = %v, want %v", model, got, want)
		}
	}
}

// forwardedGeminiURLs are the URL forms a Gemini-family request must reach Vertex with
// intact. gs:// keeps large media out of the 25 MiB inline path. http(s) is forwarded
// since TXE-6535 (contract C4 agreement four): Vertex documents a public HTTP URL as a
// fileData.fileUri and fetches it itself; Bifrost makes no download. The .invalid host
// would fail the test with a DNS error if anything tried to fetch it.
var forwardedGeminiURLs = []struct {
	name string
	url  string
}{
	{name: "gcs", url: "gs://my-bucket/video-eval/clip.mp4"},
	{name: "data uri", url: "data:image/png;base64,iVBORw0KGgo="},
	{name: "https", url: "https://media.invalid/video-eval/clip.mp4"},
	{name: "http", url: "http://media.invalid/video-eval/clip.mp4"},
}

func TestInlineRemoteURLSourcesForwardsGeminiURLs(t *testing.T) {
	t.Parallel()

	for _, tc := range forwardedGeminiURLs {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			provider := &VertexProvider{}
			ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
			fileURL := tc.url
			request := &schemas.BifrostChatRequest{
				Model: "gemini-3.1-pro-preview",
				Input: []schemas.ChatMessage{
					{
						Role: schemas.ChatMessageRoleUser,
						Content: &schemas.ChatMessageContent{
							ContentBlocks: []schemas.ChatContentBlock{
								{
									Type: schemas.ChatContentBlockTypeFile,
									File: &schemas.ChatInputFile{FileURL: &fileURL},
								},
								{
									Type:           schemas.ChatContentBlockTypeImage,
									ImageURLStruct: &schemas.ChatInputImage{URL: tc.url},
								},
							},
						},
					},
				},
			}

			if err := provider.inlineRemoteURLSources(ctx, schemas.Key{}, request); err != nil {
				t.Fatalf("inlineRemoteURLSources(%q) returned error, want forward: %v", tc.url, err)
			}

			blocks := request.Input[0].Content.ContentBlocks
			if got := blocks[0].File.FileURL; got == nil || *got != tc.url {
				t.Errorf("file url = %v, want %q untouched", got, tc.url)
			}
			if blocks[0].File.FileData != nil {
				t.Errorf("file data = %q, want nil (nothing should have been fetched)", *blocks[0].File.FileData)
			}
			if got := blocks[1].ImageURLStruct.URL; got != tc.url {
				t.Errorf("image url = %q, want %q untouched", got, tc.url)
			}
		})
	}
}

func TestInlineDocumentURLsResponsesForwardsGeminiURLs(t *testing.T) {
	t.Parallel()

	for _, tc := range forwardedGeminiURLs {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			provider := &VertexProvider{}
			ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
			fileURL := tc.url
			imageURL := tc.url
			role := schemas.ResponsesInputMessageRoleUser
			request := &schemas.BifrostResponsesRequest{
				Model: "gemini-3.1-pro-preview",
				Input: []schemas.ResponsesMessage{
					{
						Role: &role,
						Content: &schemas.ResponsesMessageContent{
							ContentBlocks: []schemas.ResponsesMessageContentBlock{
								{
									Type:                                  schemas.ResponsesInputMessageContentBlockTypeFile,
									ResponsesInputMessageContentBlockFile: &schemas.ResponsesInputMessageContentBlockFile{FileURL: &fileURL},
								},
								{
									Type:                                   schemas.ResponsesInputMessageContentBlockTypeImage,
									ResponsesInputMessageContentBlockImage: &schemas.ResponsesInputMessageContentBlockImage{ImageURL: &imageURL},
								},
							},
						},
					},
				},
			}

			if err := provider.inlineDocumentURLsResponses(ctx, schemas.Key{}, request); err != nil {
				t.Fatalf("inlineDocumentURLsResponses(%q) returned error, want forward: %v", tc.url, err)
			}

			blocks := request.Input[0].Content.ContentBlocks
			if got := blocks[0].ResponsesInputMessageContentBlockFile.FileURL; got == nil || *got != tc.url {
				t.Errorf("file url = %v, want %q untouched", got, tc.url)
			}
			if got := blocks[1].ResponsesInputMessageContentBlockImage.ImageURL; got == nil || *got != tc.url {
				t.Errorf("image url = %v, want %q untouched", got, tc.url)
			}
			// An unchanged URL alone does not prove the object was left alone: a
			// regression that fetched the bytes AND kept the URL would satisfy the two
			// checks above. FileData is what says nothing was downloaded, which is the
			// actual claim of this test. The chat twin already asserts it, so without
			// this the invariant is only half covered - and the uncovered half is the
			// Responses path.
			if got := blocks[0].ResponsesInputMessageContentBlockFile.FileData; got != nil {
				t.Errorf("file data = %v, want nil (the reference must be forwarded, not fetched)", *got)
			}
		})
	}
}

// TestInlineRemoteURLSourcesForwardsUnfetchableSchemes: a scheme bifrost cannot download
// is passed through untouched rather than rejected. Bifrost does not model which sources
// a provider accepts - the provider answers for itself, and its capabilities can change
// without a bifrost release.
func TestInlineRemoteURLSourcesForwardsUnfetchableSchemes(t *testing.T) {
	t.Parallel()

	for _, rawURL := range []string{"s3://my-bucket/doc.pdf", "bucket/doc.pdf", "file:///etc/passwd"} {
		t.Run(rawURL, func(t *testing.T) {
			t.Parallel()

			provider := &VertexProvider{}
			ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
			fileURL := rawURL
			request := &schemas.BifrostChatRequest{
				Model: "gemini-3.1-pro-preview",
				Input: []schemas.ChatMessage{
					{
						Role: schemas.ChatMessageRoleUser,
						Content: &schemas.ChatMessageContent{
							ContentBlocks: []schemas.ChatContentBlock{
								{
									Type: schemas.ChatContentBlockTypeFile,
									File: &schemas.ChatInputFile{FileURL: &fileURL},
								},
							},
						},
					},
				},
			}

			if err := provider.inlineRemoteURLSources(ctx, schemas.Key{}, request); err != nil {
				t.Fatalf("inlineRemoteURLSources(%q) errored, want pass-through: %v", rawURL, err)
			}

			block := request.Input[0].Content.ContentBlocks[0]
			if got := block.File.FileURL; got == nil || *got != rawURL {
				t.Errorf("file url = %v, want %q forwarded untouched", got, rawURL)
			}
			if block.File.FileData != nil {
				t.Errorf("file data = %q, want nil: bifrost must not have fetched anything", *block.File.FileData)
			}
		})
	}
}

// TestVertexGeminiGCSFileURLSurvivesInlining is the end-to-end regression for the
// reported failure: a video file block carrying a gs:// URI must reach the Gemini
// converter intact and come out as a fileData part. TestVertexGeminiImageURLSchemesAllowGCS
// only exercises the converter in isolation, which is why the inliner running ahead of it
// went unnoticed.
func TestVertexGeminiGCSFileURLSurvivesInlining(t *testing.T) {
	t.Parallel()

	const gcsURI = "gs://dropbox-ml-dev-uploads/video-eval/clip.mp4"
	provider := &VertexProvider{}
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	fileURL := gcsURI
	fileType := "video/mp4"
	request := &schemas.BifrostChatRequest{
		Model: "gemini-3.1-pro-preview",
		Input: []schemas.ChatMessage{
			{
				Role: schemas.ChatMessageRoleUser,
				Content: &schemas.ChatMessageContent{
					ContentBlocks: []schemas.ChatContentBlock{
						{
							Type: schemas.ChatContentBlockTypeFile,
							File: &schemas.ChatInputFile{FileURL: &fileURL, FileType: &fileType},
						},
					},
				},
			},
		},
	}

	if err := provider.inlineRemoteURLSources(ctx, schemas.Key{}, request); err != nil {
		t.Fatalf("inlineRemoteURLSources returned error for gs:// file source: %v", err)
	}

	result, err := gemini.ToGeminiChatCompletionRequestWithImageURLSchemes(ctx, request, geminiImageURLSchemes...)
	if err != nil {
		t.Fatalf("converting gs:// file source failed: %v", err)
	}
	if len(result.Contents) != 1 || len(result.Contents[0].Parts) != 1 {
		t.Fatalf("expected one part, got %#v", result.Contents)
	}
	part := result.Contents[0].Parts[0]
	if part.FileData == nil {
		t.Fatalf("expected a fileData part, got %#v", part)
	}
	if part.FileData.FileURI != gcsURI {
		t.Errorf("fileUri = %q, want %q", part.FileData.FileURI, gcsURI)
	}
	if part.FileData.MIMEType != fileType {
		t.Errorf("mimeType = %q, want %q", part.FileData.MIMEType, fileType)
	}
}

// TestVertexServiceTierReadsDatasheet covers the datasheet side of the tier gate.
// The published-prefix fallback is covered by the test above; these pin that a
// service_tiers list overrides it in both directions, and that the list is
// per-tier rather than a single on/off.
func TestVertexServiceTierReadsDatasheet(t *testing.T) {
	install := func(t *testing.T, model string, tiers []string) {
		t.Helper()
		schemas.SetCapabilityResolver(func(_ schemas.ModelProvider, m string) *schemas.ModelCapabilities {
			if m != model {
				return nil
			}
			return &schemas.ModelCapabilities{ServiceTiers: tiers}
		})
		t.Cleanup(func() { schemas.SetCapabilityResolver(nil) })
	}

	t.Run("list_opts_an_unlisted_model_in", func(t *testing.T) {
		const model = "gemini-4-hypothetical"
		install(t, model, []string{"priority"})

		if got := vertexServiceTierHeaderValue("global", model, schemas.BifrostServiceTierPriority); got != "priority" {
			t.Fatalf("expected priority header from service_tiers, got %q", got)
		}
		if got := vertexServiceTierHeaderValue("global", model, schemas.BifrostServiceTierFlex); got != "" {
			t.Fatalf("expected no flex header for a priority-only row, got %q", got)
		}
	})

	t.Run("list_opts_a_published_model_out", func(t *testing.T) {
		// gemini-2.5-pro is in vertexPriorityModels; an explicit list must win.
		const model = "gemini-2.5-pro"
		install(t, model, []string{"flex"})

		if got := vertexServiceTierHeaderValue("global", model, schemas.BifrostServiceTierPriority); got != "" {
			t.Fatalf("expected service_tiers to drop priority, got %q", got)
		}
		if got := vertexServiceTierHeaderValue("global", model, schemas.BifrostServiceTierFlex); got != "flex" {
			t.Fatalf("expected flex header from service_tiers, got %q", got)
		}
	})

	t.Run("region_gate_still_applies", func(t *testing.T) {
		const model = "gemini-4-hypothetical"
		install(t, model, []string{"priority"})

		if got := vertexServiceTierHeaderValue("us-central1", model, schemas.BifrostServiceTierPriority); got != "" {
			t.Fatalf("service tiers are global-endpoint only, got %q", got)
		}
	})
}

func TestIsAnthropicPassthroughPath(t *testing.T) {
	t.Parallel()

	cases := []struct {
		path string
		want bool
	}{
		{"/v1/projects/p/locations/global/publishers/anthropic/models/claude-sonnet-4-5@20250929:streamRawPredict", true},
		{"/v1/projects/p/locations/us-east5/publishers/anthropic/models/claude-opus-4-5:rawPredict", true},
		{"/projects/p/locations/global/publishers/ANTHROPIC/models/claude-sonnet-4-5:rawPredict", true},
		{"/v1/projects/p/locations/global/publishers/anthropic/models/claude-sonnet-4-5:streamRawPredict?alt=sse", true},
		{"/v1beta/projects/p/locations/us-central1/publishers/google/models/gemini-2.5-flash:streamGenerateContent", false},
		{"/v1beta/models/gemini-2.5-flash:generateContent", false},
		{"", false},
	}

	for _, tc := range cases {
		if got := isAnthropicPassthroughPath(tc.path); got != tc.want {
			t.Errorf("isAnthropicPassthroughPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

// The Anthropic-on-Vertex stream carries usage in Messages events, which the Gemini parser
// drops — the empty token/cost half of issue #6073.
func TestVertexAnthropicPassthroughStreamUsage(t *testing.T) {
	t.Parallel()

	messageStart := []byte(`{"type":"message_start","message":{"usage":{"input_tokens":522,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1}}}`)
	messageDelta := []byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":522,"output_tokens":13,"output_tokens_details":{"thinking_tokens":0}}}`)

	path := "/v1/projects/p/locations/global/publishers/anthropic/models/claude-sonnet-4-5@20250929:streamRawPredict"
	if u := gemini.ExtractGeminiPassthroughUsage(path, nil, messageDelta); u != nil {
		t.Fatalf("gemini parser unexpectedly produced usage for an anthropic event: %+v", u)
	}

	acc := &anthropic.AnthropicPassthroughStreamUsage{}
	acc.ObserveEvent(messageStart)
	usage := acc.ObserveEvent(messageDelta)
	if usage == nil || usage.LLMUsage == nil {
		t.Fatalf("expected usage from anthropic accumulator, got %+v", usage)
	}
	if usage.LLMUsage.PromptTokens != 522 || usage.LLMUsage.CompletionTokens != 13 || usage.LLMUsage.TotalTokens != 535 {
		t.Fatalf("unexpected usage: %+v", usage.LLMUsage)
	}
}
func TestVertexResourceNamesStayOnExpectedEndpoint(t *testing.T) {
	t.Parallel()

	key := schemas.Key{VertexKeyConfig: &schemas.VertexKeyConfig{ProjectID: *schemas.NewSecretVar("proj"), Region: *schemas.NewSecretVar("us-central1")}}
	validBatch := map[string]string{
		"123": "https://us-central1-aiplatform.googleapis.com/v1/projects/proj/locations/us-central1/batchPredictionJobs/123",
		// Vertex returns the project number, and the job may live in another region.
		"projects/987654321/locations/europe-west4/batchPredictionJobs/123": "https://europe-west4-aiplatform.googleapis.com/v1/projects/987654321/locations/europe-west4/batchPredictionJobs/123",
	}
	for id, want := range validBatch {
		got, bifrostErr := vertexBatchJobURL(key, id)
		if bifrostErr != nil || got != want {
			t.Fatalf("vertexBatchJobURL(%q) = %q, %v; want %q", id, got, bifrostErr, want)
		}
	}
	for _, id := range []string{
		"../endpoints",
		"123?x=1",
		"projects/p/locations/attacker.example#/batchPredictionJobs/1",
		"projects/p/locations/us-central1/endpoints/1",
		"projects/p/locations/us-central1/batchPredictionJobs/../endpoints",
		"projects/p/locations/us-central1/batchPredictionJobs/1/extra",
	} {
		if got, bifrostErr := vertexBatchJobURL(key, id); bifrostErr == nil {
			t.Fatalf("vertexBatchJobURL(%q) = %q, want error", id, got)
		}
	}

	operation := "projects/proj/locations/europe-west4/publishers/google/models/veo-3/operations/op-1"
	if got, bifrostErr := vertexVideoOperationURL(operation); bifrostErr != nil || got != "https://europe-west4-aiplatform.googleapis.com/v1/projects/proj/locations/europe-west4/publishers/google/models/veo-3:fetchPredictOperation" {
		t.Fatalf("vertexVideoOperationURL = %q, %v", got, bifrostErr)
	}
	for _, id := range []string{
		"projects/proj/locations/us-central1/../../endpoints/operations/op-1",
		"projects/proj/locations/attacker.example#/publishers/google/models/veo-3/operations/op-1",
	} {
		if got, bifrostErr := vertexVideoOperationURL(id); bifrostErr == nil {
			t.Fatalf("vertexVideoOperationURL(%q) = %q, want error", id, got)
		}
	}

	if got, bifrostErr := expandVertexCachedContentName("cachedContents/abc", "proj", "us-central1"); bifrostErr != nil || got != "projects/proj/locations/us-central1/cachedContents/abc" {
		t.Fatalf("expandVertexCachedContentName = %q, %v", got, bifrostErr)
	}
	if got, bifrostErr := expandVertexCachedContentName("projects/proj/locations/us-central1/cachedContents/../endpoints", "proj", "us-central1"); bifrostErr == nil {
		t.Fatalf("expandVertexCachedContentName accepted a traversal: %q", got)
	}
}

// A Veo operation lives in the region that created it, so polls must go there whatever region
// the selected key is configured for.
func TestVertexVideoPollUsesOperationRegion(t *testing.T) {
	var mu sync.Mutex
	var dialed []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		dialed = append(dialed, r.Host)
		mu.Unlock()
		http.Error(w, "recorded", http.StatusBadGateway)
	}))
	defer proxy.Close()

	config := &schemas.ProviderConfig{
		NetworkConfig: schemas.NetworkConfig{DefaultRequestTimeoutInSeconds: 10},
		ProxyConfig:   &schemas.ProxyConfig{Type: schemas.HTTPProxy, URL: schemas.NewSecretVar(proxy.URL)},
	}
	config.CheckAndSetDefaults()
	provider, err := NewVertexProvider(config, nil)
	if err != nil {
		t.Fatalf("NewVertexProvider: %v", err)
	}

	key := schemas.Key{
		Value:           *schemas.NewSecretVar("api-key"),
		VertexKeyConfig: &schemas.VertexKeyConfig{ProjectID: *schemas.NewSecretVar("proj"), Region: *schemas.NewSecretVar("us-east5")},
	}
	videoID := providerUtils.AddVideoIDProviderSuffix("projects/proj/locations/us-central1/publishers/google/models/veo-3.0-generate-001/operations/op-1", schemas.Vertex)
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)

	if _, bifrostErr := provider.VideoRetrieve(ctx, key, &schemas.BifrostVideoRetrieveRequest{Provider: schemas.Vertex, ID: videoID}); bifrostErr == nil {
		t.Fatal("VideoRetrieve succeeded against the recording proxy")
	}
	if _, bifrostErr := provider.VideoDownload(ctx, key, &schemas.BifrostVideoDownloadRequest{Provider: schemas.Vertex, ID: videoID}); bifrostErr == nil {
		t.Fatal("VideoDownload succeeded against the recording proxy")
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{"us-central1-aiplatform.googleapis.com:443", "us-central1-aiplatform.googleapis.com:443"}
	if !reflect.DeepEqual(dialed, want) {
		t.Fatalf("video polls dialed %v, want %v", dialed, want)
	}
}

// The /genai_passthrough router strips the API version with its prefix, so Vertex must build
// the upstream URL from the version the client addressed: Interactions exists only under v1beta1.
// Model calls keep the v1 they have always used.
func TestVertexPassthroughUsesClientAPIVersion(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"i-1"}`))
	}))
	defer upstream.Close()

	config := &schemas.ProviderConfig{NetworkConfig: schemas.NetworkConfig{DefaultRequestTimeoutInSeconds: 10}}
	config.CheckAndSetDefaults()
	provider, err := NewVertexProvider(config, nil)
	if err != nil {
		t.Fatalf("NewVertexProvider: %v", err)
	}
	for _, client := range []*fasthttp.Client{provider.client, provider.streamingClient} {
		client.Dial = func(string) (net.Conn, error) { return net.Dial("tcp", upstream.Listener.Addr().String()) }
		client.TLSConfig = &tls.Config{InsecureSkipVerify: true}
	}
	key := schemas.Key{VertexKeyConfig: &schemas.VertexKeyConfig{
		ProjectID:       *schemas.NewSecretVar("proj"),
		Region:          *schemas.NewSecretVar("global"),
		AuthCredentials: *schemas.NewSecretVar("test-credentials"),
	}}
	provider.tokenSources.Store(getClientKey(vertexCredentialIdentity(key)), oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"}))
	noHooks := func(_ *schemas.BifrostContext, result *schemas.BifrostResponse, err *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError) {
		return result, err
	}

	interactions := "/projects/client-proj/locations/global/interactions"
	claudeStream := "/projects/client-proj/locations/global/publishers/anthropic/models/claude-sonnet-4-6:streamRawPredict"
	geminiGenerate := "/projects/client-proj/locations/global/publishers/google/models/gemini-2.5-flash:generateContent"
	for _, tc := range []struct {
		apiVersion string
		path       string
		want       string
	}{
		{"v1beta1", interactions, "/v1beta1/projects/proj/locations/global/interactions"},
		{"v1", interactions, "/v1/projects/proj/locations/global/interactions"},
		{"", interactions, "/v1/projects/proj/locations/global/interactions"},
		{"v1beta", interactions, "/v1/projects/proj/locations/global/interactions"}, // Gemini-only version; Vertex has no v1beta
		{"v2", interactions, "/v2/projects/proj/locations/global/interactions"},     // any other version is forwarded as sent
		// Model calls keep v1: Google's v1beta1 streamRawPredict answers 500 for Claude.
		{"v1beta1", claudeStream, "/v1/projects/proj/locations/global/publishers/anthropic/models/claude-sonnet-4-6:streamRawPredict"},
		{"v1beta1", geminiGenerate, "/v1/projects/proj/locations/global/publishers/google/models/gemini-2.5-flash:generateContent"},
	} {
		mu.Lock()
		paths = nil
		mu.Unlock()
		req := &schemas.BifrostPassthroughRequest{
			Method:      http.MethodPost,
			Path:        tc.path,
			APIVersion:  tc.apiVersion,
			Body:        []byte(`{"model":"gemini-3-flash","input":"hi"}`),
			SafeHeaders: map[string]string{"content-type": "application/json"},
		}
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		if _, bifrostErr := provider.Passthrough(ctx, key, req); bifrostErr != nil {
			t.Fatalf("Passthrough(%q, %s): %s", tc.apiVersion, tc.path, bifrostErr.GetErrorString())
		}
		stream, bifrostErr := provider.PassthroughStream(ctx, noHooks, nil, key, req)
		if bifrostErr != nil {
			t.Fatalf("PassthroughStream(%q, %s): %s", tc.apiVersion, tc.path, bifrostErr.GetErrorString())
		}
		for drained := false; !drained; {
			select {
			case _, ok := <-stream:
				drained = !ok
			case <-time.After(5 * time.Second):
				t.Fatalf("PassthroughStream(%q) did not finish", tc.apiVersion)
			}
		}

		mu.Lock()
		got := paths
		mu.Unlock()
		if want := []string{tc.want, tc.want}; !reflect.DeepEqual(got, want) {
			t.Errorf("APIVersion %q %s: upstream paths %v, want %v (unary and stream)", tc.apiVersion, tc.path, got, want)
		}
	}
}

func TestPassthroughWireFormat(t *testing.T) {
	tests := []struct {
		path string
		want schemas.ModelProvider
	}{
		{"/projects/p/locations/us-east5/publishers/anthropic/models/claude-sonnet-4-5:rawPredict", schemas.Anthropic},
		{"/projects/p/locations/us-east5/publishers/Anthropic/models/claude-sonnet-4-5:streamRawPredict?alt=sse", schemas.Anthropic},
		{"/projects/p/locations/us-central1/publishers/mistralai/models/mistral-large:rawPredict", schemas.Mistral},
		{"/projects/p/locations/us-central1/endpoints/openapi/chat/completions", schemas.OpenAI},
		{"/projects/p/locations/us-central1/publishers/google/models/gemini-2.5-pro:generateContent", schemas.Gemini},
		{"/models/gemini-2.5-flash:streamGenerateContent", schemas.Gemini},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			if got := PassthroughWireFormat(tt.path); got != tt.want {
				t.Fatalf("PassthroughWireFormat(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}

// Session routing sends prompt_cache_key as session_id only from a Vertex key that opts in, only on
// Gemini generateContent calls, and never over a session ID the caller passes through itself.
func TestVertexSessionRoutingSendsPromptCacheKey(t *testing.T) {
	const geminiResponse = `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}`
	const anthropicResponse = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
	type sent struct{ path, body string }
	var mu sync.Mutex
	var requests []sent
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, sent{r.URL.Path, string(body)})
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, ":streamGenerateContent"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: " + geminiResponse + "\n\n"))
		case strings.HasSuffix(r.URL.Path, ":countTokens"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"totalTokens":3}`))
		case strings.Contains(r.URL.Path, "/publishers/anthropic/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(anthropicResponse))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(geminiResponse))
		}
	}))
	defer upstream.Close()

	config := &schemas.ProviderConfig{NetworkConfig: schemas.NetworkConfig{DefaultRequestTimeoutInSeconds: 10}}
	config.CheckAndSetDefaults()
	provider, err := NewVertexProvider(config, nil)
	if err != nil {
		t.Fatalf("NewVertexProvider: %v", err)
	}
	for _, client := range []*fasthttp.Client{provider.client, provider.streamingClient} {
		client.Dial = func(string) (net.Conn, error) { return net.Dial("tcp", upstream.Listener.Addr().String()) }
		client.TLSConfig = &tls.Config{InsecureSkipVerify: true}
	}
	keyWith := func(sessionRouting bool) schemas.Key {
		key := schemas.Key{VertexKeyConfig: &schemas.VertexKeyConfig{
			ProjectID:         *schemas.NewSecretVar("proj"),
			Region:            *schemas.NewSecretVar("global"),
			AuthCredentials:   *schemas.NewSecretVar("test-credentials"),
			UseSessionRouting: sessionRouting,
		}}
		provider.tokenSources.Store(getClientKey(vertexCredentialIdentity(key)), oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"}))
		return key
	}
	on, off := keyWith(true), keyWith(false)
	noHooks := func(_ *schemas.BifrostContext, result *schemas.BifrostResponse, err *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError) {
		return result, err
	}
	drain := func(stream chan *schemas.BifrostStreamChunk, bifrostErr *schemas.BifrostError) *schemas.BifrostError {
		if bifrostErr != nil {
			return bifrostErr
		}
		for {
			select {
			case _, ok := <-stream:
				if !ok {
					return nil
				}
			case <-time.After(5 * time.Second):
				t.Fatal("stream did not finish")
			}
		}
	}
	newCtx := func() *schemas.BifrostContext {
		return schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	}
	chat := func(model string, params *schemas.ChatParameters) *schemas.BifrostChatRequest {
		return &schemas.BifrostChatRequest{
			Provider: schemas.Vertex,
			Model:    model,
			Input:    []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: new("hi")}}},
			Params:   params,
		}
	}
	responses := func(model string, params *schemas.ResponsesParameters) *schemas.BifrostResponsesRequest {
		return &schemas.BifrostResponsesRequest{
			Provider: schemas.Vertex,
			Model:    model,
			Input:    []schemas.ResponsesMessage{{Role: new(schemas.ResponsesInputMessageRoleUser), Content: &schemas.ResponsesMessageContent{ContentStr: new("hi")}}},
			Params:   params,
		}
	}
	genai := func(body string) *schemas.BifrostResponsesRequest {
		var in gemini.GeminiGenerationRequest
		if err := in.UnmarshalJSON([]byte(body)); err != nil {
			t.Fatalf("genai body: %v", err)
		}
		return in.ToBifrostResponsesRequest(newCtx())
	}
	chatKey := &schemas.ChatParameters{PromptCacheKey: new("prefix-1")}
	responsesKey := &schemas.ResponsesParameters{PromptCacheKey: new("prefix-1")}
	anthropicIngress := (&anthropic.AnthropicMessageRequest{
		Model:     "vertex/gemini-3.8-flash",
		MaxTokens: 16,
		Messages:  []anthropic.AnthropicMessage{{Role: "user", Content: anthropic.AnthropicContent{ContentStr: new("hi")}}},
		Metadata:  &anthropic.AnthropicMetaData{UserID: new("user-1")},
	}).ToBifrostResponsesRequest(newCtx())
	passthroughCtx := newCtx()
	passthroughCtx.SetValue(schemas.BifrostContextKeyPassthroughExtraParams, true)

	for _, tc := range []struct {
		name          string
		call          func() *schemas.BifrostError
		wantPath      string
		wantSessionID string // raw JSON of session_id; "" means absent
	}{
		{"/v1/chat/completions", func() *schemas.BifrostError {
			_, e := provider.ChatCompletion(newCtx(), on, chat("gemini-3.8-flash", chatKey))
			return e
		}, ":generateContent", `"prefix-1"`},
		{"/v1/chat/completions stream", func() *schemas.BifrostError {
			return drain(provider.ChatCompletionStream(newCtx(), noHooks, nil, on, chat("gemini-3.8-flash", chatKey)))
		}, ":streamGenerateContent", `"prefix-1"`},
		{"/v1/responses", func() *schemas.BifrostError {
			_, e := provider.Responses(newCtx(), on, responses("gemini-3.8-flash", responsesKey))
			return e
		}, ":generateContent", `"prefix-1"`},
		{"/v1/responses stream", func() *schemas.BifrostError {
			return drain(provider.ResponsesStream(newCtx(), noHooks, nil, on, responses("gemini-3.8-flash", responsesKey)))
		}, ":streamGenerateContent", `"prefix-1"`},
		{"/anthropic metadata.user_id", func() *schemas.BifrostError {
			_, e := provider.Responses(newCtx(), on, anthropicIngress)
			return e
		}, ":generateContent", `"user-1"`},
		{"/genai session_id", func() *schemas.BifrostError {
			_, e := provider.Responses(newCtx(), on, genai(`{"model":"vertex/gemini-3.8-flash","contents":[{"role":"user","parts":[{"text":"hi"}]}],"session_id":"prefix-g"}`))
			return e
		}, ":generateContent", `"prefix-g"`},
		{"/genai numeric session_id is sent as a string", func() *schemas.BifrostError {
			_, e := provider.Responses(newCtx(), on, genai(`{"model":"vertex/gemini-3.8-flash","contents":[{"role":"user","parts":[{"text":"hi"}]}],"session_id":12345}`))
			return e
		}, ":generateContent", `"12345"`},
		{"key without session routing", func() *schemas.BifrostError {
			_, e := provider.ChatCompletion(newCtx(), off, chat("gemini-3.8-flash", chatKey))
			return e
		}, ":generateContent", ""},
		{"empty prompt_cache_key", func() *schemas.BifrostError {
			_, e := provider.ChatCompletion(newCtx(), on, chat("gemini-3.8-flash", &schemas.ChatParameters{PromptCacheKey: new("")}))
			return e
		}, ":generateContent", ""},
		{"count tokens rejects session_id, so it never gets one", func() *schemas.BifrostError {
			_, e := provider.CountTokens(newCtx(), on, responses("gemini-3.8-flash", responsesKey))
			return e
		}, ":countTokens", ""},
		{"Claude on Vertex", func() *schemas.BifrostError {
			_, e := provider.Responses(newCtx(), on, responses("claude-sonnet-4-6", responsesKey))
			return e
		}, ":rawPredict", ""},
		{"caller session_id passed through wins", func() *schemas.BifrostError {
			params := &schemas.ChatParameters{PromptCacheKey: new("prefix-1"), ExtraParams: map[string]interface{}{"session_id": "caller"}}
			_, e := provider.ChatCompletion(passthroughCtx, on, chat("gemini-3.8-flash", params))
			return e
		}, ":generateContent", `"caller"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			requests = nil
			mu.Unlock()
			if bifrostErr := tc.call(); bifrostErr != nil {
				t.Fatalf("call failed: %s", bifrostErr.GetErrorString())
			}
			mu.Lock()
			got := requests
			mu.Unlock()
			if len(got) != 1 || !strings.HasSuffix(got[0].path, tc.wantPath) {
				t.Fatalf("upstream requests = %+v, want one to *%s", got, tc.wantPath)
			}
			if raw := gjson.Get(got[0].body, "session_id").Raw; raw != tc.wantSessionID {
				t.Fatalf("session_id = %s, want %s; body %s", raw, tc.wantSessionID, got[0].body)
			}
			if gjson.Get(got[0].body, "sessionId").Exists() {
				t.Fatalf("camelCase sessionId sent; body %s", got[0].body)
			}
		})
	}
}

func BenchmarkApplyVertexSessionRouting(b *testing.B) {
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	promptCacheKey := new("prefix-1")
	for _, bc := range []struct {
		name string
		key  schemas.Key
	}{
		{"no vertex config", schemas.Key{}},
		{"off", schemas.Key{VertexKeyConfig: &schemas.VertexKeyConfig{}}},
		{"on", schemas.Key{VertexKeyConfig: &schemas.VertexKeyConfig{UseSessionRouting: true}}},
	} {
		b.Run(bc.name, func(b *testing.B) {
			var req gemini.GeminiGenerationRequest
			b.ReportAllocs()
			for b.Loop() {
				req.SessionID = nil
				applyVertexSessionRouting(ctx, bc.key, "gemini-3.8-flash", promptCacheKey, &req)
			}
		})
	}
}

// TXE-6526: Vertex serves the Gemini image models through the gemini provider's generateContent
// converters, so what those converters changed reaches Vertex too: resolution goes to
// imageConfig.imageSize, a URL input image of an edit is sent as fileData, thoughtsTokenCount and
// the delivered count land in usage, a vendor block is a 200 with content_filter, and a 200 with
// no image and no block marker is 502 provider_empty_result. The request-field refusals and
// usage.input_images are the gemini provider's own and do not apply here: n is still not sent.
func TestVertexGeminiImageSharedConverters(t *testing.T) {
	const (
		delivered     = `{"candidates":[{"content":{"role":"model","parts":[{"inlineData":{"mimeType":"image/png","data":"aW1hZ2U="}}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":1300,"totalTokenCount":1512,"thoughtsTokenCount":200,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":1300}]},"modelVersion":"gemini-3-pro-image","responseId":"resp-1"}`
		safetyFinish  = `{"candidates":[{"finishReason":"IMAGE_SAFETY","finishMessage":"Unable to show the generated image.","index":0}],"usageMetadata":{"promptTokenCount":9,"totalTokenCount":9},"modelVersion":"gemini-3-pro-image","responseId":"resp-2"}`
		promptBlocked = `{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"},"usageMetadata":{"promptTokenCount":7,"totalTokenCount":7},"modelVersion":"gemini-3-pro-image","responseId":"resp-3"}`
		empty         = `{"usageMetadata":{"promptTokenCount":7,"totalTokenCount":7},"modelVersion":"gemini-3-pro-image","responseId":"resp-4"}`
	)
	var mu sync.Mutex
	var answer string
	var paths, bodies []string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		paths = append(paths, r.URL.Path)
		bodies = append(bodies, string(body))
		reply := answer
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(reply))
	}))
	defer upstream.Close()

	config := &schemas.ProviderConfig{NetworkConfig: schemas.NetworkConfig{DefaultRequestTimeoutInSeconds: 10}}
	config.CheckAndSetDefaults()
	provider, err := NewVertexProvider(config, nil)
	if err != nil {
		t.Fatalf("NewVertexProvider: %v", err)
	}
	provider.client.Dial = func(string) (net.Conn, error) { return net.Dial("tcp", upstream.Listener.Addr().String()) }
	provider.client.TLSConfig = &tls.Config{InsecureSkipVerify: true}
	key := schemas.Key{
		Value:           *schemas.NewSecretVar("api-key"),
		VertexKeyConfig: &schemas.VertexKeyConfig{ProjectID: *schemas.NewSecretVar("proj"), Region: *schemas.NewSecretVar("global")},
	}
	// serve sets the upstream's answer and returns the body of the one request the call makes.
	serve := func(t *testing.T, reply string, call func(ctx *schemas.BifrostContext)) string {
		t.Helper()
		mu.Lock()
		answer, paths, bodies = reply, nil, nil
		mu.Unlock()
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		ctx.SetValue(schemas.BifrostContextKeyCaptureRawResponse, true)
		call(ctx)
		mu.Lock()
		defer mu.Unlock()
		if len(bodies) != 1 {
			t.Fatalf("upstream calls = %d (%v), want 1", len(bodies), paths)
		}
		if want := "/v1/projects/proj/locations/global/publishers/google/models/gemini-3-pro-image:generateContent"; paths[0] != want {
			t.Fatalf("upstream path = %q, want %q", paths[0], want)
		}
		return bodies[0]
	}
	generation := func(params *schemas.ImageGenerationParameters) *schemas.BifrostImageGenerationRequest {
		return &schemas.BifrostImageGenerationRequest{
			Provider: schemas.Vertex,
			Model:    "gemini-3-pro-image",
			Input:    &schemas.ImageGenerationInput{Prompt: "a red bicycle"},
			Params:   params,
		}
	}

	t.Run("generation: resolution on the wire, reasoning_tokens and output_images in usage", func(t *testing.T) {
		var resp *schemas.BifrostImageGenerationResponse
		var bifrostErr *schemas.BifrostError
		sent := serve(t, delivered, func(ctx *schemas.BifrostContext) {
			resp, bifrostErr = provider.ImageGeneration(ctx, key, generation(&schemas.ImageGenerationParameters{
				N:           schemas.Ptr(2), // not refused on Vertex, and not sent
				AspectRatio: schemas.Ptr("16:9"),
				Resolution:  "2K",
				ExtraParams: map[string]interface{}{"resolution": "2K"},
			}))
		})
		if bifrostErr != nil {
			t.Fatalf("ImageGeneration: %+v", bifrostErr.Error)
		}
		if got := gjson.Get(sent, "generationConfig.imageConfig").Raw; got != `{"aspectRatio":"16:9","imageSize":"2K"}` {
			t.Fatalf("imageConfig = %s in %s", got, sent)
		}
		if gjson.Get(sent, "resolution").Exists() || gjson.Get(sent, "generationConfig.candidateCount").Exists() {
			t.Fatalf("resolution or candidateCount leaked into %s", sent)
		}
		if len(resp.Data) != 1 || resp.ContentFilter != nil {
			t.Fatalf("data = %d, content_filter = %+v", len(resp.Data), resp.ContentFilter)
		}
		usage := resp.Usage
		if usage == nil || usage.OutputTokensDetails == nil || usage.OutputTokensDetails.ReasoningTokens == nil || *usage.OutputTokensDetails.ReasoningTokens != 200 {
			t.Fatalf("reasoning_tokens missing from usage %+v", usage)
		}
		if usage.OutputTokens != 1300 || usage.OutputImages == nil || *usage.OutputImages != 1 || usage.InputImages != nil {
			t.Fatalf("usage = %+v", usage)
		}
	})

	for _, tc := range []struct {
		name    string
		reply   string
		reasons []string
	}{
		{"generation: a safety finishReason is a 200 with content_filter", safetyFinish, []string{"IMAGE_SAFETY", "Unable to show the generated image."}},
		{"generation: blockReason and no candidates is a 200 with content_filter", promptBlocked, []string{"PROHIBITED_CONTENT"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var resp *schemas.BifrostImageGenerationResponse
			var bifrostErr *schemas.BifrostError
			serve(t, tc.reply, func(ctx *schemas.BifrostContext) {
				resp, bifrostErr = provider.ImageGeneration(ctx, key, generation(nil))
			})
			if bifrostErr != nil {
				t.Fatalf("ImageGeneration: %+v", bifrostErr.Error)
			}
			if len(resp.Data) != 0 || resp.ContentFilter == nil || resp.ContentFilter.FilteredCount != 1 || !reflect.DeepEqual(resp.ContentFilter.Reasons, tc.reasons) {
				t.Fatalf("data = %d, content_filter = %+v, want reasons %v", len(resp.Data), resp.ContentFilter, tc.reasons)
			}
			if resp.Usage == nil || resp.Usage.OutputImages == nil || *resp.Usage.OutputImages != 0 || resp.Usage.InputTokens == 0 {
				t.Fatalf("usage = %+v", resp.Usage)
			}
		})
	}

	t.Run("generation: an empty 200 is 502 provider_empty_result with the vendor body", func(t *testing.T) {
		var resp *schemas.BifrostImageGenerationResponse
		var bifrostErr *schemas.BifrostError
		serve(t, empty, func(ctx *schemas.BifrostContext) {
			resp, bifrostErr = provider.ImageGeneration(ctx, key, generation(nil))
		})
		if resp != nil || bifrostErr == nil {
			t.Fatalf("resp = %+v, err = %+v", resp, bifrostErr)
		}
		if bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != 502 || bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeProviderEmptyResult {
			t.Fatalf("status = %v, error_type = %q", bifrostErr.StatusCode, bifrostErr.ExtraFields.ErrorType)
		}
		if bifrostErr.ExtraFields.RawResponse == nil {
			t.Fatal("the vendor's raw response is missing from the error")
		}
	})

	t.Run("edit: a URL input image is sent as fileData, bytes as inlineData", func(t *testing.T) {
		var resp *schemas.BifrostImageGenerationResponse
		var bifrostErr *schemas.BifrostError
		sent := serve(t, delivered, func(ctx *schemas.BifrostContext) {
			resp, bifrostErr = provider.ImageEdit(ctx, key, &schemas.BifrostImageEditRequest{
				Provider: schemas.Vertex,
				Model:    "gemini-3-pro-image",
				Input: &schemas.ImageEditInput{
					Prompt: "make it blue",
					Images: []schemas.ImageInput{{URL: "https://example.com/cat.png"}, {Image: []byte("\x89PNG\r\n\x1a\n")}},
				},
				Params: &schemas.ImageEditParameters{Resolution: "2K"},
			})
		})
		if bifrostErr != nil {
			t.Fatalf("ImageEdit: %+v", bifrostErr.Error)
		}
		if got := gjson.Get(sent, "contents.0.parts.1.fileData").Raw; got != `{"fileUri":"https://example.com/cat.png","mimeType":"image/png"}` {
			t.Fatalf("fileData = %s in %s", got, sent)
		}
		if got := gjson.Get(sent, "contents.0.parts.2.inlineData.mimeType").String(); got != "image/png" {
			t.Fatalf("inlineData mimeType = %q in %s", got, sent)
		}
		if got := gjson.Get(sent, "generationConfig.imageConfig.imageSize").String(); got != "2K" {
			t.Fatalf("imageSize = %q in %s", got, sent)
		}
		if len(resp.Data) != 1 || resp.Usage == nil || resp.Usage.OutputImages == nil || *resp.Usage.OutputImages != 1 {
			t.Fatalf("data = %d, usage = %+v", len(resp.Data), resp.Usage)
		}
		if resp.Usage.InputImages != nil {
			t.Fatalf("usage.input_images = %d on Vertex, want it unset", *resp.Usage.InputImages)
		}
	})
}

// vertexGeminiFixture is a Vertex provider wired to a fake generateContent upstream that
// records what each request carried, plus a media host that counts every fetch made to it.
type vertexGeminiFixture struct {
	provider  *VertexProvider
	mediaURL  string
	mediaHits *int
	mu        *sync.Mutex
	sent      *[]vertexGeminiSent
}

type vertexGeminiSent struct {
	path, tierHeader, body string
}

func newVertexGeminiFixture(t *testing.T, responseBody string) *vertexGeminiFixture {
	t.Helper()
	var mu sync.Mutex
	var sent []vertexGeminiSent
	mediaHits := 0
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, vertexGeminiSent{r.URL.Path, r.Header.Get(VertexServiceTierHeader), string(body)})
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: " + responseBody + "\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(responseBody))
	}))
	t.Cleanup(upstream.Close)
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		mediaHits++
		mu.Unlock()
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("\x89PNG\r\n\x1a\n"))
	}))
	t.Cleanup(media.Close)

	config := &schemas.ProviderConfig{NetworkConfig: schemas.NetworkConfig{DefaultRequestTimeoutInSeconds: 10}}
	config.CheckAndSetDefaults()
	provider, err := NewVertexProvider(config, nil)
	if err != nil {
		t.Fatalf("NewVertexProvider: %v", err)
	}
	for _, client := range []*fasthttp.Client{provider.client, provider.streamingClient} {
		client.Dial = func(string) (net.Conn, error) { return net.Dial("tcp", upstream.Listener.Addr().String()) }
		client.TLSConfig = &tls.Config{InsecureSkipVerify: true}
	}
	return &vertexGeminiFixture{provider: provider, mediaURL: media.URL, mediaHits: &mediaHits, mu: &mu, sent: &sent}
}

func (f *vertexGeminiFixture) key(region string) schemas.Key {
	key := schemas.Key{VertexKeyConfig: &schemas.VertexKeyConfig{
		ProjectID:       *schemas.NewSecretVar("proj"),
		Region:          *schemas.NewSecretVar(region),
		AuthCredentials: *schemas.NewSecretVar("test-credentials"),
	}}
	f.provider.tokenSources.Store(getClientKey(vertexCredentialIdentity(key)), oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"}))
	return key
}

// take returns the upstream requests recorded since the last call and the number of media
// fetches so far.
func (f *vertexGeminiFixture) take() ([]vertexGeminiSent, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	got := *f.sent
	*f.sent = nil
	return got, *f.mediaHits
}

// vertexGeminiRoutes are the four entry points that reach Vertex generateContent with a
// unified request: chat and Responses, each unary and streamed. Each returns the error of
// the call after draining any stream.
func vertexGeminiRoutes(t *testing.T, provider *VertexProvider) map[string]func(key schemas.Key, model string, tier *schemas.BifrostServiceTier, imageURL string) *schemas.BifrostError {
	t.Helper()
	noHooks := func(_ *schemas.BifrostContext, result *schemas.BifrostResponse, err *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError) {
		return result, err
	}
	drain := func(stream chan *schemas.BifrostStreamChunk, bifrostErr *schemas.BifrostError) *schemas.BifrostError {
		if bifrostErr != nil {
			return bifrostErr
		}
		for {
			select {
			case _, ok := <-stream:
				if !ok {
					return nil
				}
			case <-time.After(5 * time.Second):
				t.Fatal("stream did not finish")
			}
		}
	}
	newCtx := func() *schemas.BifrostContext {
		return schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	}
	chat := func(model string, tier *schemas.BifrostServiceTier, imageURL string) *schemas.BifrostChatRequest {
		blocks := []schemas.ChatContentBlock{{Type: schemas.ChatContentBlockTypeText, Text: new("hi")}}
		if imageURL != "" {
			blocks = append(blocks, schemas.ChatContentBlock{Type: schemas.ChatContentBlockTypeImage, ImageURLStruct: &schemas.ChatInputImage{URL: imageURL}})
		}
		return &schemas.BifrostChatRequest{
			Provider: schemas.Vertex,
			Model:    model,
			Input:    []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentBlocks: blocks}}},
			Params:   &schemas.ChatParameters{ServiceTier: tier},
		}
	}
	responses := func(model string, tier *schemas.BifrostServiceTier, imageURL string) *schemas.BifrostResponsesRequest {
		blocks := []schemas.ResponsesMessageContentBlock{{Type: schemas.ResponsesInputMessageContentBlockTypeText, Text: new("hi")}}
		if imageURL != "" {
			blocks = append(blocks, schemas.ResponsesMessageContentBlock{
				Type:                                   schemas.ResponsesInputMessageContentBlockTypeImage,
				ResponsesInputMessageContentBlockImage: &schemas.ResponsesInputMessageContentBlockImage{ImageURL: &imageURL},
			})
		}
		return &schemas.BifrostResponsesRequest{
			Provider: schemas.Vertex,
			Model:    model,
			Input:    []schemas.ResponsesMessage{{Role: new(schemas.ResponsesInputMessageRoleUser), Content: &schemas.ResponsesMessageContent{ContentBlocks: blocks}}},
			Params:   &schemas.ResponsesParameters{ServiceTier: tier},
		}
	}
	return map[string]func(schemas.Key, string, *schemas.BifrostServiceTier, string) *schemas.BifrostError{
		"chat": func(key schemas.Key, model string, tier *schemas.BifrostServiceTier, imageURL string) *schemas.BifrostError {
			_, bifrostErr := provider.ChatCompletion(newCtx(), key, chat(model, tier, imageURL))
			return bifrostErr
		},
		"chat stream": func(key schemas.Key, model string, tier *schemas.BifrostServiceTier, imageURL string) *schemas.BifrostError {
			return drain(provider.ChatCompletionStream(newCtx(), noHooks, nil, key, chat(model, tier, imageURL)))
		},
		"responses": func(key schemas.Key, model string, tier *schemas.BifrostServiceTier, imageURL string) *schemas.BifrostError {
			_, bifrostErr := provider.Responses(newCtx(), key, responses(model, tier, imageURL))
			return bifrostErr
		},
		"responses stream": func(key schemas.Key, model string, tier *schemas.BifrostServiceTier, imageURL string) *schemas.BifrostError {
			return drain(provider.ResponsesStream(newCtx(), noHooks, nil, key, responses(model, tier, imageURL)))
		},
	}
}

const vertexGeminiOKResponse = `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}`

// TestVertexGeminiServiceTierIsDeliveredOrRefused pins TXE-6535 item 4 (contract C4,
// agreement three): service_tier is price-affecting, so a Vertex Gemini request either
// carries it as the X-Vertex-AI-LLM-Shared-Request-Type header or fails with
// 400 caller_unsupported_parameter naming the field, before any upstream call. Before the
// change every refused case below was sent upstream without the header, silently billed
// at the standard tier.
func TestVertexGeminiServiceTierIsDeliveredOrRefused(t *testing.T) {
	fixture := newVertexGeminiFixture(t, vertexGeminiOKResponse)
	routes := vertexGeminiRoutes(t, fixture.provider)
	global, regional := fixture.key("global"), fixture.key("us-central1")

	for _, tc := range []struct {
		name       string
		key        schemas.Key
		model      string
		tier       schemas.BifrostServiceTier
		wantHeader string // sent upstream; "" with wantRefused false means sent without the header
		wantReason string // non-empty: refused, and the message says why
	}{
		{name: "priority on global is sent", key: global, model: "gemini-2.5-pro", tier: schemas.BifrostServiceTierPriority, wantHeader: "priority"},
		{name: "flex on global is sent", key: global, model: "gemini-3.5-flash-lite", tier: schemas.BifrostServiceTierFlex, wantHeader: "flex"},
		{name: "default asks for standard processing", key: regional, model: "gemini-2.5-pro", tier: schemas.BifrostServiceTierDefault},
		{name: "auto asks for standard processing", key: regional, model: "gemini-2.5-pro", tier: schemas.BifrostServiceTierAuto},
		{name: "priority off the global endpoint is refused", key: regional, model: "gemini-2.5-pro", tier: schemas.BifrostServiceTierPriority, wantReason: "only on the global endpoint"},
		{name: "a tier Vertex does not have is refused", key: global, model: "gemini-2.5-pro", tier: schemas.BifrostServiceTierUltrafast, wantReason: "only priority and flex"},
		{name: "a model without the tier is refused", key: global, model: "gemma-3-27b-it", tier: schemas.BifrostServiceTierPriority, wantReason: "does not offer it"},
	} {
		for route, call := range routes {
			t.Run(tc.name+"/"+route, func(t *testing.T) {
				fixture.take()
				tier := tc.tier
				bifrostErr := call(tc.key, tc.model, &tier, "")
				sent, _ := fixture.take()

				if tc.wantReason != "" {
					if bifrostErr == nil {
						t.Fatalf("service_tier %q was accepted; upstream saw %+v", tc.tier, sent)
					}
					if bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != 400 {
						t.Errorf("status = %v, want 400", bifrostErr.StatusCode)
					}
					if bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerUnsupportedParameter {
						t.Errorf("error_type = %q, want %q", bifrostErr.ExtraFields.ErrorType, schemas.ErrorTypeCallerUnsupportedParameter)
					}
					if bifrostErr.Error == nil || bifrostErr.Error.Param != "service_tier" {
						t.Errorf("error.param = %#v, want service_tier", bifrostErr.Error)
					} else if !strings.Contains(bifrostErr.Error.Message, tc.wantReason) {
						t.Errorf("error.message = %q, want it to say %q", bifrostErr.Error.Message, tc.wantReason)
					}
					if len(sent) != 0 {
						t.Errorf("a refused request reached the upstream: %+v", sent)
					}
					return
				}

				if bifrostErr != nil {
					t.Fatalf("call failed: %s", bifrostErr.GetErrorString())
				}
				if len(sent) != 1 {
					t.Fatalf("upstream requests = %d, want 1", len(sent))
				}
				if sent[0].tierHeader != tc.wantHeader {
					t.Errorf("%s = %q, want %q", VertexServiceTierHeader, sent[0].tierHeader, tc.wantHeader)
				}
				if gjson.Get(sent[0].body, "serviceTier").Exists() || gjson.Get(sent[0].body, "service_tier").Exists() {
					t.Errorf("the tier leaked into the body, which Vertex rejects: %s", sent[0].body)
				}
			})
		}
	}

	// An operator who pins the header in the provider's extra headers owns the tier: the
	// pinned value is what is sent, and the request is not refused for its own value.
	t.Run("an operator-pinned header wins", func(t *testing.T) {
		// Header names are case-insensitive: the config keeps the operator's spelling.
		for _, headerName := range []string{VertexServiceTierHeader, strings.ToLower(VertexServiceTierHeader)} {
			pinned := newVertexGeminiFixture(t, vertexGeminiOKResponse)
			pinned.provider.networkConfig.ExtraHeaders = map[string]schemas.SecretVar{headerName: *schemas.NewSecretVar("flex")}
			for route, call := range vertexGeminiRoutes(t, pinned.provider) {
				pinned.take()
				tier := schemas.BifrostServiceTierPriority
				if bifrostErr := call(pinned.key("us-central1"), "gemini-2.5-pro", &tier, ""); bifrostErr != nil {
					t.Fatalf("%s pinned as %q: %s", route, headerName, bifrostErr.GetErrorString())
				}
				sent, _ := pinned.take()
				if len(sent) != 1 || sent[0].tierHeader != "flex" {
					t.Errorf("%s pinned as %q: upstream saw %+v, want one request with the pinned flex header", route, headerName, sent)
				}
			}
		}
	})
}

// TestVertexGeminiForwardsHTTPURLWithoutDownloading pins TXE-6535 item 5 (contract C4,
// agreement four): an http(s) image URL on a Vertex Gemini request reaches Vertex as
// fileData.fileUri and Bifrost fetches nothing. Before the change Bifrost downloaded the
// URL and sent the bytes as inlineData. Claude on Vertex takes base64 only, so there the
// download stays.
func TestVertexGeminiForwardsHTTPURLWithoutDownloading(t *testing.T) {
	fixture := newVertexGeminiFixture(t, vertexGeminiOKResponse)
	imageURL := fixture.mediaURL + "/cat.png"
	key := fixture.key("global")

	for route, call := range vertexGeminiRoutes(t, fixture.provider) {
		t.Run(route, func(t *testing.T) {
			fixture.take()
			if bifrostErr := call(key, "gemini-3.8-flash", nil, imageURL); bifrostErr != nil {
				t.Fatalf("call failed: %s", bifrostErr.GetErrorString())
			}
			sent, mediaHits := fixture.take()
			if mediaHits != 0 {
				t.Fatalf("Bifrost fetched the image %d time(s); the URL must reach Vertex as a URL", mediaHits)
			}
			if len(sent) != 1 {
				t.Fatalf("upstream requests = %d, want 1", len(sent))
			}
			fileData := gjson.Get(sent[0].body, "contents.0.parts.#.fileData|0")
			if got := fileData.Get("fileUri").String(); got != imageURL {
				t.Errorf("fileData.fileUri = %q, want %q; body: %s", got, imageURL, sent[0].body)
			}
			if got := fileData.Get("mimeType").String(); got != "image/png" {
				t.Errorf("fileData.mimeType = %q, want image/png (Vertex rejects a fileData without one)", got)
			}
			if strings.Contains(sent[0].body, "inlineData") {
				t.Errorf("the image was inlined: %s", sent[0].body)
			}
		})
	}

	// The download stays for Claude. The fetch helper refuses loopback hosts, so here it
	// fails, and that failure is the proof a fetch was attempted; the Gemini calls above
	// would have failed the same way had they tried one.
	t.Run("claude on vertex still downloads", func(t *testing.T) {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		request := &schemas.BifrostChatRequest{
			Model: "claude-sonnet-4-6",
			Input: []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentBlocks: []schemas.ChatContentBlock{
				{Type: schemas.ChatContentBlockTypeImage, ImageURLStruct: &schemas.ChatInputImage{URL: imageURL}},
			}}}},
		}
		err := fixture.provider.inlineRemoteURLSources(ctx, key, request)
		if err == nil || !strings.Contains(err.Error(), "failed to fetch") {
			t.Fatalf("inlineRemoteURLSources = %v, want a fetch attempt: Claude on Vertex accepts base64 sources only", err)
		}
	})
}

// TestVertexGeminiChatCarriesNewUsageAndNativeFinishReason pins TXE-6535 items 1 to 3 on
// the vertex provider, which reuses the Gemini converters: VIDEO and DOCUMENT prompt
// tokens, tool-use prompt tokens, and the vendor's block reason next to content_filter.
func TestVertexGeminiChatCarriesNewUsageAndNativeFinishReason(t *testing.T) {
	const usage = `"usageMetadata":{"promptTokenCount":17500,"candidatesTokenCount":120,"totalTokenCount":18170,"toolUsePromptTokenCount":550,` +
		`"promptTokensDetails":[{"modality":"TEXT","tokenCount":12},{"modality":"VIDEO","tokenCount":15480},{"modality":"AUDIO","tokenCount":1500},{"modality":"DOCUMENT","tokenCount":508}],` +
		`"toolUsePromptTokensDetails":[{"modality":"TEXT","tokenCount":550}]}`
	chat := func(t *testing.T, upstreamBody string) *schemas.BifrostChatResponse {
		t.Helper()
		fixture := newVertexGeminiFixture(t, upstreamBody)
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		response, bifrostErr := fixture.provider.ChatCompletion(ctx, fixture.key("global"), &schemas.BifrostChatRequest{
			Provider: schemas.Vertex,
			Model:    "gemini-3.8-flash",
			Input:    []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: new("hi")}}},
		})
		if bifrostErr != nil {
			t.Fatalf("ChatCompletion: %s", bifrostErr.GetErrorString())
		}
		return response
	}
	checkUsage := func(t *testing.T, got *schemas.BifrostLLMUsage) {
		t.Helper()
		if got == nil || got.PromptTokensDetails == nil {
			t.Fatalf("usage = %#v, want prompt token details", got)
		}
		if got.PromptTokensDetails.VideoTokens != 15480 || got.PromptTokensDetails.DocumentTokens != 508 {
			t.Errorf("video/document tokens = %d/%d, want 15480/508", got.PromptTokensDetails.VideoTokens, got.PromptTokensDetails.DocumentTokens)
		}
		if got.ToolUsePromptTokens != 550 || got.ToolUsePromptTokensDetails == nil || got.ToolUsePromptTokensDetails.TextTokens != 550 {
			t.Errorf("tool-use prompt tokens = %d (%#v), want 550 with a 550 text breakdown", got.ToolUsePromptTokens, got.ToolUsePromptTokensDetails)
		}
	}

	t.Run("answered", func(t *testing.T) {
		response := chat(t, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],`+usage+`}`)
		checkUsage(t, response.Usage)
		if got := response.Choices[0].NativeFinishReason; got != nil {
			t.Errorf("native_finish_reason = %q on an unblocked answer, want none", *got)
		}
	})
	for name, tc := range map[string]struct{ body, wantNative string }{
		"blocked prompt": {`{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"},` + usage + `}`, "PROHIBITED_CONTENT"},
		"blocked output": {`{"candidates":[{"content":{"role":"model","parts":[]},"finishReason":"SAFETY"}],` + usage + `}`, "SAFETY"},
	} {
		t.Run(name, func(t *testing.T) {
			response := chat(t, tc.body)
			checkUsage(t, response.Usage)
			choice := response.Choices[0]
			if choice.FinishReason == nil || *choice.FinishReason != "content_filter" {
				t.Errorf("finish_reason = %v, want content_filter unchanged", choice.FinishReason)
			}
			if choice.NativeFinishReason == nil || *choice.NativeFinishReason != tc.wantNative {
				t.Errorf("native_finish_reason = %v, want %q", choice.NativeFinishReason, tc.wantNative)
			}
		})
	}
}

// TestVertexMapsGroundingReachesBilling pins TXE-7362 on the vertex provider, which reuses the
// Gemini converters: a Gemini answer grounded with Google Maps reports one grounded prompt under
// tool_usage.per_tool.google_maps, beside its search units, on chat and on Responses.
func TestVertexMapsGroundingReachesBilling(t *testing.T) {
	const body = `{"candidates":[{"content":{"role":"model","parts":[{"text":"Two cafes nearby."}]},"finishReason":"STOP",` +
		`"groundingMetadata":{"webSearchQueries":["cafes near me"],"groundingChunks":[{"maps":{"placeId":"places/a","text":"Cafe A"}},{"maps":{"placeId":"places/b","text":"Cafe B"}}]}}],` +
		`"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":8,"totalTokenCount":20},"modelVersion":"gemini-2.5-flash"}`
	check := func(t *testing.T, toolUsage *schemas.ToolUsage) {
		t.Helper()
		if toolUsage == nil {
			t.Fatal("tool usage is missing")
		}
		if got := toolUsage.PerTool[schemas.ToolUsagePerToolGoogleMaps].NumRequests; got != 1 {
			t.Errorf("google_maps grounded prompts = %d, want 1 (per prompt, not per place)", got)
		}
		if toolUsage.WebSearch == nil || toolUsage.WebSearch.NumRequests != 1 {
			t.Errorf("web search = %#v, want 1 search unit kept beside the Maps prompt", toolUsage.WebSearch)
		}
	}
	ctx := func() *schemas.BifrostContext { return schemas.NewBifrostContext(context.Background(), schemas.NoDeadline) }

	t.Run("chat", func(t *testing.T) {
		fixture := newVertexGeminiFixture(t, body)
		response, bifrostErr := fixture.provider.ChatCompletion(ctx(), fixture.key("global"), &schemas.BifrostChatRequest{
			Provider: schemas.Vertex,
			Model:    "gemini-2.5-flash",
			Input:    []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: new("cafes near me")}}},
		})
		if bifrostErr != nil {
			t.Fatalf("ChatCompletion: %s", bifrostErr.GetErrorString())
		}
		if response.Usage == nil {
			t.Fatal("usage is missing")
		}
		check(t, response.Usage.ToolUsage)
	})

	t.Run("responses", func(t *testing.T) {
		fixture := newVertexGeminiFixture(t, body)
		response, bifrostErr := fixture.provider.Responses(ctx(), fixture.key("global"), &schemas.BifrostResponsesRequest{
			Provider: schemas.Vertex,
			Model:    "gemini-2.5-flash",
			Input:    []schemas.ResponsesMessage{{Role: new(schemas.ResponsesInputMessageRoleUser), Content: &schemas.ResponsesMessageContent{ContentStr: new("cafes near me")}}},
		})
		if bifrostErr != nil {
			t.Fatalf("Responses: %s", bifrostErr.GetErrorString())
		}
		if response.Usage == nil {
			t.Fatal("usage is missing")
		}
		check(t, response.Usage.ToolUsage)
	})
}

// BenchmarkResolveVertexServiceTierHeader measures what the service-tier resolution adds to
// every Vertex Gemini request (TXE-6535): a request without service_tier, the common case,
// one whose tier is sent as the header, and one that is refused.
func BenchmarkResolveVertexServiceTierHeader(b *testing.B) {
	provider := &VertexProvider{}
	priority := schemas.BifrostServiceTierPriority
	for name, tc := range map[string]struct {
		region string
		tier   *schemas.BifrostServiceTier
	}{
		"no-service-tier": {"global", nil},
		"priority-sent":   {"global", &priority},
		"refused":         {"us-central1", &priority},
	} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_, _ = provider.resolveVertexServiceTierHeader(tc.region, "gemini-2.5-pro", tc.tier)
			}
		})
	}
}

// BenchmarkClassifyURLSource measures the per-URL decision made for every image and file
// block of a Vertex chat or Responses request (TXE-6535).
func BenchmarkClassifyURLSource(b *testing.B) {
	for name, family := range map[string]vertexURLSourceFamily{
		"gemini-https": vertexURLSourceFamilyGemini,
		"claude-https": vertexURLSourceFamilyAnthropic,
	} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = classifyURLSource("https://example.com/video-eval/clip.mp4", family)
			}
		})
	}
}

// TestVertexVideoDownloadStreamsGCSArtifact is contract C9 for a Veo task whose video is in
// the caller's bucket (TXE-6537): the operation Vertex returns becomes a content entry whose id
// is the gs:// URI, VideoDownload selects the Cloud Storage read for exactly that entry, and an
// object far larger than any read buffer reaches the caller as a stream, byte for byte, without
// being held in Content.
func TestVertexVideoDownloadStreamsGCSArtifact(t *testing.T) {
	const objectSize = 6 << 20
	object := make([]byte, objectSize)
	for i := range object {
		object[i] = byte(i*31 + i>>11)
	}
	var requests atomic.Int64
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.RequestURI != "/storage/v1/b/tokun-out/o/task_123%2Fsample_0.mp4?alt=media" || r.Header.Get("Authorization") != "Bearer ya29.token" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Length", strconv.Itoa(objectSize))
		for offset := 0; offset < objectSize; offset += 64 << 10 {
			_, _ = w.Write(object[offset : offset+64<<10])
			w.(http.Flusher).Flush()
		}
	}))
	defer storage.Close()

	var operation gemini.GenerateVideosOperation
	if err := sonic.Unmarshal([]byte(`{"name":"projects/p/locations/us-central1/publishers/google/models/veo-3.1-generate-001/operations/op-1","done":true,"response":{"videos":[{"gcsUri":"gs://tokun-out/task_123/sample_0.mp4","mimeType":"video/mp4"}]}}`), &operation); err != nil {
		t.Fatalf("operation: %v", err)
	}
	task, bifrostErr := gemini.ToBifrostVideoGenerationResponse(&operation, "")
	if bifrostErr != nil || len(task.Videos) != 1 {
		t.Fatalf("task = %+v, %v", task, bifrostErr)
	}
	video := task.Videos[0]
	if !isGCSVideoOutput(video) || video.URL != nil || video.ID != "gs://tokun-out/task_123/sample_0.mp4" {
		t.Fatalf("the bucket video is not a content entry named by its gs:// URI: %+v", video)
	}
	for _, other := range []schemas.VideoOutput{
		{Type: schemas.VideoOutputTypeURL, URL: schemas.Ptr("https://example.com/v.mp4")},
		{Type: schemas.VideoOutputTypeBase64, Base64Data: schemas.Ptr("AAAA")},
		{Type: schemas.VideoOutputTypeContent, ID: "file_123"},
	} {
		if isGCSVideoOutput(other) {
			t.Fatalf("%+v is not a Cloud Storage object", other)
		}
	}

	config := &schemas.ProviderConfig{NetworkConfig: schemas.NetworkConfig{DefaultRequestTimeoutInSeconds: 30}}
	config.CheckAndSetDefaults()
	provider, err := NewVertexProvider(config, nil)
	if err != nil {
		t.Fatalf("NewVertexProvider: %v", err)
	}
	bucket, objectKey, err := parseGCSURI(video.ID)
	if err != nil {
		t.Fatalf("parseGCSURI: %v", err)
	}
	request := &schemas.BifrostVideoDownloadRequest{Provider: schemas.Vertex, ID: providerUtils.AddVideoIDProviderSuffix(operation.Name, schemas.Vertex), Stream: true}
	streamed, bifrostErr := provider.fetchGCSVideo(schemas.NewBifrostContext(context.Background(), schemas.NoDeadline), storage.URL+"/storage/v1", "Bearer ya29.token", request, bucket, objectKey, video.ContentType)
	if bifrostErr != nil {
		t.Fatalf("streamed GCS download: %v", bifrostErr.Error)
	}
	if streamed.Body == nil || streamed.Content != nil || streamed.ContentType != "video/mp4" || streamed.ContentLength != objectSize {
		t.Fatalf("streamed response: body %v, content %d bytes, type %q, length %d", streamed.Body != nil, len(streamed.Content), streamed.ContentType, streamed.ContentLength)
	}
	got, readErr := io.ReadAll(streamed.Body)
	if readErr != nil || streamed.Body.Close() != nil {
		t.Fatalf("reading the stream: %v", readErr)
	}
	if !bytes.Equal(got, object) {
		t.Fatalf("streamed %d bytes that differ from the %d-byte object", len(got), objectSize)
	}
	if requests.Load() != 1 {
		t.Fatalf("Cloud Storage requests = %d, want 1", requests.Load())
	}
}

// TestVertexGCSVideoDownload is contract C9 / BF20 for Vertex Veo: a video written to the
// caller's bucket is named by a gs:// URI, which is read through the Cloud Storage JSON API
// (objects.get, alt=media) with the key's Google credentials, object slashes escaped, and
// streamed when the request asks for it. The baseline did an HTTP GET on the gs:// URI itself.
func TestVertexGCSVideoDownload(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.RequestURI+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		switch r.URL.Path {
		case "/storage/v1/b/tokun-artifacts/o/tasks/t-1/sample_0.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("VEO-MP4"))
		case "/storage/v1/b/tokun-artifacts/o/tasks/t-1/untyped":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("VEO-MP4"))
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":403,"message":"sa@proj.iam.gserviceaccount.com does not have storage.objects.get access to the Google Cloud Storage object."}}`))
		}
	}))
	defer storage.Close()

	config := &schemas.ProviderConfig{NetworkConfig: schemas.NetworkConfig{DefaultRequestTimeoutInSeconds: 10}}
	config.CheckAndSetDefaults()
	provider, err := NewVertexProvider(config, nil)
	if err != nil {
		t.Fatalf("NewVertexProvider: %v", err)
	}
	base := storage.URL + "/storage/v1"
	newCtx := func() *schemas.BifrostContext {
		return schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	}
	videoID := providerUtils.AddVideoIDProviderSuffix("projects/proj/locations/us-central1/publishers/google/models/veo-3.0-generate-001/operations/op-1", schemas.Vertex)

	bucket, object, err := parseGCSURI("gs://tokun-artifacts/tasks/t-1/sample_0.mp4")
	if err != nil || bucket != "tokun-artifacts" || object != "tasks/t-1/sample_0.mp4" {
		t.Fatalf("parseGCSURI = %q %q %v", bucket, object, err)
	}

	streamed, bifrostErr := provider.fetchGCSVideo(newCtx(), base, "Bearer ya29.token", &schemas.BifrostVideoDownloadRequest{Provider: schemas.Vertex, ID: videoID, Stream: true}, bucket, object, "video/mp4")
	if bifrostErr != nil {
		t.Fatalf("streamed GCS download: %v", bifrostErr.Error)
	}
	if streamed.Body == nil || streamed.Content != nil || streamed.ContentType != "video/mp4" || streamed.ContentLength != int64(len("VEO-MP4")) || streamed.VideoID != videoID {
		t.Fatalf("streamed response = %+v", streamed)
	}
	body, readErr := io.ReadAll(streamed.Body)
	if readErr != nil || streamed.Body.Close() != nil || string(body) != "VEO-MP4" {
		t.Fatalf("streamed body = %q, %v", body, readErr)
	}

	// A caller that did not ask for a stream (the Go SDK) still gets the bytes, and an object
	// stored with a non-video type is served as the type the operation reported.
	buffered, bifrostErr := provider.fetchGCSVideo(newCtx(), base, "Bearer ya29.token", &schemas.BifrostVideoDownloadRequest{Provider: schemas.Vertex, ID: videoID}, bucket, "tasks/t-1/untyped", "video/mp4")
	if bifrostErr != nil || string(buffered.Content) != "VEO-MP4" || buffered.Body != nil || buffered.ContentType != "video/mp4" {
		t.Fatalf("buffered response = %+v, %v", buffered, bifrostErr)
	}

	// Cloud Storage's refusal reaches the caller with its status and message.
	_, bifrostErr = provider.fetchGCSVideo(newCtx(), base, "Bearer ya29.token", &schemas.BifrostVideoDownloadRequest{Provider: schemas.Vertex, ID: videoID, Stream: true}, bucket, "tasks/t-1/denied.mp4", "video/mp4")
	if bifrostErr == nil || bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != http.StatusForbidden || !strings.Contains(bifrostErr.Error.Message, "storage.objects.get") {
		t.Fatalf("want Cloud Storage's 403, got %+v", bifrostErr)
	}

	want := []string{
		"GET /storage/v1/b/tokun-artifacts/o/tasks%2Ft-1%2Fsample_0.mp4?alt=media Bearer ya29.token",
		"GET /storage/v1/b/tokun-artifacts/o/tasks%2Ft-1%2Funtyped?alt=media Bearer ya29.token",
		"GET /storage/v1/b/tokun-artifacts/o/tasks%2Ft-1%2Fdenied.mp4?alt=media Bearer ya29.token",
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("Cloud Storage calls = %q, want %q", calls, want)
	}

	// A gs:// location without an object is refused before any call.
	if _, bifrostErr := provider.downloadGCSVideo(newCtx(), schemas.Key{}, &schemas.BifrostVideoDownloadRequest{ID: videoID}, "gs://tokun-artifacts", "video/mp4"); bifrostErr == nil || !strings.Contains(bifrostErr.Error.Message, "expected gs://bucket/object") {
		t.Fatalf("want an invalid-location error, got %+v", bifrostErr)
	}
}

// TXE-7372: a Gemini image model on Vertex reuses the Gemini image converter. A generation and an
// edit that Vertex serves on the priority tier (usageMetadata.trafficType ON_DEMAND_PRIORITY) come
// back with that tier on the response, which cost reads. The offline harness has no Vertex
// provider (it needs Google OAuth), so this pins the Vertex route.
func TestVertexGeminiImageCarriesTheServedTier(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"inlineData":{"mimeType":"image/png","data":"aW1n"}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":1120,"totalTokenCount":1132,"trafficType":"ON_DEMAND_PRIORITY","candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":1120}]}}`))
	}))
	defer upstream.Close()

	config := &schemas.ProviderConfig{NetworkConfig: schemas.NetworkConfig{DefaultRequestTimeoutInSeconds: 10}}
	config.CheckAndSetDefaults()
	provider, err := NewVertexProvider(config, nil)
	if err != nil {
		t.Fatalf("NewVertexProvider: %v", err)
	}
	for _, client := range []*fasthttp.Client{provider.client, provider.streamingClient} {
		client.Dial = func(string) (net.Conn, error) { return net.Dial("tcp", upstream.Listener.Addr().String()) }
		client.TLSConfig = &tls.Config{InsecureSkipVerify: true}
	}
	key := schemas.Key{VertexKeyConfig: &schemas.VertexKeyConfig{
		ProjectID:       *schemas.NewSecretVar("proj"),
		Region:          *schemas.NewSecretVar("global"),
		AuthCredentials: *schemas.NewSecretVar("test-credentials"),
	}}
	provider.tokenSources.Store(getClientKey(vertexCredentialIdentity(key)), oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"}))
	ctx := func() *schemas.BifrostContext { return schemas.NewBifrostContext(context.Background(), schemas.NoDeadline) }

	generated, bifrostErr := provider.ImageGeneration(ctx(), key, &schemas.BifrostImageGenerationRequest{
		Provider: schemas.Vertex, Model: "gemini-3-pro-image", Input: &schemas.ImageGenerationInput{Prompt: "a lighthouse"},
	})
	if bifrostErr != nil {
		t.Fatalf("ImageGeneration: %s", bifrostErr.GetErrorString())
	}
	if generated.ServiceTier == nil || *generated.ServiceTier != schemas.BifrostServiceTierPriority {
		t.Fatalf("generation ServiceTier = %v, want priority", generated.ServiceTier)
	}

	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")
	edited, bifrostErr := provider.ImageEdit(ctx(), key, &schemas.BifrostImageEditRequest{
		Provider: schemas.Vertex, Model: "gemini-3-pro-image",
		Input: &schemas.ImageEditInput{Prompt: "make the sky purple", Images: []schemas.ImageInput{{Image: png}}},
	})
	if bifrostErr != nil {
		t.Fatalf("ImageEdit: %s", bifrostErr.GetErrorString())
	}
	if edited.ServiceTier == nil || *edited.ServiceTier != schemas.BifrostServiceTierPriority {
		t.Fatalf("edit ServiceTier = %v, want priority", edited.ServiceTier)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 2 {
		t.Fatalf("upstream calls = %v, want a generateContent for each", paths)
	}
	for _, p := range paths {
		if !strings.HasSuffix(p, "/models/gemini-3-pro-image:generateContent") {
			t.Fatalf("upstream path = %s, want gemini-3-pro-image:generateContent", p)
		}
	}
}

// TestVertexVideoDownloadServesTheNamedGCSVideo is TXE-7040: a Veo task with sampleCount 2 wrote
// two objects to the caller's bucket, and /content?index=1 reads the second one. An index
// outside the task's videos is a 400 naming index, and no object is read.
func TestVertexVideoDownloadServesTheNamedGCSVideo(t *testing.T) {
	objects := map[string]string{
		"/storage/v1/b/tokun-out/o/task_123%2Fsample_0.mp4?alt=media": "FIRST-VIDEO-BYTES",
		"/storage/v1/b/tokun-out/o/task_123%2Fsample_1.mp4?alt=media": "SECOND-VIDEO-BYTES",
	}
	var mu sync.Mutex
	var reads []string
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reads = append(reads, r.RequestURI)
		mu.Unlock()
		body, ok := objects[r.RequestURI]
		if !ok || r.Header.Get("Authorization") != "Bearer ya29.token" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = w.Write([]byte(body))
	}))
	defer storage.Close()

	var operation gemini.GenerateVideosOperation
	if err := sonic.Unmarshal([]byte(`{"name":"projects/p/locations/us-central1/publishers/google/models/veo-3.1-generate-001/operations/op-2","done":true,"response":{"videos":[{"gcsUri":"gs://tokun-out/task_123/sample_0.mp4","mimeType":"video/mp4"},{"gcsUri":"gs://tokun-out/task_123/sample_1.mp4","mimeType":"video/mp4"}]}}`), &operation); err != nil {
		t.Fatalf("operation: %v", err)
	}
	task, bifrostErr := gemini.ToBifrostVideoGenerationResponse(&operation, "")
	if bifrostErr != nil || len(task.Videos) != 2 {
		t.Fatalf("task = %+v, %v; want two videos", task, bifrostErr)
	}

	config := &schemas.ProviderConfig{NetworkConfig: schemas.NetworkConfig{DefaultRequestTimeoutInSeconds: 30}}
	config.CheckAndSetDefaults()
	provider, err := NewVertexProvider(config, nil)
	if err != nil {
		t.Fatalf("NewVertexProvider: %v", err)
	}
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	download := func(index *int) (*schemas.BifrostVideoDownloadResponse, *schemas.BifrostError) {
		request := &schemas.BifrostVideoDownloadRequest{Provider: schemas.Vertex, ID: providerUtils.AddVideoIDProviderSuffix(operation.Name, schemas.Vertex), Index: index}
		return provider.downloadTaskVideo(ctx, schemas.Key{}, request, task, func(gcsURI, contentType string) (*schemas.BifrostVideoDownloadResponse, *schemas.BifrostError) {
			bucket, objectKey, err := parseGCSURI(gcsURI)
			if err != nil {
				t.Fatalf("parseGCSURI(%q): %v", gcsURI, err)
			}
			return provider.fetchGCSVideo(ctx, storage.URL+"/storage/v1", "Bearer ya29.token", request, bucket, objectKey, contentType)
		})
	}

	for _, tc := range []struct {
		index *int
		want  string
	}{{nil, "FIRST-VIDEO-BYTES"}, {schemas.Ptr(0), "FIRST-VIDEO-BYTES"}, {schemas.Ptr(1), "SECOND-VIDEO-BYTES"}} {
		resp, bifrostErr := download(tc.index)
		if bifrostErr != nil {
			t.Fatalf("index %v: %v", tc.index, bifrostErr.Error)
		}
		if string(resp.Content) != tc.want {
			t.Fatalf("index %v served %q, want %q", tc.index, resp.Content, tc.want)
		}
	}

	mu.Lock()
	readsBefore := len(reads)
	mu.Unlock()
	_, bifrostErr = download(schemas.Ptr(2))
	if bifrostErr == nil || bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != http.StatusBadRequest || bifrostErr.Error.Param != "index" {
		t.Fatalf("index 2 of a two-video task: got %+v, want a 400 naming index", bifrostErr)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reads) != readsBefore {
		t.Fatalf("a refused index read %d objects from the bucket", len(reads)-readsBefore)
	}
}

// TestVertexVideoCreateGoesToTheConfiguredBaseURL (TXE-9313): a Veo create sent through a provider
// whose network_config.base_url is set arrives at that base, with the path and the API-key query the
// regional Vertex host would have received. Tokun's offline probe answers Vertex this way.
func TestVertexVideoCreateGoesToTheConfiguredBaseURL(t *testing.T) {
	var mu sync.Mutex
	var gotPath, gotKey string
	standIn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath, gotKey = r.URL.Path, r.URL.Query().Get("key")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"name":"projects/proj/locations/us-central1/publishers/google/models/veo-3.1-generate-001/operations/op-1"}`)
	}))
	defer standIn.Close()

	config := &schemas.ProviderConfig{NetworkConfig: schemas.NetworkConfig{
		BaseURL:                        standIn.URL + "/vertex/",
		AllowPrivateNetwork:            true,
		DefaultRequestTimeoutInSeconds: 10,
	}}
	provider, err := NewVertexProvider(config, nil)
	if err != nil {
		t.Fatalf("NewVertexProvider: %v", err)
	}
	key := schemas.Key{Value: *schemas.NewSecretVar("api-key"), VertexKeyConfig: &schemas.VertexKeyConfig{
		ProjectID: *schemas.NewSecretVar("proj"),
		Region:    *schemas.NewSecretVar("us-central1"),
	}}
	input := schemas.VideoGenerationInput{Prompt: "a marble on a track"}
	_, bifrostErr := provider.VideoGeneration(schemas.NewBifrostContext(context.Background(), schemas.NoDeadline), key,
		&schemas.BifrostVideoGenerationRequest{Provider: schemas.Vertex, Model: "veo-3.1-generate-001", Input: &input})
	if bifrostErr != nil {
		t.Fatalf("VideoGeneration: %+v", bifrostErr)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := "/vertex/v1/projects/proj/locations/us-central1/publishers/google/models/veo-3.1-generate-001:predictLongRunning"; gotPath != want {
		t.Fatalf("the stand-in got %q, want %q", gotPath, want)
	}
	if gotKey != "api-key" {
		t.Fatalf("the stand-in got key %q, want the key's API key", gotKey)
	}
}

// TestVertexAPIURLKeepsTheVertexHostWithoutABaseURL (TXE-9313): without network_config.base_url a
// request goes to the host its URL names, the regional googleapis host as before; with one, the
// scheme and host are replaced and the path and query kept.
func TestVertexAPIURLKeepsTheVertexHostWithoutABaseURL(t *testing.T) {
	regional := getCompleteURLForGeminiEndpoint("veo-3.1-generate-001", "us-central1", "proj", "", ":predictLongRunning") + "?key=k"
	if !strings.HasPrefix(regional, "https://us-central1-aiplatform.googleapis.com/v1/projects/proj/") {
		t.Fatalf("the builder made %q, want the regional host", regional)
	}
	cases := []struct {
		base, raw, want string
	}{
		{"", regional, regional},
		{"http://127.0.0.1:9000", regional, "http://127.0.0.1:9000/v1/projects/proj/locations/us-central1/publishers/google/models/veo-3.1-generate-001:predictLongRunning?key=k"},
		{"http://127.0.0.1:9000/prefix/", "https://aiplatform.us.rep.googleapis.com/v1/projects/p/locations/us/batchPredictionJobs?pageSize=2", "http://127.0.0.1:9000/prefix/v1/projects/p/locations/us/batchPredictionJobs?pageSize=2"},
		{"http://127.0.0.1:9000", "https://aiplatform.googleapis.com?x=1", "http://127.0.0.1:9000?x=1"},
	}
	for _, tc := range cases {
		provider, err := NewVertexProvider(&schemas.ProviderConfig{NetworkConfig: schemas.NetworkConfig{BaseURL: tc.base}}, nil)
		if err != nil {
			t.Fatalf("NewVertexProvider: %v", err)
		}
		if got := provider.apiURL(tc.raw); got != tc.want {
			t.Errorf("base %q: apiURL(%q) = %q, want %q", tc.base, tc.raw, got, tc.want)
		}
	}
}

// BenchmarkVertexAPIURL (TXE-9313) is the cost apiURL adds to every Vertex API request: with no
// base URL (every deployment that sets none), and with one.
func BenchmarkVertexAPIURL(b *testing.B) {
	raw := getCompleteURLForGeminiEndpoint("veo-3.1-generate-001", "us-central1", "proj", "", ":predictLongRunning") + "?key=k"
	for _, tc := range []struct{ name, base string }{{"no_base_url", ""}, {"base_url", "http://127.0.0.1:9000/vertex"}} {
		provider, err := NewVertexProvider(&schemas.ProviderConfig{NetworkConfig: schemas.NetworkConfig{BaseURL: tc.base}}, nil)
		if err != nil {
			b.Fatalf("NewVertexProvider: %v", err)
		}
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = provider.apiURL(raw)
			}
		})
	}
}

// TestEveryVertexAPIRequestGoesThroughAPIURL (TXE-9313) keeps network_config.base_url applying to
// every Vertex API request: each request address the package sets goes through provider.apiURL, but
// for the ones that are not the Vertex API (Cloud Storage reads and writes, and a video URL the
// response hands back), named here by what they set.
func TestEveryVertexAPIRequestGoesThroughAPIURL(t *testing.T) {
	notTheVertexAPI := []string{"gcsStorageBase", "gcsUploadBase", "storageBase", "(*video.URL)", "SetRequestURI(uri)"}
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, f := range files {
		name := f.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(src), "\n") {
			if !strings.Contains(line, "SetRequestURI(") {
				continue
			}
			checked++
			if strings.Contains(line, "SetRequestURI(provider.apiURL(") {
				continue
			}
			exempt := false
			for _, marker := range notTheVertexAPI {
				exempt = exempt || strings.Contains(line, marker)
			}
			if !exempt {
				t.Errorf("%s:%d sets a request address without provider.apiURL, so network_config.base_url does not reach it: %s", name, i+1, strings.TrimSpace(line))
			}
		}
	}
	if checked < 30 {
		t.Fatalf("found %d request addresses in the package, want the 38 it sets: the scan is reading the wrong directory", checked)
	}
}
