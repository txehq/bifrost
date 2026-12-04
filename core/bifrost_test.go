package bifrost

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	crand "crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"math/big"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/capsohq/bifrost/core/internal/testtime"

	"github.com/capsohq/bifrost/core/internal/memtest"
	"github.com/capsohq/bifrost/core/keyselectors"
	"github.com/capsohq/bifrost/core/mcp"
	"github.com/capsohq/bifrost/core/network"
	openaiprovider "github.com/capsohq/bifrost/core/providers/openai"
	providerUtils "github.com/capsohq/bifrost/core/providers/utils"
	schemas "github.com/capsohq/bifrost/core/schemas"
	"github.com/mark3labs/mcp-go/server"
	"github.com/tidwall/gjson"
	"github.com/valyala/fasthttp"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// Mock time.Sleep to avoid real delays in tests
var mockSleep func(time.Duration)

// Override time.Sleep in tests and setup logger
func init() {
	mockSleep = func(d time.Duration) {
		// Do nothing in tests to avoid real delays
	}
}

// Helper function to create test config with specific retry settings
func createTestConfig(maxRetries int, initialBackoff, maxBackoff time.Duration) *schemas.ProviderConfig {
	return &schemas.ProviderConfig{
		NetworkConfig: schemas.NetworkConfig{
			MaxRetries:          maxRetries,
			RetryBackoffInitial: initialBackoff,
			RetryBackoffMax:     maxBackoff,
		},
	}
}

// Helper function to create a BifrostError
func createBifrostError(message string, statusCode *int, errorType *string, isBifrostError bool) *schemas.BifrostError {
	return &schemas.BifrostError{
		IsBifrostError: isBifrostError,
		StatusCode:     statusCode,
		Error: &schemas.ErrorField{
			Message: message,
			Type:    errorType,
		},
	}
}

// Test executeRequestWithRetries - success scenarios
func TestExecuteRequestWithRetries_SuccessScenarios(t *testing.T) {
	config := createTestConfig(3, 100*time.Millisecond, 1*time.Second)
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	logger := NewDefaultLogger(schemas.LogLevelError)
	// Adding dummy tracer to the context
	ctx.SetValue(schemas.BifrostContextKeyTracer, &schemas.NoOpTracer{})
	// Test immediate success
	t.Run("ImmediateSuccess", func(t *testing.T) {
		callCount := 0
		handler := func(_ schemas.Key) (string, *schemas.BifrostError) {
			callCount++
			return "success", nil
		}

		result, err := executeRequestWithRetries(
			ctx,
			config,
			handler,
			nil,
			schemas.ChatCompletionRequest,
			schemas.OpenAI,
			"gpt-4",
			nil,
			logger,
		)

		if callCount != 1 {
			t.Errorf("Expected 1 call, got %d", callCount)
		}
		if result != "success" {
			t.Errorf("Expected 'success', got %s", result)
		}
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	// Test success after retries
	t.Run("SuccessAfterRetries", func(t *testing.T) {
		callCount := 0
		handler := func(_ schemas.Key) (string, *schemas.BifrostError) {
			callCount++
			if callCount <= 2 {
				// First two calls fail with retryable error
				return "", createBifrostError("rate limit exceeded", Ptr(429), nil, false)
			}
			// Third call succeeds
			return "success", nil
		}

		result, err := executeRequestWithRetries(
			ctx,
			config,
			handler,
			nil,
			schemas.ChatCompletionRequest,
			schemas.OpenAI,
			"gpt-4",
			nil,
			logger,
		)

		if callCount != 3 {
			t.Errorf("Expected 3 calls, got %d", callCount)
		}
		if result != "success" {
			t.Errorf("Expected 'success', got %s", result)
		}
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})
}

// Test executeRequestWithRetries - retry limits
func TestExecuteRequestWithRetries_RetryLimits(t *testing.T) {
	config := createTestConfig(2, 100*time.Millisecond, 1*time.Second)
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	ctx.SetValue(schemas.BifrostContextKeyTracer, &schemas.NoOpTracer{})
	logger := NewDefaultLogger(schemas.LogLevelError)
	t.Run("ExceedsMaxRetries", func(t *testing.T) {
		callCount := 0
		handler := func(_ schemas.Key) (string, *schemas.BifrostError) {
			callCount++
			// Always fail with retryable error
			return "", createBifrostError("rate limit exceeded", Ptr(429), nil, false)
		}

		result, err := executeRequestWithRetries(
			ctx,
			config,
			handler,
			nil,
			schemas.ChatCompletionRequest,
			schemas.OpenAI,
			"gpt-4",
			nil,
			logger,
		)

		// Should try: initial + 2 retries = 3 total attempts
		if callCount != 3 {
			t.Errorf("Expected 3 calls (initial + 2 retries), got %d", callCount)
		}
		if result != "" {
			t.Errorf("Expected empty result, got %s", result)
		}
		if err == nil {
			t.Fatal("Expected error after exceeding max retries")
		}
		if err.Error == nil {
			t.Fatal("Expected error structure, got nil")
		}
		if err.Error.Message != "rate limit exceeded" {
			t.Errorf("Expected rate limit error, got %s", err.Error.Message)
		}
	})
}

// Test executeRequestWithRetries - non-retryable errors
func TestExecuteRequestWithRetries_NonRetryableErrors(t *testing.T) {
	config := createTestConfig(3, 100*time.Millisecond, 1*time.Second)
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	ctx.SetValue(schemas.BifrostContextKeyTracer, &schemas.NoOpTracer{})
	testCases := []struct {
		name  string
		error *schemas.BifrostError
	}{
		{
			name:  "BifrostError",
			error: createBifrostError("validation error", nil, nil, true),
		},
		{
			name:  "RequestCancelled",
			error: createBifrostError("request cancelled", nil, Ptr(schemas.ErrRequestCancelled), false),
		},
		{
			name:  "Non-retryable status code",
			error: createBifrostError("bad request", Ptr(400), nil, false),
		},
		{
			name:  "Non-retryable error message",
			error: createBifrostError("invalid model", nil, nil, false),
		},
	}
	logger := NewDefaultLogger(schemas.LogLevelError)
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			callCount := 0
			handler := func(_ schemas.Key) (string, *schemas.BifrostError) {
				callCount++
				return "", tc.error
			}

			result, err := executeRequestWithRetries(
				ctx,
				config,
				handler,
				nil,
				schemas.ChatCompletionRequest,
				schemas.OpenAI,
				"gpt-4",
				nil,
				logger,
			)

			if callCount != 1 {
				t.Errorf("Expected 1 call (no retries), got %d", callCount)
			}
			if result != "" {
				t.Errorf("Expected empty result, got %s", result)
			}
			if err != tc.error {
				t.Error("Expected original error to be returned")
			}
		})
	}
}

// Test executeRequestWithRetries - retryable conditions
func TestExecuteRequestWithRetries_RetryableConditions(t *testing.T) {
	config := createTestConfig(1, 100*time.Millisecond, 1*time.Second)
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	ctx.SetValue(schemas.BifrostContextKeyTracer, &schemas.NoOpTracer{})
	testCases := []struct {
		name  string
		error *schemas.BifrostError
	}{
		{
			name:  "StatusCode_500",
			error: createBifrostError("internal server error", Ptr(500), nil, false),
		},
		{
			name:  "StatusCode_502",
			error: createBifrostError("bad gateway", Ptr(502), nil, false),
		},
		{
			name:  "StatusCode_503",
			error: createBifrostError("service unavailable", Ptr(503), nil, false),
		},
		{
			name:  "StatusCode_504",
			error: createBifrostError("gateway timeout", Ptr(504), nil, false),
		},
		{
			name:  "StatusCode_429",
			error: createBifrostError("too many requests", Ptr(429), nil, false),
		},
		{
			name:  "ErrProviderDoRequest",
			error: createBifrostError(schemas.ErrProviderDoRequest, nil, nil, false),
		},
		{
			name:  "RateLimitMessage",
			error: createBifrostError("rate limit exceeded", nil, nil, false),
		},
		{
			name:  "RateLimitType",
			error: createBifrostError("some error", nil, Ptr("rate_limit"), false),
		},
	}
	logger := NewDefaultLogger(schemas.LogLevelError)

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			callCount := 0
			handler := func(_ schemas.Key) (string, *schemas.BifrostError) {
				callCount++
				return "", tc.error
			}

			result, err := executeRequestWithRetries(
				ctx,
				config,
				handler,
				nil,
				schemas.ChatCompletionRequest,
				schemas.OpenAI,
				"gpt-4",
				nil,
				logger,
			)

			// Should try: initial + 1 retry = 2 total attempts
			if callCount != 2 {
				t.Errorf("Expected 2 calls (initial + 1 retry), got %d", callCount)
			}
			if result != "" {
				t.Errorf("Expected empty result, got %s", result)
			}
			if err != tc.error {
				t.Error("Expected original error to be returned")
			}
		})
	}
}

// Test calculateBackoff - exponential growth (base calculations without jitter)
func TestCalculateBackoff_ExponentialGrowth(t *testing.T) {
	config := createTestConfig(5, 100*time.Millisecond, 5*time.Second)

	// Test the base exponential calculation by checking that results fall within expected ranges
	// Since we can't easily mock rand.Float64, we'll test the bounds instead
	testCases := []struct {
		attempt     int
		minExpected time.Duration
		maxExpected time.Duration
	}{
		{0, 80 * time.Millisecond, 120 * time.Millisecond},    // 100ms ± 20%
		{1, 160 * time.Millisecond, 240 * time.Millisecond},   // 200ms ± 20%
		{2, 320 * time.Millisecond, 480 * time.Millisecond},   // 400ms ± 20%
		{3, 640 * time.Millisecond, 960 * time.Millisecond},   // 800ms ± 20%
		{4, 1280 * time.Millisecond, 1920 * time.Millisecond}, // 1600ms ± 20%
		{5, 2560 * time.Millisecond, 3840 * time.Millisecond}, // 3200ms ± 20%
		{10, 4 * time.Second, 6 * time.Second},                // should be capped at max (5s) ± 20%
	}

	for _, tc := range testCases {
		t.Run(fmt.Sprintf("Attempt_%d", tc.attempt), func(t *testing.T) {
			backoff := calculateBackoff(tc.attempt, config)
			if backoff < tc.minExpected || backoff > tc.maxExpected {
				t.Errorf("Backoff %v outside expected range [%v, %v]", backoff, tc.minExpected, tc.maxExpected)
			}
		})
	}
}

// Test calculateBackoff - jitter bounds
func TestCalculateBackoff_JitterBounds(t *testing.T) {
	config := createTestConfig(3, 100*time.Millisecond, 5*time.Second)

	// Test jitter bounds for multiple attempts
	for attempt := 0; attempt < 3; attempt++ {
		t.Run(fmt.Sprintf("Attempt_%d_JitterBounds", attempt), func(t *testing.T) {
			// Calculate expected base backoff
			baseBackoff := config.NetworkConfig.RetryBackoffInitial * time.Duration(1<<uint(attempt))
			if baseBackoff > config.NetworkConfig.RetryBackoffMax {
				baseBackoff = config.NetworkConfig.RetryBackoffMax
			}

			// Test multiple samples to verify jitter bounds
			for i := 0; i < 100; i++ {
				backoff := calculateBackoff(attempt, config)

				// Jitter should be ±20% (0.8 to 1.2 multiplier), but capped at configured max
				minExpected := time.Duration(float64(baseBackoff) * 0.8)
				maxExpected := min(time.Duration(float64(baseBackoff)*1.2), config.NetworkConfig.RetryBackoffMax)

				if backoff < minExpected || backoff > maxExpected {
					t.Errorf("Backoff %v outside expected range [%v, %v] for attempt %d",
						backoff, minExpected, maxExpected, attempt)
				}
			}
		})
	}
}

// Test calculateBackoff - max backoff cap
func TestCalculateBackoff_MaxBackoffCap(t *testing.T) {
	config := createTestConfig(10, 100*time.Millisecond, 500*time.Millisecond)

	// High attempt numbers should be capped at max backoff
	for attempt := 5; attempt < 10; attempt++ {
		backoff := calculateBackoff(attempt, config)

		// Jitter should never exceed the configured maximum
		if backoff > config.NetworkConfig.RetryBackoffMax {
			t.Errorf("Backoff %v exceeds configured max %v for attempt %d",
				backoff, config.NetworkConfig.RetryBackoffMax, attempt)
		}
	}
}

// Test IsRateLimitErrorMessage - all patterns
func TestIsRateLimitError_AllPatterns(t *testing.T) {
	// Test all patterns from rateLimitPatterns
	patterns := []string{
		"rate limit",
		"rate_limit",
		"ratelimit",
		"too many requests",
		"quota exceeded",
		"quota_exceeded",
		"request limit",
		"throttled",
		"throttling",
		"rate exceeded",
		"limit exceeded",
		"requests per",
		"rpm exceeded",
		"tpm exceeded",
		"tokens per minute",
		"requests per minute",
		"requests per second",
		"api rate limit",
		"usage limit",
		"concurrent requests limit",
		"burst_rate",
		"rate increased",
	}

	for _, pattern := range patterns {
		t.Run(fmt.Sprintf("Pattern_%s", strings.ReplaceAll(pattern, " ", "_")), func(t *testing.T) {
			// Test exact match
			if !IsRateLimitErrorMessage(pattern) {
				t.Errorf("Pattern '%s' should be detected as rate limit error", pattern)
			}

			// Test case insensitive - uppercase
			if !IsRateLimitErrorMessage(strings.ToUpper(pattern)) {
				t.Errorf("Uppercase pattern '%s' should be detected as rate limit error", strings.ToUpper(pattern))
			}

			// Test case insensitive - mixed case
			if !IsRateLimitErrorMessage(cases.Title(language.English).String(pattern)) {
				t.Errorf("Title case pattern '%s' should be detected as rate limit error", cases.Title(language.English).String(pattern))
			}

			// Test as part of larger message
			message := fmt.Sprintf("Error: %s occurred", pattern)
			if !IsRateLimitErrorMessage(message) {
				t.Errorf("Pattern '%s' in message '%s' should be detected", pattern, message)
			}

			// Test with prefix and suffix
			message = fmt.Sprintf("API call failed due to %s - please retry later", pattern)
			if !IsRateLimitErrorMessage(message) {
				t.Errorf("Pattern '%s' in complex message should be detected", pattern)
			}
		})
	}
}

// Test IsRateLimitErrorMessage - negative cases
func TestIsRateLimitError_NegativeCases(t *testing.T) {
	negativeCases := []string{
		"",
		"invalid request",
		"authentication failed",
		"model not found",
		"internal server error",
		"bad gateway",
		"service unavailable",
		"timeout",
		"connection refused",
		"rate",     // partial match shouldn't trigger
		"limit",    // partial match shouldn't trigger
		"quota",    // partial match shouldn't trigger
		"throttle", // partial match shouldn't trigger (need 'throttled' or 'throttling')
	}

	for _, testCase := range negativeCases {
		t.Run(fmt.Sprintf("Negative_%s", strings.ReplaceAll(testCase, " ", "_")), func(t *testing.T) {
			if IsRateLimitErrorMessage(testCase) {
				t.Errorf("Message '%s' should NOT be detected as rate limit error", testCase)
			}
		})
	}
}

// Test IsRateLimitErrorMessage - edge cases
func TestIsRateLimitError_EdgeCases(t *testing.T) {
	t.Run("EmptyString", func(t *testing.T) {
		if IsRateLimitErrorMessage("") {
			t.Error("Empty string should not be detected as rate limit error")
		}
	})

	t.Run("OnlyWhitespace", func(t *testing.T) {
		if IsRateLimitErrorMessage("   \t\n  ") {
			t.Error("Whitespace-only string should not be detected as rate limit error")
		}
	})

	t.Run("UnicodeCharacters", func(t *testing.T) {
		// Test with unicode characters that might affect case conversion
		message := "RATE LIMIT exceeded 🚫"
		if !IsRateLimitErrorMessage(message) {
			t.Error("Message with unicode should still detect rate limit pattern")
		}
	})

	t.Run("DashScopeErrorCode", func(t *testing.T) {
		// DashScope returns "limit_burst_rate" as the error code
		if !IsRateLimitErrorMessage("limit_burst_rate") {
			t.Error("DashScope error code 'limit_burst_rate' should be detected as rate limit error")
		}
	})

	t.Run("DashScopeErrorMessage", func(t *testing.T) {
		// DashScope returns this as the error message
		if !IsRateLimitErrorMessage("Request rate increased too quickly, please slow down and try again") {
			t.Error("DashScope error message should be detected as rate limit error")
		}
	})
}

// Test retry logging and attempt counting
func TestExecuteRequestWithRetries_LoggingAndCounting(t *testing.T) {
	config := createTestConfig(2, 50*time.Millisecond, 1*time.Second)
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	ctx.SetValue(schemas.BifrostContextKeyTracer, &schemas.NoOpTracer{})
	// Capture calls and timing for verification
	var attemptCounts []int
	callCount := 0

	handler := func(_ schemas.Key) (string, *schemas.BifrostError) {
		callCount++
		attemptCounts = append(attemptCounts, callCount)

		if callCount <= 2 {
			// First two calls fail with retryable error
			return "", createBifrostError("rate limit exceeded", Ptr(429), nil, false)
		}
		// Third call succeeds
		return "success", nil
	}
	logger := NewDefaultLogger(schemas.LogLevelError)

	result, err := executeRequestWithRetries(
		ctx,
		config,
		handler,
		nil,
		schemas.ChatCompletionRequest,
		schemas.OpenAI,
		"gpt-4",
		nil,
		logger,
	)

	// Verify call progression
	if len(attemptCounts) != 3 {
		t.Errorf("Expected 3 attempts, got %d", len(attemptCounts))
	}

	for i, count := range attemptCounts {
		if count != i+1 {
			t.Errorf("Attempt %d should have call count %d, got %d", i, i+1, count)
		}
	}

	if result != "success" {
		t.Errorf("Expected success result, got %s", result)
	}

	if err != nil {
		t.Errorf("Expected no error, got %v", err)
	}
}

// TestCreateBaseProvider_CustomTypesafeBase pins that typesafe is accepted as a
// custom provider base and that the provider answers to the custom name, while
// a base outside SupportedBaseProviders is still refused.
func TestCreateBaseProvider_CustomTypesafeBase(t *testing.T) {
	bifrost := &Bifrost{logger: NewDefaultLogger(schemas.LogLevelError)}
	provider, err := bifrost.createBaseProvider("my-typesafe", &schemas.ProviderConfig{
		NetworkConfig: schemas.NetworkConfig{BaseURL: "http://127.0.0.1:1", DefaultRequestTimeoutInSeconds: 1},
		CustomProviderConfig: &schemas.CustomProviderConfig{
			BaseProviderType: schemas.Typesafe,
		},
	})
	if err != nil {
		t.Fatalf("typesafe must be a supported base provider: %v", err)
	}
	if provider.GetProviderKey() != schemas.ModelProvider("my-typesafe") {
		t.Fatalf("expected custom provider key my-typesafe, got %q", provider.GetProviderKey())
	}

	_, err = bifrost.createBaseProvider("my-vertex", &schemas.ProviderConfig{
		CustomProviderConfig: &schemas.CustomProviderConfig{BaseProviderType: schemas.Vertex},
	})
	if err == nil || !strings.Contains(err.Error(), "unsupported base provider type") {
		t.Fatalf("vertex is not a supported base provider, got err=%v", err)
	}
}

// https://github.com/capsohq/bifrost/issues/6784: an OpenAI-compatible upstream that ends
// generation on finish_reason, never sends [DONE] and then parks the connection behind SSE
// heartbeats holds the stream open indefinitely — heartbeat bytes reset the idle timer without
// making semantic progress. custom_provider_config.does_not_send_done_marker is the operator's
// declaration that finish_reason is terminal for this upstream; this pins the whole path, from
// the account config through the per-attempt context stamp to the provider's read loop.
func TestCustomProviderDoesNotSendDoneMarkerEndsParkedStream(t *testing.T) {
	const chunk = `data: {"id":"chatcmpl-repro","object":"chat.completion.chunk","created":1,"model":"repro-model",` +
		`"choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":null}]}` + "\n\n" +
		`data: {"id":"chatcmpl-repro","object":"chat.completion.chunk","created":1,"model":"repro-model",` +
		`"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, ok := w.(http.Flusher)
		if !ok {
			return
		}
		if _, err := w.Write([]byte(chunk)); err != nil {
			return
		}
		fl.Flush()

		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-ticker.C:
				if _, err := w.Write([]byte(": ping\n\n")); err != nil {
					return
				}
				fl.Flush()
			}
		}
	}))
	defer server.Close()

	const customProvider = schemas.ModelProvider("custom-openai")
	account := NewMockAccount()
	account.AddProviderWithBaseURL(customProvider, 1, 1, server.URL)
	account.configs[customProvider].NetworkConfig.MaxRetries = 0
	account.SetCustomProviderConfig(customProvider, &schemas.CustomProviderConfig{
		BaseProviderType:      schemas.OpenAI,
		DoesNotSendDoneMarker: true,
	})
	account.SetKeysForProvider(customProvider, []schemas.Key{
		{ID: "custom-key", Value: *schemas.NewSecretVar("sk-custom"), Models: schemas.WhiteList{"*"}, Weight: 100},
	})

	client := newStreamTestClient(t, account)
	ctx, cancel := schemas.NewBifrostContextWithCancel(context.Background())
	defer cancel()

	stream, bifrostErr := client.ChatCompletionStreamRequest(ctx, &schemas.BifrostChatRequest{
		Provider: customProvider,
		Model:    "repro-model",
		Input: []schemas.ChatMessage{{
			Role:    schemas.ChatMessageRoleUser,
			Content: &schemas.ChatMessageContent{ContentStr: Ptr("hi")},
		}},
	})
	if bifrostErr != nil {
		t.Fatalf("stream request failed: %v", bifrostErr)
	}

	type drained struct {
		content string
		errs    []string
	}
	done := make(chan drained, 1)
	go func() {
		content, errs := drainChatStream(stream)
		done <- drained{content: content, errs: errs}
	}()

	select {
	case result := <-done:
		if len(result.errs) > 0 {
			t.Fatalf("stream carried errors: %v", result.errs)
		}
		if result.content != "hello" {
			t.Errorf("expected the streamed content to survive the early break, got %q", result.content)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("stream never terminated: does_not_send_done_marker did not reach the provider read loop")
	}
}

// TestExecuteRequestWithRetries_529RetriesSameKeyWithoutRotation pins the behavior behind the
// transient classification. TestClassifyFailure_StatusOnly only proves 529 is *classified* as
// transient; this proves executeRequestWithRetries acts on that classification (retry on the
// same key, with no rotation), which is the part that would actually regress.
//
// 529 is Anthropic's overloaded_error: "the API experiences high traffic across all users"
// (platform.claude.com/docs/en/api/errors). It says nothing about this credential, so rotating
// would burn every key in the pool on a condition none of them can avoid.
func TestExecuteRequestWithRetries_529RetriesSameKeyWithoutRotation(t *testing.T) {
	config := createTestConfig(2, 0, 0)
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	ctx.SetValue(schemas.BifrostContextKeyTracer, &schemas.NoOpTracer{})
	logger := NewDefaultLogger(schemas.LogLevelError)

	keyA := schemas.Key{ID: "key-a", Name: "Key A", Value: *schemas.NewSecretVar("sk-a"), Weight: 1}
	keyB := schemas.Key{ID: "key-b", Name: "Key B", Value: *schemas.NewSecretVar("sk-b"), Weight: 1}

	// Rotation-capable provider: it hands out key-b the moment key-a is marked used or dead.
	// A nil keyProvider would make this test vacuous — the rotation path is what's under test.
	keyProvider := func(usedKeyIDs, deadKeyIDs map[string]bool) (schemas.Key, error) {
		if usedKeyIDs[keyA.ID] || deadKeyIDs[keyA.ID] {
			return keyB, nil
		}
		return keyA, nil
	}

	var seenKeyIDs []string
	callCount := 0
	handler := func(k schemas.Key) (string, *schemas.BifrostError) {
		seenKeyIDs = append(seenKeyIDs, k.ID)
		callCount++
		if callCount == 1 {
			return "", createBifrostError("overloaded_error", Ptr(529), Ptr("overloaded_error"), false)
		}
		return "recovered", nil
	}

	result, err := executeRequestWithRetries(ctx, config, handler, keyProvider,
		schemas.ChatCompletionRequest, schemas.Anthropic, "claude-sonnet-4-5", nil, logger)

	if err != nil {
		t.Fatalf("expected 529 to be retried to success, got error: %v", err)
	}
	if result != "recovered" {
		t.Errorf("expected 'recovered', got %q", result)
	}
	if len(seenKeyIDs) != 2 {
		t.Fatalf("expected 2 attempts (529 then success), got %d: %v", len(seenKeyIDs), seenKeyIDs)
	}
	for i, id := range seenKeyIDs {
		if id != keyA.ID {
			t.Errorf("attempt %d used %s, expected the same key %s throughout (sequence: %v); "+
				"529 is capacity-wide and must not rotate credentials", i+1, id, keyA.ID, seenKeyIDs)
		}
	}
}

// Benchmark calculateBackoff performance
func BenchmarkCalculateBackoff(b *testing.B) {
	config := createTestConfig(10, 100*time.Millisecond, 5*time.Second)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		calculateBackoff(i%10, config)
	}
}

// BenchmarkAgentContinuationChecksOnPlainRequest measures what the MCP agent-loop continuation
// and MCP-instructions cache-placement checks add to a request that uses neither: one context
// lookup each, expected to allocate nothing.
func BenchmarkAgentContinuationChecksOnPlainRequest(b *testing.B) {
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	ctx.SetValue(schemas.BifrostContextKeyRequestedModel, "gpt-4o-mini")
	input := []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("hi")}}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if agentContinuationRoute(ctx) != nil || injectedMCPInstructionsChatIndex(ctx, input) != -1 {
			b.Fatal("plain request read as an agent continuation")
		}
	}
}

// BenchmarkAttachRealtimeIncurredUsage is what TXE-7383 adds to a realtime admission refusal: a
// context lookup when the settlement carries nothing (every ordinary refusal), and the final-chunk
// mark plus a deep copy of the incurred usage when it carries text messages.
func BenchmarkAttachRealtimeIncurredUsage(b *testing.B) {
	for _, tc := range []struct {
		name     string
		incurred *schemas.BifrostLLMUsage
	}{
		{"nothing_incurred", nil},
		{"text_messages_incurred", &schemas.BifrostLLMUsage{TextMessages: Ptr(2)}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
			if tc.incurred != nil {
				ctx.SetValue(schemas.BifrostContextKeyRealtimeIncurredUsage, tc.incurred)
			}
			b.ReportAllocs()
			for b.Loop() {
				refusal := &schemas.BifrostError{}
				attachRealtimeIncurredUsage(ctx, refusal)
			}
		})
	}
}

// BenchmarkDrainAndAttachPluginLogsNoLogs measures the drain RunRealtimeTurnPreHooks now
// runs on every realtime or Live turn (upstream #8738), on a turn where no plugin logged.
func BenchmarkDrainAndAttachPluginLogsNoLogs(b *testing.B) {
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	b.ReportAllocs()
	for b.Loop() {
		drainAndAttachPluginLogs(ctx)
	}
}

// Benchmark IsRateLimitErrorMessage performance
func BenchmarkIsRateLimitError(b *testing.B) {
	messages := []string{
		"rate limit exceeded",
		"too many requests",
		"quota exceeded",
		"throttled by provider",
		"API rate limit reached",
		"not a rate limit error",
		"authentication failed",
		"model not found",
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		IsRateLimitErrorMessage(messages[i%len(messages)])
	}
}

// Mock Account implementation for testing UpdateProvider
type MockAccount struct {
	mu      sync.RWMutex
	configs map[schemas.ModelProvider]*schemas.ProviderConfig
	keys    map[schemas.ModelProvider][]schemas.Key
	// keyLookups counts GetKeysForProvider calls per provider
	keyLookups sync.Map
}

func NewMockAccount() *MockAccount {
	return &MockAccount{
		configs: make(map[schemas.ModelProvider]*schemas.ProviderConfig),
		keys:    make(map[schemas.ModelProvider][]schemas.Key),
	}
}

func (ma *MockAccount) AddProvider(provider schemas.ModelProvider, concurrency int, bufferSize int) {
	ma.AddProviderWithBaseURL(provider, concurrency, bufferSize, "")
}

func (ma *MockAccount) AddProviderWithBaseURL(provider schemas.ModelProvider, concurrency int, bufferSize int, baseURL string) {
	ma.mu.Lock()
	defer ma.mu.Unlock()
	ma.configs[provider] = &schemas.ProviderConfig{
		NetworkConfig: schemas.NetworkConfig{
			BaseURL:                        baseURL,
			DefaultRequestTimeoutInSeconds: 300,
			MaxRetries:                     3,
			RetryBackoffInitial:            500 * time.Millisecond,
			RetryBackoffMax:                5 * time.Second,
		},
		ConcurrencyAndBufferSize: schemas.ConcurrencyAndBufferSize{
			Concurrency: concurrency,
			BufferSize:  bufferSize,
		},
	}

	ma.keys[provider] = []schemas.Key{
		{
			ID:     fmt.Sprintf("test-key-%s", provider),
			Value:  *schemas.NewSecretVar(fmt.Sprintf("sk-test-%s", provider)),
			Weight: 100,
		},
	}
}

func (ma *MockAccount) UpdateProviderConfig(provider schemas.ModelProvider, concurrency int, bufferSize int) {
	ma.mu.Lock()
	defer ma.mu.Unlock()
	if config, exists := ma.configs[provider]; exists {
		config.ConcurrencyAndBufferSize.Concurrency = concurrency
		config.ConcurrencyAndBufferSize.BufferSize = bufferSize
	}
}

func (ma *MockAccount) GetConfiguredProviders() ([]schemas.ModelProvider, error) {
	ma.mu.RLock()
	defer ma.mu.RUnlock()
	providers := make([]schemas.ModelProvider, 0, len(ma.configs))
	for provider := range ma.configs {
		providers = append(providers, provider)
	}
	return providers, nil
}

func (ma *MockAccount) GetConfigForProvider(provider schemas.ModelProvider) (*schemas.ProviderConfig, error) {
	ma.mu.RLock()
	defer ma.mu.RUnlock()
	if config, exists := ma.configs[provider]; exists {
		// Return a copy to simulate real behavior
		configCopy := *config
		return &configCopy, nil
	}
	return nil, fmt.Errorf("provider %s not configured", provider)
}

func (ma *MockAccount) GetKeysForProvider(ctx context.Context, provider schemas.ModelProvider) ([]schemas.Key, error) {
	counter, _ := ma.keyLookups.LoadOrStore(provider, &atomic.Int64{})
	counter.(*atomic.Int64).Add(1)

	ma.mu.RLock()
	defer ma.mu.RUnlock()
	if keys, exists := ma.keys[provider]; exists {
		return keys, nil
	}
	return nil, fmt.Errorf("no keys for provider %s", provider)
}

func (ma *MockAccount) SetKeysForProvider(provider schemas.ModelProvider, keys []schemas.Key) {
	ma.mu.Lock()
	defer ma.mu.Unlock()
	ma.keys[provider] = keys
}

func (ma *MockAccount) SetCustomProviderConfig(provider schemas.ModelProvider, customConfig *schemas.CustomProviderConfig) {
	ma.mu.Lock()
	defer ma.mu.Unlock()
	if config, exists := ma.configs[provider]; exists {
		config.CustomProviderConfig = customConfig
	}
}

func (ma *MockAccount) KeyLookupCount(provider schemas.ModelProvider) int64 {
	if counter, ok := ma.keyLookups.Load(provider); ok {
		return counter.(*atomic.Int64).Load()
	}
	return 0
}

type countingTracer struct {
	schemas.NoOpTracer
	flushed atomic.Int32
}

func (t *countingTracer) CreateTrace(_ string, _ ...string) string {
	return "trace-ws-final"
}

func (t *countingTracer) CompleteAndFlushTrace(_ string) {
	t.flushed.Add(1)
}

func TestFilterProvidersByContext(t *testing.T) {
	providers := []schemas.ModelProvider{
		schemas.OpenAI,
		schemas.Anthropic,
		schemas.Mistral,
	}

	t.Run("no context filter keeps all providers", func(t *testing.T) {
		filtered := filterProvidersByContext(nil, providers)
		if len(filtered) != len(providers) {
			t.Fatalf("expected all providers, got %v", filtered)
		}
	})

	t.Run("available providers restrict list models fanout", func(t *testing.T) {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		ctx.SetValue(schemas.BifrostContextKeyAvailableProviders, []schemas.ModelProvider{schemas.Anthropic})

		filtered := filterProvidersByContext(ctx, providers)
		if len(filtered) != 1 || filtered[0] != schemas.Anthropic {
			t.Fatalf("expected only anthropic, got %v", filtered)
		}
	})

	t.Run("empty available providers denies all providers", func(t *testing.T) {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		ctx.SetValue(schemas.BifrostContextKeyAvailableProviders, []schemas.ModelProvider{})

		filtered := filterProvidersByContext(ctx, providers)
		if len(filtered) != 0 {
			t.Fatalf("expected no providers, got %v", filtered)
		}
	})

	t.Run("malformed available providers fails closed", func(t *testing.T) {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		ctx.SetValue(schemas.BifrostContextKeyAvailableProviders, "openai")

		filtered := filterProvidersByContext(ctx, providers)
		if len(filtered) != 0 {
			t.Fatalf("expected no providers for malformed context value, got %v", filtered)
		}
	})
}

// TestListAllModels_CustomProviderAllowedRequestsGate covers the fan-out gate:
// a custom provider that disables list_models via allowed_requests must not be
// dispatched at all, while providers that allow it — explicitly or by leaving
// AllowedRequests nil, which permits every operation — still report their models.
// The key lookup count is what separates "skipped" from "dispatched and bounced":
// both end up contributing no models to the aggregated response.
func TestListAllModels_CustomProviderAllowedRequestsGate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"object":"list","data":[{"id":"model-a","object":"model","created":0,"owned_by":"test"}]}`)
	}))
	defer server.Close()

	tests := []struct {
		name            string
		provider        schemas.ModelProvider
		allowedRequests *schemas.AllowedRequests
		wantDispatched  bool
	}{
		{
			name:            "nil allowed requests allows all operations",
			provider:        schemas.ModelProvider("custom-openai-nil"),
			allowedRequests: nil,
			wantDispatched:  true,
		},
		{
			name:            "list models explicitly allowed",
			provider:        schemas.ModelProvider("custom-openai-allowed"),
			allowedRequests: &schemas.AllowedRequests{ListModels: true},
			wantDispatched:  true,
		},
		{
			name:            "list models explicitly disallowed",
			provider:        schemas.ModelProvider("custom-openai-gated"),
			allowedRequests: &schemas.AllowedRequests{ListModels: false},
			wantDispatched:  false,
		},
	}

	// All cases share one fan-out so the gate is exercised the way it runs in
	// production: a mix of gated and ungated providers in a single pass.
	account := NewMockAccount()
	for _, tt := range tests {
		account.AddProviderWithBaseURL(tt.provider, 1, 1, server.URL)
		account.SetKeysForProvider(tt.provider, []schemas.Key{
			{
				ID:     fmt.Sprintf("test-key-%s", tt.provider),
				Value:  *schemas.NewSecretVar(fmt.Sprintf("sk-test-%s", tt.provider)),
				Models: schemas.WhiteList{"*"},
				Weight: 100,
			},
		})
		account.SetCustomProviderConfig(tt.provider, &schemas.CustomProviderConfig{
			BaseProviderType: schemas.OpenAI,
			AllowedRequests:  tt.allowedRequests,
		})
	}

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	client, err := Init(ctx, schemas.BifrostConfig{
		Account: account,
		Logger:  NewDefaultLogger(schemas.LogLevelError),
	})
	if err != nil {
		t.Fatalf("Error initializing Bifrost: %v", err)
	}
	defer client.Shutdown()

	response, bifrostErr := client.ListAllModels(ctx, &schemas.BifrostListModelsRequest{})
	if bifrostErr != nil {
		t.Fatalf("ListAllModels returned error: %v", bifrostErr)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			keyLookups := account.KeyLookupCount(tt.provider)
			foundModels := false
			for _, model := range response.Data {
				if strings.HasPrefix(model.ID, string(tt.provider)+"/") {
					foundModels = true
					break
				}
			}

			if tt.wantDispatched {
				if keyLookups == 0 {
					t.Error("expected provider to be dispatched, got 0 key lookups")
				}
				if !foundModels {
					t.Errorf("expected models from provider, got %+v", response.Data)
				}
				return
			}

			if keyLookups != 0 {
				t.Errorf("expected provider to be skipped before key selection, got %d key lookups", keyLookups)
			}
			if foundModels {
				t.Errorf("expected no models from skipped provider, got %+v", response.Data)
			}
		})
	}
}

func TestRunStreamPreHooks_FinalChunkFlushesTrace(t *testing.T) {
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	account := NewMockAccount()
	tracer := &countingTracer{}

	client, err := Init(ctx, schemas.BifrostConfig{
		Account: account,
		Tracer:  tracer,
		Logger:  NewDefaultLogger(schemas.LogLevelError),
	})
	if err != nil {
		t.Fatalf("Error initializing Bifrost: %v", err)
	}
	defer client.Shutdown()

	hooks, bifrostErr := client.RunStreamPreHooks(ctx, &schemas.BifrostRequest{
		RequestType: schemas.WebSocketResponsesRequest,
		ResponsesRequest: &schemas.BifrostResponsesRequest{
			Provider: schemas.OpenAI,
			Model:    "gpt-4o-mini",
		},
	})
	if bifrostErr != nil {
		t.Fatalf("RunStreamPreHooks returned error: %v", bifrostErr)
	}
	defer hooks.Cleanup()

	ctx.SetValue(schemas.BifrostContextKeyStreamEndIndicator, true)
	_, bifrostErr = hooks.PostHookRunner(ctx, &schemas.BifrostResponse{
		ResponsesResponse: &schemas.BifrostResponsesResponse{
			Object:    "response",
			CreatedAt: int(time.Now().Unix()),
			Model:     "gpt-4o-mini",
		},
	}, nil)
	if bifrostErr != nil {
		t.Fatalf("PostHookRunner returned error: %v", bifrostErr)
	}

	if tracer.flushed.Load() != 1 {
		t.Fatalf("expected trace flush count 1, got %d", tracer.flushed.Load())
	}
}

// mockKVStore implements schemas.KVStore for session stickiness tests.
type mockKVStore struct {
	mu   sync.RWMutex
	data map[string]struct {
		value any
		ttl   time.Duration
	}
}

func newMockKVStore() *mockKVStore {
	return &mockKVStore{data: make(map[string]struct {
		value any
		ttl   time.Duration
	})}
}

func (m *mockKVStore) Get(key string) (any, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if e, ok := m.data[key]; ok {
		return e.value, nil
	}
	return nil, fmt.Errorf("key not found")
}

func (m *mockKVStore) SetWithTTL(key string, value any, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = struct {
		value any
		ttl   time.Duration
	}{value: value, ttl: ttl}
	return nil
}

func (m *mockKVStore) SetNXWithTTL(key string, value any, ttl time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.data[key]; ok {
		return false, nil
	}
	m.data[key] = struct {
		value any
		ttl   time.Duration
	}{value: value, ttl: ttl}
	return true, nil
}

func (m *mockKVStore) Delete(key string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.data[key]; ok {
		delete(m.data, key)
		return true, nil
	}
	return false, nil
}

// Test selectKeyFromProviderForModelWithPool with session stickiness: nothing is bound until a
// request is served, and a bound key then comes back alone with rotation off.
func TestSelectKeyFromProviderForModel_SessionStickiness(t *testing.T) {
	kvStore := newMockKVStore()
	account := NewMockAccount()
	account.AddProvider(schemas.OpenAI, 5, 1000)
	// Use 2 keys so the pool can rotate (single key returns early)
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
		{ID: "key-a", Name: "Key A", Value: *schemas.NewSecretVar("sk-a"), Models: schemas.WhiteList{"*"}, Weight: 1},
		{ID: "key-b", Name: "Key B", Value: *schemas.NewSecretVar("sk-b"), Models: schemas.WhiteList{"*"}, Weight: 1},
	})

	var keySelectorCalls int
	deterministicSelector := func(ctx *schemas.BifrostContext, keys []schemas.Key, _ schemas.ModelProvider, _ string) (schemas.Key, error) {
		keySelectorCalls++
		return keys[0], nil // always return first key
	}

	ctx := context.Background()
	bifrost, err := Init(ctx, schemas.BifrostConfig{
		Account:     account,
		Logger:      NewDefaultLogger(schemas.LogLevelError),
		KVStore:     kvStore,
		KeySelector: deterministicSelector,
	})
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}

	bfCtx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	bfCtx.SetValue(schemas.BifrostContextKeySessionID, "sess-123")

	// First request: nothing bound, so the whole pool comes back with rotation allowed and the
	// pool builder neither selects nor writes.
	keys1, canRotate1, err := bifrost.selectKeyFromProviderForModelWithPool(bfCtx, schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4", schemas.OpenAI)
	if err != nil {
		t.Fatalf("first selectKeyFromProviderForModelWithPool: %v", err)
	}
	if !canRotate1 || len(keys1) != 2 {
		t.Fatalf("first call: got %d keys canRotate=%v, want the full pool with rotation", len(keys1), canRotate1)
	}
	if keySelectorCalls != 0 {
		t.Errorf("first call: the pool builder should not select, got %d keySelector calls", keySelectorCalls)
	}
	kvKey := SessionStateKey(bfCtx, SessionStateKindKey, string(schemas.OpenAI), "gpt-4")
	if _, err := kvStore.Get(kvKey); err == nil {
		t.Error("session bound before anything served it")
	}

	// The request is served by key-a, which binds the session to it.
	bfCtx.SetValue(schemas.BifrostContextKeySelectedKeyID, "key-a")
	route := schemas.Route{Provider: schemas.OpenAI, Model: "gpt-4"}
	bifrost.observeSessionOutcome(bfCtx, route, &route, false, false, nil)
	if raw, err := kvStore.Get(kvKey); err != nil || raw != "key-a" {
		t.Errorf("kvstore after the request served: expected key-a, got %v (err=%v)", raw, err)
	}

	// Second request: the bound key comes first with the rest of the pool behind it, rotation off,
	// selector not consulted.
	keys2, canRotate2, err := bifrost.selectKeyFromProviderForModelWithPool(bfCtx, schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4", schemas.OpenAI)
	if err != nil {
		t.Fatalf("second selectKeyFromProviderForModelWithPool: %v", err)
	}
	if canRotate2 {
		t.Error("second call: canRotate should be false for a session-bound key")
	}
	if len(keys2) != 2 || keys2[0].ID != "key-a" || keys2[1].ID != "key-b" {
		t.Errorf("second call: expected [key-a key-b] (bound first), got %v", keys2)
	}
	if keySelectorCalls != 0 {
		t.Errorf("second call: keySelector should not run, got %d calls", keySelectorCalls)
	}
}

// Test selectKeyFromProviderForModelWithPool - no stickiness when session ID absent
func TestSelectKeyFromProviderForModel_NoStickinessWithoutSessionID(t *testing.T) {
	kvStore := newMockKVStore()
	account := NewMockAccount()
	account.AddProvider(schemas.OpenAI, 5, 1000)
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
		{ID: "key-a", Name: "Key A", Value: *schemas.NewSecretVar("sk-a"), Models: schemas.WhiteList{"*"}, Weight: 1},
		{ID: "key-b", Name: "Key B", Value: *schemas.NewSecretVar("sk-b"), Models: schemas.WhiteList{"*"}, Weight: 1},
	})

	var keySelectorCalls int
	deterministicSelector := func(ctx *schemas.BifrostContext, keys []schemas.Key, _ schemas.ModelProvider, _ string) (schemas.Key, error) {
		keySelectorCalls++
		return keys[0], nil
	}

	ctx := context.Background()
	bifrost, err := Init(ctx, schemas.BifrostConfig{
		Account:     account,
		Logger:      NewDefaultLogger(schemas.LogLevelError),
		KVStore:     kvStore,
		KeySelector: deterministicSelector,
	})
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}

	bfCtx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	// No session ID set — pool is returned with canRotate=true; keySelector is called each time.

	for i := 0; i < 2; i++ {
		pool, canRotate, err := bifrost.selectKeyFromProviderForModelWithPool(bfCtx, schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4", schemas.OpenAI)
		if err != nil {
			t.Fatalf("selectKeyFromProviderForModelWithPool call %d: %v", i+1, err)
		}
		if !canRotate {
			t.Fatalf("call %d: canRotate should be true without a session id", i+1)
		}
		if len(pool) == 0 {
			t.Fatalf("call %d: expected non-empty pool", i+1)
		}
	}
	if keySelectorCalls != 0 {
		t.Errorf("expected 0 keySelector calls from pool building (no session id), got %d", keySelectorCalls)
	}
	// KVStore should not have a sticky entry for an empty session id
	kvStore.mu.RLock()
	entries := len(kvStore.data)
	kvStore.mu.RUnlock()
	if entries != 0 {
		t.Errorf("kvstore should not have a sticky entry for an empty session id, got %d entries", entries)
	}
}

// TestSelectKeyFromProviderForModel_SessionStickinessNoRotation verifies that once a session
// is bound to a key, rate-limit retries reuse that key rather than rotating to another.
func TestSelectKeyFromProviderForModel_SessionStickinessNoRotation(t *testing.T) {
	kvStore := newMockKVStore()
	account := NewMockAccount()
	account.AddProvider(schemas.OpenAI, 5, 1000)
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
		{ID: "key-a", Name: "Key A", Value: *schemas.NewSecretVar("sk-a"), Models: schemas.WhiteList{"*"}, Weight: 1},
		{ID: "key-b", Name: "Key B", Value: *schemas.NewSecretVar("sk-b"), Models: schemas.WhiteList{"*"}, Weight: 1},
	})

	deterministicSelector := func(ctx *schemas.BifrostContext, keys []schemas.Key, _ schemas.ModelProvider, _ string) (schemas.Key, error) {
		return keys[0], nil // always picks key-a when pool includes it
	}

	ctx := context.Background()
	bifrost, err := Init(ctx, schemas.BifrostConfig{
		Account:     account,
		Logger:      NewDefaultLogger(schemas.LogLevelError),
		KVStore:     kvStore,
		KeySelector: deterministicSelector,
	})
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}

	bfCtx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	bfCtx.SetValue(schemas.BifrostContextKeySessionID, "sess-sticky")
	bfCtx.SetValue(schemas.BifrostContextKeyTracer, &schemas.NoOpTracer{})

	// An earlier request served by key-a bound the session to it.
	bfCtx.SetValue(schemas.BifrostContextKeySelectedKeyID, "key-a")
	route := schemas.Route{Provider: schemas.OpenAI, Model: "gpt-4"}
	bifrost.observeSessionOutcome(bfCtx, route, &route, false, false, nil)

	config := createTestConfig(3, 0, 0)
	logger := NewDefaultLogger(schemas.LogLevelError)

	// Build keyProvider the same way requestWorker does.
	pool, canRotate, poolErr := bifrost.selectKeyFromProviderForModelWithPool(bfCtx, schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4", schemas.OpenAI)
	if poolErr != nil {
		t.Fatalf("pool build failed: %v", poolErr)
	}
	if canRotate {
		t.Fatal("expected canRotate=false for session-sticky request")
	}
	if len(pool) == 0 || pool[0].ID != "key-a" {
		t.Fatalf("expected sticky pool led by key-a, got %v", pool)
	}

	fixedKey := pool[0]
	keyProvider := func(_, _ map[string]bool) (schemas.Key, error) { return fixedKey, nil }

	// Simulate 3 rate-limit failures then success; all attempts must use key-a.
	var usedKeyIDs []string
	callCount := 0
	handler := func(k schemas.Key) (string, *schemas.BifrostError) {
		usedKeyIDs = append(usedKeyIDs, k.ID)
		callCount++
		if callCount <= 3 {
			return "", createBifrostError("rate limit exceeded", Ptr(429), nil, false)
		}
		return "ok", nil
	}

	result, retryErr := executeRequestWithRetries(bfCtx, config, handler, keyProvider,
		schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4", nil, logger)

	if retryErr != nil {
		t.Fatalf("expected success, got error: %v", retryErr)
	}
	if result != "ok" {
		t.Errorf("expected 'ok', got %s", result)
	}
	for i, id := range usedKeyIDs {
		if id != "key-a" {
			t.Errorf("attempt %d: expected sticky key-a, got %s (full sequence: %v)", i, id, usedKeyIDs)
		}
	}
}

func TestSelectKeyFromProviderForModel_BlacklistedModels(t *testing.T) {
	account := NewMockAccount()
	account.AddProvider(schemas.OpenAI, 5, 1000)

	ctx := context.Background()
	bifrost, err := Init(ctx, schemas.BifrostConfig{
		Account: account,
		Logger:  NewDefaultLogger(schemas.LogLevelError),
	})
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	bfCtx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)

	// Each key that blacklists the model allows every model otherwise: a key with no models list
	// allows none, which would exclude it whatever its blacklist said.
	t.Run("all keys blacklist model", func(t *testing.T) {
		account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
			{ID: "k1", Name: "K1", Value: *schemas.NewSecretVar("sk-1"), Weight: 1, Models: []string{"*"}, BlacklistedModels: []string{"gpt-4"}},
		})
		_, _, err := bifrost.selectKeyFromProviderForModelWithPool(bfCtx, schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4", schemas.OpenAI)
		if err == nil {
			t.Fatal("expected error when model is only blacklisted")
		}
		if !strings.Contains(err.Error(), "no keys found that support model") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("blacklist wins over models allow list", func(t *testing.T) {
		account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
			{
				ID: "k1", Name: "K1", Value: *schemas.NewSecretVar("sk-1"), Weight: 1,
				Models:            []string{"gpt-4"},
				BlacklistedModels: []string{"gpt-4"},
			},
		})
		_, _, err := bifrost.selectKeyFromProviderForModelWithPool(bfCtx, schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4", schemas.OpenAI)
		if err == nil {
			t.Fatal("expected error when model is both allowed and blacklisted")
		}
	})

	t.Run("second key used when first blacklists", func(t *testing.T) {
		account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
			{ID: "k1", Name: "K1", Value: *schemas.NewSecretVar("sk-1"), Weight: 1, Models: []string{"*"}, BlacklistedModels: []string{"gpt-4"}},
			{ID: "k2", Name: "K2", Value: *schemas.NewSecretVar("sk-2"), Weight: 1, Models: []string{"*"}},
		})
		pool, canRotate, err := bifrost.selectKeyFromProviderForModelWithPool(bfCtx, schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4", schemas.OpenAI)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		// After filtering, only k2 remains — single key returns canRotate=false.
		if canRotate {
			t.Fatal("expected canRotate=false for single-key pool after filtering")
		}
		if len(pool) != 1 || pool[0].ID != "k2" {
			t.Fatalf("expected pool=[k2], got %v", pool)
		}
	})
}

func TestSelectKeyFromProviderForModel_VLLMAliasResolution(t *testing.T) {
	account := NewMockAccount()
	bifrost := &Bifrost{account: account, logger: NewDefaultLogger(schemas.LogLevelError)}
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)

	newVLLMKey := func(id, modelName string, models schemas.WhiteList, aliases schemas.KeyAliases) schemas.Key {
		return schemas.Key{
			ID:      id,
			Name:    id,
			Value:   *schemas.NewSecretVar("test-key"),
			Models:  models,
			Aliases: aliases,
			Weight:  1,
			VLLMKeyConfig: &schemas.VLLMKeyConfig{
				URL:       *schemas.NewSecretVar("http://localhost:8000"),
				ModelName: modelName,
			},
		}
	}

	t.Run("resolves alias independently for each key", func(t *testing.T) {
		account.SetKeysForProvider(schemas.VLLM, []schemas.Key{
			newVLLMKey("vllm-a", "served-model-a", schemas.WhiteList{"chat-model"}, schemas.KeyAliases{
				"chat-model": {ModelID: "served-model-a"},
			}),
			newVLLMKey("vllm-b", "served-model-b", schemas.WhiteList{"chat-model"}, schemas.KeyAliases{
				"chat-model": {ModelID: "served-model-b"},
			}),
		})

		keys, canRotate, err := bifrost.selectKeyFromProviderForModelWithPool(ctx, schemas.ChatCompletionRequest, schemas.VLLM, "chat-model", schemas.VLLM)
		if err != nil {
			t.Fatalf("selectKeyFromProviderForModelWithPool: %v", err)
		}
		if !canRotate {
			t.Fatal("canRotate = false, want true for two matching keys")
		}
		if len(keys) != 2 || keys[0].ID != "vllm-a" || keys[1].ID != "vllm-b" {
			t.Fatalf("got keys %v, want [vllm-a vllm-b]", keys)
		}
	})

	t.Run("keeps allowlist checks on requested alias", func(t *testing.T) {
		account.SetKeysForProvider(schemas.VLLM, []schemas.Key{
			newVLLMKey("vllm-a", "served-model-a", schemas.WhiteList{"chat-model"}, schemas.KeyAliases{
				"chat-model": {ModelID: "served-model-a"},
			}),
		})

		_, _, err := bifrost.selectKeyFromProviderForModelWithPool(ctx, schemas.ChatCompletionRequest, schemas.VLLM, "served-model-a", schemas.VLLM)
		if err == nil {
			t.Fatal("expected direct model request to be rejected when only the alias is allowlisted")
		}
	})

	t.Run("still supports direct model names", func(t *testing.T) {
		account.SetKeysForProvider(schemas.VLLM, []schemas.Key{
			newVLLMKey("vllm-a", "served-model-a", schemas.WhiteList{"served-model-a"}, nil),
		})

		keys, canRotate, err := bifrost.selectKeyFromProviderForModelWithPool(ctx, schemas.ChatCompletionRequest, schemas.VLLM, "served-model-a", schemas.VLLM)
		if err != nil {
			t.Fatalf("selectKeyFromProviderForModelWithPool: %v", err)
		}
		if canRotate {
			t.Fatal("canRotate = true, want false for one matching key")
		}
		if len(keys) != 1 || keys[0].ID != "vllm-a" {
			t.Fatalf("got keys %v, want [vllm-a]", keys)
		}
	})
}

// affinityPrefers is a session policy that keeps a session on one key whenever that key is offered.
type affinityPrefers struct{ id string }

func (affinityPrefers) ResolveRoute(_ *schemas.BifrostContext, _ schemas.Route, chain []schemas.Route) []schemas.Route {
	return chain
}

func (a affinityPrefers) ResolveKey(_ *schemas.BifrostContext, _ schemas.ModelProvider, _ string, eligible []schemas.Key) (schemas.Key, bool) {
	for _, key := range eligible {
		if key.ID == a.id {
			return key, true
		}
	}
	return schemas.Key{}, false
}

func (affinityPrefers) Observe(*schemas.BifrostContext, schemas.Route, schemas.RouteOutcome) {}

func TestSelectKeyForProviderRequestType_AdditionalModels(t *testing.T) {
	account := NewMockAccount()
	bifrost := &Bifrost{account: account, logger: NewDefaultLogger(schemas.LogLevelError), keySelector: keyselectors.WeightedRandom}
	newKey := func(id string, models schemas.WhiteList, blacklisted schemas.BlackList) schemas.Key {
		return schemas.Key{ID: id, Name: id, Value: *schemas.NewSecretVar("sk-" + id), Weight: 1, Models: models, BlacklistedModels: blacklisted}
	}
	voiceOnly := newKey("voice-only", schemas.WhiteList{"gpt-live-1"}, nil)
	both := newKey("both", schemas.WhiteList{"gpt-live-1", "gpt-5.6-luna"}, nil)
	backendOnly := newKey("backend-only", schemas.WhiteList{"gpt-5.6-luna"}, nil)
	wildcardBlocked := newKey("wildcard-blocked", schemas.WhiteList{"*"}, schemas.BlackList{"gpt-5.6-luna"})

	t.Run("selects only keys that serve every model", func(t *testing.T) {
		account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{voiceOnly, both, backendOnly, wildcardBlocked})
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		for range 20 {
			key, err := bifrost.SelectKeyForProviderRequestType(ctx, schemas.LiveRequest, schemas.OpenAI, "gpt-live-1", "gpt-5.6-luna")
			if err != nil {
				t.Fatalf("SelectKeyForProviderRequestType: %v", err)
			}
			if key.ID != "both" {
				t.Fatalf("selected %q, want both", key.ID)
			}
		}
	})

	t.Run("errors when no key serves every model", func(t *testing.T) {
		account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{voiceOnly, backendOnly, wildcardBlocked})
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		_, err := bifrost.SelectKeyForProviderRequestType(ctx, schemas.LiveRequest, schemas.OpenAI, "gpt-live-1", "gpt-5.6-luna")
		if err == nil || !strings.Contains(err.Error(), "gpt-live-1") || !strings.Contains(err.Error(), "gpt-5.6-luna") {
			t.Fatalf("err = %v, want an error naming both models", err)
		}
	})

	t.Run("pinned key must serve every model", func(t *testing.T) {
		account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{voiceOnly, both})
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		ctx.SetValue(schemas.BifrostContextKeyAPIKeyName, "both")
		if key, err := bifrost.SelectKeyForProviderRequestType(ctx, schemas.LiveRequest, schemas.OpenAI, "gpt-live-1", "gpt-5.6-luna"); err != nil || key.ID != "both" {
			t.Fatalf("pinned both: key=%q err=%v", key.ID, err)
		}
		ctx.SetValue(schemas.BifrostContextKeyAPIKeyName, "voice-only")
		if key, err := bifrost.SelectKeyForProviderRequestType(ctx, schemas.LiveRequest, schemas.OpenAI, "gpt-live-1", "gpt-5.6-luna"); err == nil {
			t.Fatalf("pinned voice-only: selected %q, want error", key.ID)
		}
	})

	t.Run("session affinity picks among keys that serve every model", func(t *testing.T) {
		// The session's last key serves only the voice model; another key serves both. Affinity
		// must choose from the pool narrowed by every model, not rebind to the voice-only key.
		account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{voiceOnly, both})
		sticky := &Bifrost{account: account, logger: NewDefaultLogger(schemas.LogLevelError), keySelector: keyselectors.WeightedRandom, sessionAffinity: affinityPrefers{id: "voice-only"}}
		key, err := sticky.SelectKeyForProviderRequestType(sessionCtx("live-1"), schemas.LiveRequest, schemas.OpenAI, "gpt-live-1", "gpt-5.6-luna")
		if err != nil || key.ID != "both" {
			t.Fatalf("key=%q err=%v, want both", key.ID, err)
		}
	})

	t.Run("empty additional model and no additional models keep single-model selection", func(t *testing.T) {
		account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{voiceOnly})
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		for _, extra := range [][]string{nil, {""}} {
			key, err := bifrost.SelectKeyForProviderRequestType(ctx, schemas.LiveRequest, schemas.OpenAI, "gpt-live-1", extra...)
			if err != nil || key.ID != "voice-only" {
				t.Fatalf("additional=%v: key=%q err=%v", extra, key.ID, err)
			}
		}
	})

	t.Run("KeySupportsModel applies the same rules to a pinned session key", func(t *testing.T) {
		if !bifrost.KeySupportsModel(schemas.OpenAI, both, "gpt-5.6-luna") {
			t.Fatal("key listing the model should support it")
		}
		if bifrost.KeySupportsModel(schemas.OpenAI, voiceOnly, "gpt-5.6-luna") {
			t.Fatal("key not listing the model should not support it")
		}
		if bifrost.KeySupportsModel(schemas.OpenAI, wildcardBlocked, "gpt-5.6-luna") {
			t.Fatal("deny list must win over a wildcard allow list")
		}
	})

	t.Run("direct key bypasses model lists", func(t *testing.T) {
		account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{voiceOnly})
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		ctx.SetValue(schemas.BifrostContextKeyDirectKey, schemas.Key{ID: "direct", Value: *schemas.NewSecretVar("sk-direct")})
		key, err := bifrost.SelectKeyForProviderRequestType(ctx, schemas.LiveRequest, schemas.OpenAI, "gpt-live-1", "gpt-5.6-luna")
		if err != nil || key.ID != "direct" {
			t.Fatalf("key=%q err=%v, want direct", key.ID, err)
		}
	})
}

// Test key rotation in executeRequestWithRetries on rate-limit errors
func TestExecuteRequestWithRetries_KeyRotation(t *testing.T) {
	config := createTestConfig(3, 0, 0)
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	ctx.SetValue(schemas.BifrostContextKeyTracer, &schemas.NoOpTracer{})
	logger := NewDefaultLogger(schemas.LogLevelError)

	keys := []schemas.Key{
		{ID: "k1", Name: "K1"},
		{ID: "k2", Name: "K2"},
		{ID: "k3", Name: "K3"},
	}

	t.Run("RotatesKeyOnRateLimitRetry", func(t *testing.T) {
		var selectedKeyIDs []string
		keyProvider := func(usedKeyIDs, _ map[string]bool) (schemas.Key, error) {
			for _, k := range keys {
				if !usedKeyIDs[k.ID] {
					return k, nil
				}
			}
			// Fresh round
			for id := range usedKeyIDs {
				delete(usedKeyIDs, id)
			}
			return keys[0], nil
		}

		handler := func(k schemas.Key) (string, *schemas.BifrostError) {
			selectedKeyIDs = append(selectedKeyIDs, k.ID)
			// First two calls rate-limit, third succeeds
			if len(selectedKeyIDs) <= 2 {
				return "", createBifrostError("rate limit exceeded", Ptr(429), nil, false)
			}
			return "success", nil
		}

		result, err := executeRequestWithRetries(ctx, config, handler, keyProvider,
			schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4", nil, logger)

		if err != nil {
			t.Fatalf("expected success, got error: %v", err)
		}
		if result != "success" {
			t.Errorf("expected 'success', got %s", result)
		}
		if len(selectedKeyIDs) != 3 {
			t.Fatalf("expected 3 attempts, got %d", len(selectedKeyIDs))
		}
		// Each attempt should use a different key
		seen := map[string]struct{}{}
		for _, id := range selectedKeyIDs {
			seen[id] = struct{}{}
		}
		if len(seen) != len(selectedKeyIDs) {
			t.Errorf("expected distinct keys per rate-limit retry, got %v", selectedKeyIDs)
		}
	})

	t.Run("SameKeyOnNetworkError", func(t *testing.T) {
		var selectedKeyIDs []string
		keyProviderCalls := 0
		keyProvider := func(usedKeyIDs, _ map[string]bool) (schemas.Key, error) {
			keyProviderCalls++
			for _, k := range keys {
				if !usedKeyIDs[k.ID] {
					return k, nil
				}
			}
			for id := range usedKeyIDs {
				delete(usedKeyIDs, id)
			}
			return keys[0], nil
		}

		callCount := 0
		handler := func(k schemas.Key) (string, *schemas.BifrostError) {
			selectedKeyIDs = append(selectedKeyIDs, k.ID)
			callCount++
			if callCount <= 2 {
				return "", createBifrostError(schemas.ErrProviderDoRequest, nil, nil, false)
			}
			return "success", nil
		}

		result, err := executeRequestWithRetries(ctx, config, handler, keyProvider,
			schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4", nil, logger)

		if err != nil {
			t.Fatalf("expected success, got error: %v", err)
		}
		if result != "success" {
			t.Errorf("expected 'success', got %s", result)
		}
		if len(selectedKeyIDs) != 3 {
			t.Fatalf("expected 3 attempts, got %d", len(selectedKeyIDs))
		}
		if keyProviderCalls != 1 {
			t.Fatalf("expected keyProvider to be called once for network retries, got %d", keyProviderCalls)
		}
		// All attempts should use the same key (network error = same key)
		for i := 1; i < len(selectedKeyIDs); i++ {
			if selectedKeyIDs[i] != selectedKeyIDs[0] {
				t.Errorf("expected same key for all network-error retries, got %v", selectedKeyIDs)
			}
		}
	})

	t.Run("CyclesFreshRoundWhenPoolExhausted", func(t *testing.T) {
		var selectedKeyIDs []string
		// 3 keys, 6 retries — should cycle through all 3 keys twice
		config6 := createTestConfig(5, 0, 0) // 5 retries = 6 total attempts
		keyProvider := func(usedKeyIDs, _ map[string]bool) (schemas.Key, error) {
			available := make([]schemas.Key, 0)
			for _, k := range keys {
				if !usedKeyIDs[k.ID] {
					available = append(available, k)
				}
			}
			if len(available) == 0 {
				for id := range usedKeyIDs {
					delete(usedKeyIDs, id)
				}
				available = keys
			}
			return available[0], nil
		}

		handler := func(k schemas.Key) (string, *schemas.BifrostError) {
			selectedKeyIDs = append(selectedKeyIDs, k.ID)
			return "", createBifrostError("rate limit exceeded", Ptr(429), nil, false)
		}

		executeRequestWithRetries(ctx, config6, handler, keyProvider,
			schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4", nil, logger)

		if len(selectedKeyIDs) != 6 {
			t.Fatalf("expected 6 attempts (1 initial + 5 retries), got %d", len(selectedKeyIDs))
		}
		// First cycle: k1, k2, k3; second cycle: k1, k2, k3
		expected := []string{"k1", "k2", "k3", "k1", "k2", "k3"}
		for i, id := range selectedKeyIDs {
			if id != expected[i] {
				t.Errorf("attempt %d: expected key %s, got %s (full sequence: %v)", i, expected[i], id, selectedKeyIDs)
			}
		}
	})

	t.Run("NilKeyProviderUsesZeroKey", func(t *testing.T) {
		cleanCtx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		cleanCtx.SetValue(schemas.BifrostContextKeyTracer, &schemas.NoOpTracer{})

		var receivedKey schemas.Key
		handler := func(k schemas.Key) (string, *schemas.BifrostError) {
			receivedKey = k
			return "ok", nil
		}

		result, err := executeRequestWithRetries(cleanCtx, config, handler, nil,
			schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4", nil, logger)

		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if result != "ok" {
			t.Errorf("expected 'ok', got %s", result)
		}
		if receivedKey.ID != "" {
			t.Errorf("expected zero Key when keyProvider is nil, got ID=%s", receivedKey.ID)
		}
		if trail, ok := cleanCtx.Value(schemas.BifrostContextKeyAttemptTrail).([]schemas.KeyAttemptRecord); ok && len(trail) > 0 {
			t.Fatalf("expected no attempt trail for nil keyProvider, got %v", trail)
		}
		if selectedID, _ := cleanCtx.Value(schemas.BifrostContextKeySelectedKeyID).(string); selectedID != "" {
			t.Fatalf("expected empty selected key id, got %q", selectedID)
		}
		if selectedName, _ := cleanCtx.Value(schemas.BifrostContextKeySelectedKeyName).(string); selectedName != "" {
			t.Fatalf("expected empty selected key name, got %q", selectedName)
		}
	})
}

// Test UpdateProvider functionality
func TestUpdateProvider(t *testing.T) {
	t.Run("SuccessfulUpdate", func(t *testing.T) {
		// Setup mock account with initial configuration
		account := NewMockAccount()
		account.AddProvider(schemas.OpenAI, 5, 1000)

		// Initialize Bifrost
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		bifrost, err := Init(ctx, schemas.BifrostConfig{
			Account: account,
			Logger:  NewDefaultLogger(schemas.LogLevelError), // Keep tests quiet
		})
		if err != nil {
			t.Fatalf("Failed to initialize Bifrost: %v", err)
		}

		// Verify initial provider exists
		initialProvider := bifrost.getProviderByKey(schemas.OpenAI)
		if initialProvider == nil {
			t.Fatalf("Initial provider not found")
		}

		// Update configuration
		account.UpdateProviderConfig(schemas.OpenAI, 10, 2000)

		// Perform update
		err = bifrost.UpdateProvider(schemas.OpenAI)
		if err != nil {
			t.Fatalf("UpdateProvider failed: %v", err)
		}

		// Verify provider was replaced
		updatedProvider := bifrost.getProviderByKey(schemas.OpenAI)
		if updatedProvider == nil {
			t.Fatalf("Updated provider not found")
		}

		// Verify it's a different instance (provider should have been recreated)
		if initialProvider == updatedProvider {
			t.Errorf("Provider instance was not replaced - same memory address")
		}

		// Verify provider key is still correct
		if updatedProvider.GetProviderKey() != schemas.OpenAI {
			t.Errorf("Updated provider has wrong key: got %s, want %s",
				updatedProvider.GetProviderKey(), schemas.OpenAI)
		}
	})

	t.Run("UpdateNonExistentProvider", func(t *testing.T) {
		// Setup account without the provider we'll try to update
		account := NewMockAccount()
		account.AddProvider(schemas.OpenAI, 5, 1000)

		ctx := context.Background()
		bifrost, err := Init(ctx, schemas.BifrostConfig{
			Account: account,
			Logger:  NewDefaultLogger(schemas.LogLevelError),
		})
		if err != nil {
			t.Fatalf("Failed to initialize Bifrost: %v", err)
		}

		// Try to update a provider not in the account
		err = bifrost.UpdateProvider(schemas.Anthropic)
		if err == nil {
			t.Errorf("Expected error when updating non-existent provider, got nil")
		}

		// Verify error message
		expectedErrMsg := "failed to get updated config for provider anthropic"
		if err != nil && !strings.Contains(err.Error(), expectedErrMsg) {
			t.Errorf("Expected error containing '%s', got: %v", expectedErrMsg, err)
		}
	})

	t.Run("UpdateInactiveProvider", func(t *testing.T) {
		// Setup account with provider but don't initialize it in Bifrost
		account := NewMockAccount()

		ctx := context.Background()
		bifrost, err := Init(ctx, schemas.BifrostConfig{
			Account: account,
			Logger:  NewDefaultLogger(schemas.LogLevelError),
		})
		if err != nil {
			t.Fatalf("Failed to initialize Bifrost: %v", err)
		}

		// Verify provider doesn't exist initially
		// Note: Use Ollama (not in dynamicallyConfigurableProviders) to test truly inactive provider
		if bifrost.getProviderByKey(schemas.Ollama) != nil {
			t.Fatal("Provider should not exist initially")
		}

		// Add provider to account after bifrost initialization
		// Note: Ollama requires a BaseURL
		account.AddProviderWithBaseURL(schemas.Ollama, 3, 500, "http://localhost:11434")

		// Update should succeed and initialize the provider
		err = bifrost.UpdateProvider(schemas.Ollama)
		if err != nil {
			t.Fatalf("UpdateProvider should succeed for inactive provider: %v", err)
		}

		// Verify provider now exists
		provider := bifrost.getProviderByKey(schemas.Ollama)
		if provider == nil {
			t.Fatal("Provider should exist after update")
		}

		if provider.GetProviderKey() != schemas.Ollama {
			t.Errorf("Provider has wrong key: got %s, want %s",
				provider.GetProviderKey(), schemas.Ollama)
		}
	})

	t.Run("MultipleProviderUpdates", func(t *testing.T) {
		// Test updating multiple different providers
		account := NewMockAccount()
		account.AddProvider(schemas.OpenAI, 5, 1000)
		account.AddProvider(schemas.Anthropic, 3, 500)
		account.AddProvider(schemas.Cohere, 2, 200)

		ctx := context.Background()
		bifrost, err := Init(ctx, schemas.BifrostConfig{
			Account: account,
			Logger:  NewDefaultLogger(schemas.LogLevelError),
		})
		if err != nil {
			t.Fatalf("Failed to initialize Bifrost: %v", err)
		}

		// Get initial provider references
		initialOpenAI := bifrost.getProviderByKey(schemas.OpenAI)
		initialAnthropic := bifrost.getProviderByKey(schemas.Anthropic)
		initialCohere := bifrost.getProviderByKey(schemas.Cohere)

		// Update configurations
		account.UpdateProviderConfig(schemas.OpenAI, 10, 2000)
		account.UpdateProviderConfig(schemas.Anthropic, 6, 1000)
		account.UpdateProviderConfig(schemas.Cohere, 4, 400)

		// Update all providers
		providers := []schemas.ModelProvider{schemas.OpenAI, schemas.Anthropic, schemas.Cohere}
		for _, provider := range providers {
			err = bifrost.UpdateProvider(provider)
			if err != nil {
				t.Fatalf("Failed to update provider %s: %v", provider, err)
			}
		}

		// Verify all providers were replaced
		newOpenAI := bifrost.getProviderByKey(schemas.OpenAI)
		newAnthropic := bifrost.getProviderByKey(schemas.Anthropic)
		newCohere := bifrost.getProviderByKey(schemas.Cohere)

		if initialOpenAI == newOpenAI {
			t.Error("OpenAI provider was not replaced")
		}
		if initialAnthropic == newAnthropic {
			t.Error("Anthropic provider was not replaced")
		}
		if initialCohere == newCohere {
			t.Error("Cohere provider was not replaced")
		}

		// Verify all providers still have correct keys
		if newOpenAI.GetProviderKey() != schemas.OpenAI {
			t.Error("OpenAI provider has wrong key after update")
		}
		if newAnthropic.GetProviderKey() != schemas.Anthropic {
			t.Error("Anthropic provider has wrong key after update")
		}
		if newCohere.GetProviderKey() != schemas.Cohere {
			t.Error("Cohere provider has wrong key after update")
		}
	})

	t.Run("ConcurrentProviderUpdates", func(t *testing.T) {
		// Test updating the same provider concurrently (should be serialized by mutex)
		account := NewMockAccount()
		account.AddProvider(schemas.OpenAI, 5, 1000)

		ctx := context.Background()
		bifrost, err := Init(ctx, schemas.BifrostConfig{
			Account: account,
			Logger:  NewDefaultLogger(schemas.LogLevelError),
		})
		if err != nil {
			t.Fatalf("Failed to initialize Bifrost: %v", err)
		}

		// Launch concurrent updates
		const numConcurrentUpdates = 5
		errChan := make(chan error, numConcurrentUpdates)

		for i := 0; i < numConcurrentUpdates; i++ {
			go func(updateNum int) {
				// Update with slightly different config each time
				account.UpdateProviderConfig(schemas.OpenAI, 5+updateNum, 1000+updateNum*100)
				err := bifrost.UpdateProvider(schemas.OpenAI)
				errChan <- err
			}(i)
		}

		// Collect results
		var errors []error
		for i := 0; i < numConcurrentUpdates; i++ {
			if err := <-errChan; err != nil {
				errors = append(errors, err)
			}
		}

		// All updates should succeed (mutex should serialize them)
		if len(errors) > 0 {
			t.Fatalf("Expected no errors from concurrent updates, got: %v", errors)
		}

		// Verify provider still exists and has correct key
		provider := bifrost.getProviderByKey(schemas.OpenAI)
		if provider == nil {
			t.Fatal("Provider should exist after concurrent updates")
		}
		if provider.GetProviderKey() != schemas.OpenAI {
			t.Error("Provider has wrong key after concurrent updates")
		}
	})
}

// Test provider slice management during updates
func TestUpdateProvider_ProviderSliceIntegrity(t *testing.T) {
	t.Run("ProviderSliceConsistency", func(t *testing.T) {
		account := NewMockAccount()
		account.AddProvider(schemas.OpenAI, 5, 1000)
		account.AddProvider(schemas.Anthropic, 3, 500)

		ctx := context.Background()
		bifrost, err := Init(ctx, schemas.BifrostConfig{
			Account: account,
			Logger:  NewDefaultLogger(schemas.LogLevelError),
		})
		if err != nil {
			t.Fatalf("Failed to initialize Bifrost: %v", err)
		}

		// Get initial provider count
		initialProviders := bifrost.providers.Load()
		initialCount := len(*initialProviders)

		// Update one provider
		account.UpdateProviderConfig(schemas.OpenAI, 10, 2000)
		err = bifrost.UpdateProvider(schemas.OpenAI)
		if err != nil {
			t.Fatalf("UpdateProvider failed: %v", err)
		}

		// Verify provider count is the same (replacement, not addition)
		updatedProviders := bifrost.providers.Load()
		updatedCount := len(*updatedProviders)

		if initialCount != updatedCount {
			t.Errorf("Provider count changed: initial=%d, updated=%d", initialCount, updatedCount)
		}

		// Verify both providers still exist with correct keys
		foundOpenAI := false
		foundAnthropic := false

		for _, provider := range *updatedProviders {
			switch provider.GetProviderKey() {
			case schemas.OpenAI:
				foundOpenAI = true
			case schemas.Anthropic:
				foundAnthropic = true
			}
		}

		if !foundOpenAI {
			t.Error("OpenAI provider not found in providers slice after update")
		}
		if !foundAnthropic {
			t.Error("Anthropic provider not found in providers slice after update")
		}
	})

	t.Run("ProviderSliceNoMemoryLeaks", func(t *testing.T) {
		account := NewMockAccount()
		account.AddProvider(schemas.OpenAI, 5, 1000)

		ctx := context.Background()
		bifrost, err := Init(ctx, schemas.BifrostConfig{
			Account: account,
			Logger:  NewDefaultLogger(schemas.LogLevelError),
		})
		if err != nil {
			t.Fatalf("Failed to initialize Bifrost: %v", err)
		}

		// Perform multiple updates to ensure no memory leaks in provider slice
		for i := 0; i < 10; i++ {
			account.UpdateProviderConfig(schemas.OpenAI, 5+i, 1000+i*100)
			err = bifrost.UpdateProvider(schemas.OpenAI)
			if err != nil {
				t.Fatalf("UpdateProvider failed on iteration %d: %v", i, err)
			}

			// Verify only one OpenAI provider exists
			providers := bifrost.providers.Load()
			openAICount := 0
			for _, provider := range *providers {
				if provider.GetProviderKey() == schemas.OpenAI {
					openAICount++
				}
			}

			if openAICount != 1 {
				t.Fatalf("Expected exactly 1 OpenAI provider, found %d on iteration %d", openAICount, i)
			}
		}
	})
}

// TestProviderQueue_SendOnClosedChannel_Race demonstrates the TOCTOU race that
// caused the "send on closed channel" production panic in the OLD code.
//
// The old code called close(pq.queue) during provider shutdown. The sequence:
//  1. Producer calls isClosing() → false  (queue is still open)
//  2. Concurrently: shutdown calls signalClosing() then close(pq.queue)
//  3. Producer enters select { case pq.queue <- msg: ... case <-pq.done: ... }
//     → PANIC: Go's selectgo iterates cases in a randomised pollorder. When the
//     closed-channel send case is checked first, it immediately panics via
//     goto sclose — before it can reach the done case.
//     The case <-pq.done: guard only saves you when done happens to be checked
//     first in that random ordering (≈50 % of the time with two cases).
//
// THE FIX: pq.queue is never closed. See the ProviderQueue struct comment for
// the full explanation. This test is kept as a proof-of-concept showing why
// closing pq.queue is unsafe; the fix is validated by TestProviderQueue_NoPanicWithoutCloseQueue.
//
// We run many iterations so that the panic is statistically certain to surface
// at least once, confirming the hypothesis.
func TestProviderQueue_SendOnClosedChannel_Race(t *testing.T) {
	// With two select cases each iteration has a ~50 % chance of panicking.
	// The probability of never panicking in 200 iterations is (0.5)^200 ≈ 0.
	const iterations = 200
	panicCount := 0

	for i := 0; i < iterations; i++ {
		func() {
			pq := &ProviderQueue{
				queue:      make(chan *ChannelMessage, 10),
				done:       make(chan struct{}),
				signalOnce: sync.Once{},
			}

			// Synchronization barriers to force the exact race interleaving.
			passedIsClosingCheck := make(chan struct{})
			queueClosed := make(chan struct{})

			var panicked bool
			var wg sync.WaitGroup
			wg.Add(1)

			// Producer — mirrors the hot path in tryRequest.
			go func() {
				defer wg.Done()
				defer func() {
					if r := recover(); r != nil && fmt.Sprint(r) == "send on closed channel" {
						panicked = true
					}
				}()

				// Step 1: isClosing() passes — queue is open.
				if pq.isClosing() {
					return
				}

				// Signal: past the isClosing() gate.
				close(passedIsClosingCheck)

				// Wait for the queue to be closed. This represents the real work
				// tryRequest does between the isClosing() check and the select
				// (MCP setup, tracer lookup, plugin pipeline acquisition).
				<-queueClosed

				// Step 2: enter the exact select guard used in production.
				// pq.queue is closed AND pq.done is closed.
				// When selectgo picks the send case first in its random pollorder
				// it hits goto sclose and panics — the done case cannot save it.
				msg := &ChannelMessage{}
				select {
				case pq.queue <- msg: // panics ~50 % of iterations
				case <-pq.done: // selected the other ~50 %
				}
			}()

			// Closer — mirrors UpdateProvider / RemoveProvider.
			go func() {
				<-passedIsClosingCheck
				pq.signalClosing() // closes done, sets closing = 1
				close(pq.queue)
				close(queueClosed) // release the producer into the select
			}()

			wg.Wait()
			if panicked {
				panicCount++
			}
		}()
	}

	if panicCount == 0 {
		t.Fatalf("expected at least one 'send on closed channel' panic across %d iterations, got none", iterations)
	}
	t.Logf("confirmed: panic triggered in %d / %d iterations — hypothesis is correct", panicCount, iterations)
}

// =============================================================================
// ProviderQueue Unit Tests
//
// These tests exercise the ProviderQueue lifecycle in isolation — no full
// Bifrost instance required. They validate the core safety invariants that
// prevent the "send on closed channel" panic.
// =============================================================================

// newTestChannelMessage creates a minimal ChannelMessage suitable for drain tests.
// The Err channel is buffered (size 1) so the worker can send without blocking.
func newTestChannelMessage(ctx *schemas.BifrostContext) *ChannelMessage {
	return &ChannelMessage{
		BifrostRequest: schemas.BifrostRequest{
			RequestType: schemas.ChatCompletionRequest,
			ChatRequest: &schemas.BifrostChatRequest{
				Provider: schemas.OpenAI,
				Model:    "gpt-4",
			},
		},
		Context:  ctx,
		Response: make(chan *schemas.BifrostResponse, 1),
		Err:      make(chan schemas.BifrostError, 1),
	}
}

// TestProviderQueue_IsClosingStateTransition verifies the atomic state flag:
// isClosing() must return false before signalClosing() and true after.
func TestProviderQueue_IsClosingStateTransition(t *testing.T) {
	pq := &ProviderQueue{
		queue:      make(chan *ChannelMessage, 10),
		done:       make(chan struct{}),
		signalOnce: sync.Once{},
	}

	if pq.isClosing() {
		t.Fatal("isClosing() must be false before signalClosing() is called")
	}

	pq.signalClosing()

	if !pq.isClosing() {
		t.Fatal("isClosing() must be true after signalClosing() is called")
	}

	// done channel must also be closed
	select {
	case <-pq.done:
		// correct: done is closed
	default:
		t.Fatal("pq.done must be closed after signalClosing()")
	}

	// queue channel must remain OPEN — this is the core of the fix
	// (sending should not panic even though done is closed)
	panicked := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				panicked = true
			}
		}()
		select {
		case pq.queue <- &ChannelMessage{}:
		case <-pq.done: // done is closed so this is always ready — no panic
		}
	}()
	if panicked {
		t.Fatal("queue channel must stay open after signalClosing() — sending to it must not panic")
	}
}

// TestProviderQueue_SignalOnceIdempotent verifies that calling signalClosing()
// multiple times is safe. sync.Once ensures done is only closed once and the
// atomic store only happens once — no "close of closed channel" panic.
func TestProviderQueue_SignalOnceIdempotent(t *testing.T) {
	pq := &ProviderQueue{
		queue:      make(chan *ChannelMessage, 10),
		done:       make(chan struct{}),
		signalOnce: sync.Once{},
	}

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("unexpected panic from multiple signalClosing() calls: %v", r)
		}
	}()

	pq.signalClosing()
	pq.signalClosing()
	pq.signalClosing()

	if !pq.isClosing() {
		t.Fatal("isClosing() must be true after multiple signalClosing() calls")
	}
}

// TestProviderQueue_WorkerExitsViaDone verifies that a worker running the
// fixed select loop exits cleanly after signalClosing() without closeQueue().
// Before the fix, workers used `for req := range pq.queue` which required
// the channel to be closed. After the fix, done is the exit signal.
func TestProviderQueue_WorkerExitsViaDone(t *testing.T) {
	pq := &ProviderQueue{
		queue:      make(chan *ChannelMessage, 10),
		done:       make(chan struct{}),
		signalOnce: sync.Once{},
	}

	workerExited := make(chan struct{})

	// Minimal worker loop — mirrors the exact select pattern in requestWorker
	go func() {
		defer close(workerExited)
		for {
			select {
			case r, ok := <-pq.queue:
				if !ok {
					return
				}
				_ = r // process (no-op in this test)
			case <-pq.done:
				// Drain remaining buffered items (queue is empty here)
				for {
					select {
					case <-pq.queue:
					default:
						return
					}
				}
			}
		}
	}()

	// Worker is now blocked on the select. Signal shutdown WITHOUT closing queue.
	pq.signalClosing()

	select {
	case <-workerExited:
		// correct: worker exited via done
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not exit after signalClosing() — it may be stuck on range over unclosed channel")
	}
}

// TestProviderQueue_WorkerDrainSendsErrors verifies the drain behaviour when
// done fires while items are still buffered: every buffered ChannelMessage must
// receive a "provider is shutting down" error on its Err channel. No client
// should be left blocked waiting for a response that will never come.
//
// This test exercises the drain path directly — same code as requestWorker's
// case <-pq.done: branch — to avoid a non-deterministic select race between the
// normal processing path and the done path.
func TestProviderQueue_WorkerDrainSendsErrors(t *testing.T) {
	const numBuffered = 5

	pq := &ProviderQueue{
		queue:      make(chan *ChannelMessage, numBuffered+2),
		done:       make(chan struct{}),
		signalOnce: sync.Once{},
	}

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)

	// Pre-fill queue — simulates requests buffered when done fires
	msgs := make([]*ChannelMessage, numBuffered)
	for i := 0; i < numBuffered; i++ {
		msgs[i] = newTestChannelMessage(ctx)
		pq.queue <- msgs[i]
	}

	// Signal closing: done is now closed
	pq.signalClosing()

	// Execute the drain path synchronously — exactly what requestWorker does in
	// the case <-pq.done: branch. This is deterministic: we know done is closed
	// and the queue has numBuffered items.
	<-pq.done // fires immediately since signalClosing was already called
drainLoop:
	for {
		select {
		case r := <-pq.queue:
			provKey, mod, _ := r.GetRequestFields()
			r.Err <- schemas.BifrostError{
				IsBifrostError: false,
				Error: &schemas.ErrorField{
					Message: "provider is shutting down",
				},
				ExtraFields: schemas.BifrostErrorExtraFields{
					RequestType:            r.RequestType,
					Provider:               provKey,
					OriginalModelRequested: mod,
				},
			}
		default:
			break drainLoop
		}
	}

	// Verify every message received a shutdown error
	for i, msg := range msgs {
		select {
		case bifrostErr := <-msg.Err:
			if bifrostErr.Error == nil {
				t.Errorf("message %d: received nil Error field", i)
				continue
			}
			if bifrostErr.Error.Message != "provider is shutting down" {
				t.Errorf("message %d: expected 'provider is shutting down', got %q",
					i, bifrostErr.Error.Message)
			}
			if bifrostErr.ExtraFields.Provider != schemas.OpenAI {
				t.Errorf("message %d: expected provider %s, got %s",
					i, schemas.OpenAI, bifrostErr.ExtraFields.Provider)
			}
			if bifrostErr.ExtraFields.RequestType != schemas.ChatCompletionRequest {
				t.Errorf("message %d: expected requestType %v, got %v",
					i, schemas.ChatCompletionRequest, bifrostErr.ExtraFields.RequestType)
			}
		default:
			t.Errorf("message %d: no error received — client would be left hanging indefinitely", i)
		}
	}
}

// TestProviderQueue_NoPanicWithoutCloseQueue verifies that the fixed hot path
// — select { case pq.queue <- msg | case <-pq.done } — never panics when
// signalClosing() fires but the queue channel is NOT closed.
//
// This is the direct inverse of TestProviderQueue_SendOnClosedChannel_Race:
// that test proves the old code panics ~50% of the time; this test proves
// the fixed code panics 0% of the time.
func TestProviderQueue_NoPanicWithoutCloseQueue(t *testing.T) {
	const iterations = 500

	for i := 0; i < iterations; i++ {
		func() {
			pq := &ProviderQueue{
				queue:      make(chan *ChannelMessage, 10),
				done:       make(chan struct{}),
				signalOnce: sync.Once{},
			}

			passedIsClosingCheck := make(chan struct{})
			shutdownDone := make(chan struct{})

			var panicked bool
			var wg sync.WaitGroup
			wg.Add(1)

			// Producer: mirrors the tryRequest hot path after the fix.
			// Passes isClosing(), waits for signalClosing, then sends.
			// The queue channel is NEVER closed — only done is closed.
			go func() {
				defer wg.Done()
				defer func() {
					if r := recover(); r != nil {
						panicked = true
					}
				}()

				if pq.isClosing() {
					return
				}
				close(passedIsClosingCheck)
				<-shutdownDone

				msg := &ChannelMessage{}
				select {
				case pq.queue <- msg: // queue is open → safe to send
				case <-pq.done: // done is closed → selected immediately
				}
			}()

			// Closer: signal shutdown but never close the queue channel
			go func() {
				<-passedIsClosingCheck
				pq.signalClosing() // closes done; does NOT close queue
				close(shutdownDone)
			}()

			wg.Wait()

			if panicked {
				t.Errorf("iteration %d: unexpected panic — queue must not be closed in the fixed path", i)
			}
		}()

		if t.Failed() {
			return
		}
	}

	t.Logf("confirmed: zero panics in %d iterations with the fix applied", iterations)
}

// =============================================================================
// UpdateProvider Lifecycle Tests
//
// These tests verify the three key invariants of the UpdateProvider fix:
//   1. New queue is stored BEFORE signalClosing fires (stale producers re-route)
//   2. Transfer happens BEFORE signalClosing (items go to new workers, not errored)
//   3. Concurrent producers + UpdateProvider produce zero panics
// =============================================================================

// TestUpdateProvider_StaleProducerReroutes verifies that a "stale producer" —
// a goroutine that fetched oldPq before UpdateProvider atomically replaced it —
// can transparently re-route to newPq when it later detects isClosing().
//
// The re-routing logic in tryRequest is:
//
//	if pq.isClosing() {
//	    if newPq, err := bifrost.getProviderQueue(provider); err == nil && newPq != pq {
//	        pq = newPq   // transparent re-route
//	    }
//	}
//
// This test exercises that exact sequence without a full Bifrost instance.
func TestUpdateProvider_StaleProducerReroutes(t *testing.T) {
	var requestQueues sync.Map
	provider := schemas.OpenAI

	oldPq := &ProviderQueue{
		queue:      make(chan *ChannelMessage, 10),
		done:       make(chan struct{}),
		signalOnce: sync.Once{},
	}
	newPq := &ProviderQueue{
		queue:      make(chan *ChannelMessage, 10),
		done:       make(chan struct{}),
		signalOnce: sync.Once{},
	}

	// Initial state: requestQueues holds oldPq
	requestQueues.Store(provider, oldPq)

	// Stale producer: fetched its reference before UpdateProvider ran
	stalePq := oldPq

	// Simulate UpdateProvider steps 2 + 4:
	// Step 2: atomically replace — new producers now get newPq
	requestQueues.Store(provider, newPq)
	// Step 4: signal old closing — stale producers will detect this
	oldPq.signalClosing()

	// --- Stale producer detects isClosing and attempts re-route ---
	var reroutedPq *ProviderQueue
	if stalePq.isClosing() {
		if val, ok := requestQueues.Load(provider); ok {
			candidate := val.(*ProviderQueue)
			if candidate != stalePq {
				reroutedPq = candidate
			}
		}
	}

	if reroutedPq == nil {
		t.Fatal("stale producer failed to re-route: re-route returned nil (check step ordering)")
	}
	if reroutedPq != newPq {
		t.Fatal("stale producer re-routed to wrong queue: expected newPq")
	}
	if reroutedPq.isClosing() {
		t.Fatal("re-routed queue is already closing — re-route is useless (newPq must be fresh)")
	}

	// Verify: sending to re-routed queue succeeds without panic
	panicked := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				panicked = true
			}
		}()
		msg := &ChannelMessage{}
		select {
		case reroutedPq.queue <- msg:
		case <-reroutedPq.done:
			t.Error("newPq.done fired — newPq should be open")
		}
	}()
	if panicked {
		t.Fatal("panic while sending to re-routed queue — queue must not be closed")
	}
}

// TestUpdateProvider_TransferOrdering verifies the ordering invariant:
// items are moved from oldPq to newPq BEFORE signalClosing(oldPq) is called.
//
// Observable consequence: during the entire transfer loop, oldPq.isClosing()
// must remain false. Only after transfer completes does signalClosing fire.
func TestUpdateProvider_TransferOrdering(t *testing.T) {
	const numMessages = 8

	oldPq := &ProviderQueue{
		queue:      make(chan *ChannelMessage, numMessages+2),
		done:       make(chan struct{}),
		signalOnce: sync.Once{},
	}
	newPq := &ProviderQueue{
		queue:      make(chan *ChannelMessage, numMessages+2),
		done:       make(chan struct{}),
		signalOnce: sync.Once{},
	}

	// Pre-fill oldPq — simulates buffered requests at the moment UpdateProvider runs
	for i := 0; i < numMessages; i++ {
		oldPq.queue <- &ChannelMessage{}
	}

	// Invariant check before transfer begins
	if oldPq.isClosing() {
		t.Fatal("invariant violated: oldPq already closing before transfer begins")
	}

	// Perform transfer, mirroring UpdateProvider step 3.
	// Record whether isClosing() ever fired during the loop.
	closingDuringTransfer := false
	transferred := 0
	for {
		select {
		case msg := <-oldPq.queue:
			if oldPq.isClosing() {
				closingDuringTransfer = true
			}
			newPq.queue <- msg
			transferred++
		default:
			goto transferComplete
		}
	}
transferComplete:

	if closingDuringTransfer {
		t.Error("invariant violated: oldPq was already closing during transfer — " +
			"signalClosing must fire AFTER the transfer loop completes")
	}

	// NOW signal closing, mirroring UpdateProvider step 4
	oldPq.signalClosing()

	if !oldPq.isClosing() {
		t.Error("expected isClosing() == true after signalClosing()")
	}

	// All messages must have moved to newPq
	if transferred != numMessages {
		t.Errorf("expected %d messages transferred, got %d", numMessages, transferred)
	}
	if len(newPq.queue) != numMessages {
		t.Errorf("expected %d messages in newPq after transfer, got %d", numMessages, len(newPq.queue))
	}
	if len(oldPq.queue) != 0 {
		t.Errorf("expected 0 messages remaining in oldPq after transfer, got %d", len(oldPq.queue))
	}
}

// TestUpdateProvider_NoPanicConcurrentAccess verifies that concurrent producers
// sending to a queue that is being replaced (UpdateProvider-style) never cause
// a "send on closed channel" panic.
//
// This test directly models the production scenario that triggered the bug:
// many goroutines continuously send to a ProviderQueue while UpdateProvider
// atomically swaps the queue and signals the old one closing. With the fix
// (queue channel is never closed), the select in producers is always safe.
func TestUpdateProvider_NoPanicConcurrentAccess(t *testing.T) {
	const (
		numProducers    = 10
		numUpdates      = 30
		producerRunTime = 300 * time.Millisecond
	)

	var requestQueues sync.Map
	provider := schemas.OpenAI

	makePq := func() *ProviderQueue {
		return &ProviderQueue{
			queue:      make(chan *ChannelMessage, 200),
			done:       make(chan struct{}),
			signalOnce: sync.Once{},
		}
	}

	initialPq := makePq()
	requestQueues.Store(provider, initialPq)

	var panicCount int64
	var transferDropCount int64

	stop := make(chan struct{})
	var producerWg sync.WaitGroup

	// Drainer: continuously empties queues so producers never block on a full queue
	drainStop := make(chan struct{})
	go func() {
		for {
			select {
			case <-drainStop:
				return
			default:
				if val, ok := requestQueues.Load(provider); ok {
					pq := val.(*ProviderQueue)
					select {
					case <-pq.queue:
					default:
					}
				}
				runtime.Gosched()
			}
		}
	}()

	// Producers: continuously simulate the tryRequest hot path
	for i := 0; i < numProducers; i++ {
		producerWg.Add(1)
		go func() {
			defer producerWg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}

				val, ok := requestQueues.Load(provider)
				if !ok {
					runtime.Gosched()
					continue
				}
				pq := val.(*ProviderQueue)

				func() {
					defer func() {
						if r := recover(); r != nil {
							atomic.AddInt64(&panicCount, 1)
						}
					}()

					// Re-route check (mirrors tryRequest)
					if pq.isClosing() {
						if newVal, ok2 := requestQueues.Load(provider); ok2 {
							if candidate := newVal.(*ProviderQueue); candidate != pq {
								pq = candidate
							}
						}
						// If still closing (RemoveProvider path), just return
						if pq.isClosing() {
							return
						}
					}

					msg := &ChannelMessage{}
					select {
					case pq.queue <- msg:
					case <-pq.done:
					case <-stop: // unblock immediately when the test signals stop
					}
				}()

				runtime.Gosched()
			}
		}()
	}

	// Updater: repeatedly performs UpdateProvider-style queue replacements
	var updaterWg sync.WaitGroup
	updaterWg.Add(1)
	go func() {
		defer updaterWg.Done()
		for i := 0; i < numUpdates; i++ {
			val, ok := requestQueues.Load(provider)
			if !ok {
				continue
			}
			oldPq := val.(*ProviderQueue)
			newPq := makePq()

			// Mirror production UpdateProvider step order exactly:
			// Step 2: expose newPq first so stale producers can re-route to it
			// once they see oldPq is closing.
			requestQueues.Store(provider, newPq)

			// Step 3: transfer buffered messages oldPq → newPq.
		drain:
			for {
				select {
				case msg := <-oldPq.queue:
					select {
					case newPq.queue <- msg:
					default:
						// newPq full during transfer — mirrors production cancel path.
						atomic.AddInt64(&transferDropCount, 1)
					}
				default:
					break drain
				}
			}

			// Step 4: signal closing — producers holding a stale oldPq ref now
			// re-route to newPq (already in the map from step 2).
			oldPq.signalClosing()

			time.Sleep(5 * time.Millisecond)
		}
	}()

	time.Sleep(producerRunTime)
	close(stop)
	close(drainStop)
	producerWg.Wait()
	updaterWg.Wait()

	if n := atomic.LoadInt64(&panicCount); n > 0 {
		t.Errorf("detected %d panic(s) — fix did not eliminate the concurrent-access race", n)
	} else {
		t.Logf("confirmed: zero panics across %d producers + %d queue replacements over %v",
			numProducers, numUpdates, producerRunTime)
	}
	if drops := atomic.LoadInt64(&transferDropCount); drops > 0 {
		t.Logf("note: %d message(s) dropped during transfer (oldPq had >200 buffered items) — does not affect panic correctness", drops)
	}
}

// =============================================================================
// RemoveProvider Lifecycle Tests
//
// These tests verify the behavioral contract of RemoveProvider:
//   1. signalClosing() blocks new producers (isClosing() → true)
//   2. Buffered items in the queue get "provider is shutting down" errors
//   3. Workers exit cleanly and the WaitGroup reaches zero
// =============================================================================

// TestRemoveProvider_BlocksNewProducers verifies that after signalClosing(),
// isClosing() returns true. Producers check this flag before sending and return
// a "provider is shutting down" error rather than trying to enqueue.
func TestRemoveProvider_BlocksNewProducers(t *testing.T) {
	pq := &ProviderQueue{
		queue:      make(chan *ChannelMessage, 10),
		done:       make(chan struct{}),
		signalOnce: sync.Once{},
	}

	// Sanity: before shutdown, producers can proceed
	if pq.isClosing() {
		t.Fatal("isClosing() must be false before RemoveProvider runs")
	}

	// RemoveProvider step 2: signal closing
	pq.signalClosing()

	// New producers must see isClosing() == true and abort
	if !pq.isClosing() {
		t.Fatal("isClosing() must be true after signalClosing() (RemoveProvider)")
	}

	// done must be closed so any producer blocked in the select unblocks immediately
	select {
	case <-pq.done:
		// correct
	default:
		t.Fatal("pq.done must be closed after signalClosing() so blocking producers unblock")
	}

	// CRITICAL: queue channel must remain OPEN — closing it would cause panics in
	// any producer that entered the select before seeing isClosing().
	// With the fix, we NEVER close the queue channel.
	panicked := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				panicked = true
			}
		}()
		// A select with done closed always takes the done case — safe, no panic
		select {
		case pq.queue <- &ChannelMessage{}:
		case <-pq.done:
		}
	}()
	if panicked {
		t.Fatal("queue channel must stay open after signalClosing() — closing it causes panics")
	}
}

// TestRemoveProvider_BufferedRequestsGetErrors verifies the drain contract:
// items queued BEFORE signalClosing fires must each receive a
// "provider is shutting down" error on their Err channel. No client should be
// left hanging.
//
// This test exercises the drain logic directly — the same code path that
// requestWorker executes in its case <-pq.done: branch — to avoid the
// non-deterministic select race where the normal processing path can pick up
// items before done fires.
func TestRemoveProvider_BufferedRequestsGetErrors(t *testing.T) {
	const numBuffered = 8

	pq := &ProviderQueue{
		queue:      make(chan *ChannelMessage, numBuffered+5),
		done:       make(chan struct{}),
		signalOnce: sync.Once{},
	}

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)

	// Buffer requests — simulates requests already queued when RemoveProvider runs
	msgs := make([]*ChannelMessage, numBuffered)
	for i := 0; i < numBuffered; i++ {
		msgs[i] = newTestChannelMessage(ctx)
		pq.queue <- msgs[i]
	}

	// RemoveProvider step 2: signal closing
	pq.signalClosing()

	// Execute the drain path — exactly what requestWorker does in case <-pq.done:
	<-pq.done // fires immediately since signalClosing was already called
drainLoop:
	for {
		select {
		case r := <-pq.queue:
			provKey, mod, _ := r.GetRequestFields()
			r.Err <- schemas.BifrostError{
				IsBifrostError: false,
				Error: &schemas.ErrorField{
					Message: "provider is shutting down",
				},
				ExtraFields: schemas.BifrostErrorExtraFields{
					RequestType:            r.RequestType,
					Provider:               provKey,
					OriginalModelRequested: mod,
				},
			}
		default:
			break drainLoop
		}
	}

	// Every buffered message must have received a shutdown error
	for i, msg := range msgs {
		select {
		case bifrostErr := <-msg.Err:
			if bifrostErr.Error == nil {
				t.Errorf("message %d: got nil Error field in BifrostError", i)
				continue
			}
			if bifrostErr.Error.Message != "provider is shutting down" {
				t.Errorf("message %d: expected 'provider is shutting down', got %q",
					i, bifrostErr.Error.Message)
			}
			if bifrostErr.ExtraFields.Provider != schemas.OpenAI {
				t.Errorf("message %d: expected provider %s, got %s",
					i, schemas.OpenAI, bifrostErr.ExtraFields.Provider)
			}
			if bifrostErr.ExtraFields.RequestType != schemas.ChatCompletionRequest {
				t.Errorf("message %d: expected requestType %v, got %v",
					i, schemas.ChatCompletionRequest, bifrostErr.ExtraFields.RequestType)
			}
		default:
			t.Errorf("message %d: no error received — client would be left hanging indefinitely", i)
		}
	}
}

// TestRemoveProvider_WorkerWaitGroupCompletes verifies that after signalClosing(),
// the worker goroutine decrements the WaitGroup and wg.Wait() returns promptly.
// This mirrors what RemoveProvider does: signal, then Wait() before cleanup.
func TestRemoveProvider_WorkerWaitGroupCompletes(t *testing.T) {
	pq := &ProviderQueue{
		queue:      make(chan *ChannelMessage, 10),
		done:       make(chan struct{}),
		signalOnce: sync.Once{},
	}

	var wg sync.WaitGroup
	wg.Add(1)

	// Worker goroutine — mirrors requestWorker's WaitGroup contract
	go func() {
		defer wg.Done()
		for {
			select {
			case r, ok := <-pq.queue:
				if !ok {
					return
				}
				_ = r
			case <-pq.done:
				// Drain remaining (empty in this test)
				for {
					select {
					case <-pq.queue:
					default:
						return
					}
				}
			}
		}
	}()

	// Tiny sleep to ensure worker is parked on select before we signal
	time.Sleep(10 * time.Millisecond)

	// RemoveProvider step 2: signal closing
	pq.signalClosing()

	// RemoveProvider step 3: wait for workers — must complete promptly
	waitReturned := make(chan struct{})
	go func() {
		wg.Wait()
		close(waitReturned)
	}()

	select {
	case <-waitReturned:
		// correct: WaitGroup reached zero after signalClosing()
	case <-time.After(2 * time.Second):
		t.Fatal("wg.Wait() did not return after signalClosing() — worker is stuck (would deadlock RemoveProvider)")
	}
}

// TestRemoveProvider_ConcurrentNewProducersDuringShutdown verifies that
// concurrent producers trying to enqueue after RemoveProvider calls
// signalClosing() all get safe "provider is shutting down" errors — none panic.
// This tests the TOCTOU window: producer passes isClosing() check, then done fires.
func TestRemoveProvider_ConcurrentNewProducersDuringShutdown(t *testing.T) {
	const numProducers = 50

	pq := &ProviderQueue{
		queue:      make(chan *ChannelMessage, numProducers+10),
		done:       make(chan struct{}),
		signalOnce: sync.Once{},
	}

	var panicCount int64
	var shutdownErrors int64
	var successfulSends int64

	// Gate: all producers start together after isClosing() passes
	passedGate := make(chan struct{})
	var gateOnce sync.Once
	shutdownFired := make(chan struct{})

	var producerWg sync.WaitGroup

	for i := 0; i < numProducers; i++ {
		producerWg.Add(1)
		go func() {
			defer producerWg.Done()
			defer func() {
				if r := recover(); r != nil {
					atomic.AddInt64(&panicCount, 1)
				}
			}()

			// Each producer checks isClosing() first (mirrors tryRequest)
			if pq.isClosing() {
				atomic.AddInt64(&shutdownErrors, 1)
				return
			}

			// Signal that at least one producer passed the isClosing() check
			gateOnce.Do(func() { close(passedGate) })

			// Wait for shutdown to be signaled (the TOCTOU window)
			<-shutdownFired

			// Producers now enter the select — with the fix, done is closed but
			// queue is NOT closed, so this select is always safe (no panic)
			msg := &ChannelMessage{}
			select {
			case pq.queue <- msg:
				atomic.AddInt64(&successfulSends, 1)
			case <-pq.done:
				atomic.AddInt64(&shutdownErrors, 1)
			}
		}()
	}

	// Wait for at least one producer to pass the isClosing() gate
	select {
	case <-passedGate:
	case <-time.After(2 * time.Second):
		t.Fatal("no producer passed the isClosing() check within timeout")
	}

	// Signal shutdown (RemoveProvider step 2) — this is the TOCTOU race
	pq.signalClosing()
	close(shutdownFired)

	producerWg.Wait()

	if n := atomic.LoadInt64(&panicCount); n > 0 {
		t.Errorf("detected %d panic(s) — queue must not be closed during concurrent shutdown", n)
	}

	t.Logf("result: %d successful sends, %d shutdown errors, %d panics across %d producers",
		atomic.LoadInt64(&successfulSends),
		atomic.LoadInt64(&shutdownErrors),
		atomic.LoadInt64(&panicCount),
		numProducers)
}

// TestPluginPipelineStreamingRace reproduces the production panic:
//
//	fatal error: concurrent map read and map write
//	(*PluginPipeline).FinalizeStreamingPostHookSpans
//
// It hammers accumulatePluginTiming (per-chunk writer) concurrently with
// FinalizeStreamingPostHookSpans (end-of-stream reader) and resetPluginPipeline
// (pool-release writer). Before the streamingMu fix these three paths had no
// synchronisation and the -race detector / runtime map check would trip
// immediately. Run with: go test -race -run PluginPipelineStreamingRace
func TestPluginPipelineStreamingRace(t *testing.T) {
	p := &PluginPipeline{
		logger: NewDefaultLogger(schemas.LogLevelError),
		tracer: &schemas.NoOpTracer{},
	}

	const writers = 8
	const iterations = 2000

	var wg sync.WaitGroup

	// Per-chunk accumulator writers — simulate multiple plugins accumulating
	// timing for every streamed chunk.
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			pluginName := fmt.Sprintf("plugin-%d", id%3) // a few distinct plugin keys
			for i := 0; i < iterations; i++ {
				p.accumulatePluginTiming(pluginName, time.Microsecond, i%17 == 0)
			}
		}(w)
	}

	// End-of-stream finalizer racing with writers.
	wg.Add(1)
	go func() {
		defer wg.Done()
		ctx := context.Background()
		for i := 0; i < iterations/10; i++ {
			p.FinalizeStreamingPostHookSpans(ctx)
		}
	}()

	// resetPluginPipeline racing with writers — simulates the pool returning
	// the pipeline to another request mid-flight.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < iterations/10; i++ {
			p.resetPluginPipeline()
		}
	}()

	// Concurrent GetChunkCount readers.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			_ = p.GetChunkCount()
		}
	}()

	wg.Wait()
}

// TestFilterKeysByID covers the KeyID scoping path for ListModels requests:
// a hit returns the single matching key, a miss returns an empty slice
// (which the caller surfaces as "no key found"), and the input slice must
// not be mutated.
func TestFilterKeysByID(t *testing.T) {
	keys := []schemas.Key{
		{ID: "k1"},
		{ID: "k2"},
		{ID: "k3"},
	}

	t.Run("match returns single key", func(t *testing.T) {
		got := filterKeysByID(keys, "k2")
		if len(got) != 1 || got[0].ID != "k2" {
			t.Fatalf("filterKeysByID(_, k2) = %+v, want one key with ID=k2", got)
		}
	})

	t.Run("no match returns empty slice", func(t *testing.T) {
		got := filterKeysByID(keys, "does-not-exist")
		if len(got) != 0 {
			t.Fatalf("filterKeysByID(_, missing) = %+v, want empty", got)
		}
	})

	t.Run("empty target returns empty slice", func(t *testing.T) {
		got := filterKeysByID(keys, "")
		if len(got) != 0 {
			t.Fatalf("filterKeysByID(_, \"\") = %+v, want empty", got)
		}
	})

	t.Run("input slice is not mutated", func(t *testing.T) {
		before := make([]schemas.Key, len(keys))
		copy(before, keys)
		_ = filterKeysByID(keys, "k1")
		for i := range keys {
			if keys[i].ID != before[i].ID {
				t.Fatalf("input mutated at index %d: got %q, want %q", i, keys[i].ID, before[i].ID)
			}
		}
	})
}

// fakeRoutingPlugin is a minimal LLMPlugin whose PreRequestHook writes a routing key pin to the
// non-reserved BifrostContextKeyRoutingPinnedAPIKeyID, mirroring what the governance routing
// engine does. It exists to exercise the commit step in PluginPipeline.RunPreRequestHooks.
type fakeRoutingPlugin struct {
	name     string
	pinKeyID string // written to BifrostContextKeyRoutingPinnedAPIKeyID when non-empty
}

func (f *fakeRoutingPlugin) GetName() string { return f.name }
func (f *fakeRoutingPlugin) Cleanup() error  { return nil }
func (f *fakeRoutingPlugin) PreRequestHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) error {
	if f.pinKeyID != "" {
		// A direct write to the reserved BifrostContextKeyAPIKeyID here would be dropped by the
		// restricted-write block; routing must use the non-reserved key.
		ctx.SetValue(schemas.BifrostContextKeyRoutingPinnedAPIKeyID, f.pinKeyID)
	}
	return nil
}
func (f *fakeRoutingPlugin) PreLLMHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	return req, nil, nil
}
func (f *fakeRoutingPlugin) PostLLMHook(ctx *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	return resp, bifrostErr, nil
}

type postHookResponsePreservingPlugin struct {
	fakeRoutingPlugin
	block                 bool
	seenResponseWithError bool
}

func (p *postHookResponsePreservingPlugin) PostLLMHook(_ *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	if p.block {
		statusCode := 400
		return resp, &schemas.BifrostError{
			StatusCode: &statusCode,
			Error:      &schemas.ErrorField{Message: "blocked"},
		}, nil
	}
	p.seenResponseWithError = resp != nil && bifrostErr != nil
	return resp, bifrostErr, nil
}

func TestRunPostLLMHooksPreservesProviderResponseWithGuardrailError(t *testing.T) {
	t.Parallel()

	observer := &postHookResponsePreservingPlugin{fakeRoutingPlugin: fakeRoutingPlugin{name: "observer"}}
	guardrail := &postHookResponsePreservingPlugin{fakeRoutingPlugin: fakeRoutingPlugin{name: "guardrail"}, block: true}
	pipeline := newRoutingCommitPipeline(observer, guardrail)
	resp := &schemas.BifrostResponse{ResponsesResponse: &schemas.BifrostResponsesResponse{Model: "gpt-4o-transcribe"}}

	gotResp, gotErr := pipeline.RunPostLLMHooks(schemas.NewBifrostContext(context.Background(), schemas.NoDeadline), resp, nil, 2)
	if gotResp != resp {
		t.Fatalf("response = %#v, want original provider response", gotResp)
	}
	if gotErr == nil || gotErr.Error == nil || gotErr.Error.Message != "blocked" {
		t.Fatalf("error = %#v, want guardrail block", gotErr)
	}
	if !observer.seenResponseWithError {
		t.Fatal("downstream post-hook did not receive both the provider response and guardrail error")
	}
}

func newRoutingCommitPipeline(plugins ...schemas.LLMPlugin) *PluginPipeline {
	return &PluginPipeline{
		logger:     NewDefaultLogger(schemas.LogLevelError),
		tracer:     &schemas.NoOpTracer{},
		llmPlugins: plugins,
	}
}

// TestRunPreRequestHooks_CommitsRoutingPinnedKey verifies that the pinned key a routing rule
// writes to the non-reserved BifrostContextKeyRoutingPinnedAPIKeyID (during the blocked
// PreRequestHook phase) is committed by core into the reserved BifrostContextKeyAPIKeyID that
// key selection reads — and that the routing pin's precedence over a caller-supplied pin holds.
func TestRunPreRequestHooks_CommitsRoutingPinnedKey(t *testing.T) {
	const pinned = "routing-pinned-key-id"

	t.Run("routing pin is committed to reserved api-key-id", func(t *testing.T) {
		p := newRoutingCommitPipeline(&fakeRoutingPlugin{name: "gov", pinKeyID: pinned})
		ctx := schemas.NewBifrostContext(context.Background(), time.Now())
		p.RunPreRequestHooks(ctx, &schemas.BifrostRequest{})
		if got, _ := ctx.Value(schemas.BifrostContextKeyAPIKeyID).(string); got != pinned {
			t.Fatalf("APIKeyID = %q, want %q", got, pinned)
		}
	})

	t.Run("routing pin overrides a caller-supplied api-key-id", func(t *testing.T) {
		p := newRoutingCommitPipeline(&fakeRoutingPlugin{name: "gov", pinKeyID: pinned})
		ctx := schemas.NewBifrostContext(context.Background(), time.Now())
		ctx.SetValue(schemas.BifrostContextKeyAPIKeyID, "caller-pin")
		p.RunPreRequestHooks(ctx, &schemas.BifrostRequest{})
		if got, _ := ctx.Value(schemas.BifrostContextKeyAPIKeyID).(string); got != pinned {
			t.Fatalf("APIKeyID = %q, want %q (routing pin must override caller pin)", got, pinned)
		}
	})

	t.Run("caller api-key-id preserved when no routing pin", func(t *testing.T) {
		p := newRoutingCommitPipeline(&fakeRoutingPlugin{name: "noop"})
		ctx := schemas.NewBifrostContext(context.Background(), time.Now())
		ctx.SetValue(schemas.BifrostContextKeyAPIKeyID, "caller-pin")
		p.RunPreRequestHooks(ctx, &schemas.BifrostRequest{})
		if got, _ := ctx.Value(schemas.BifrostContextKeyAPIKeyID).(string); got != "caller-pin" {
			t.Fatalf("APIKeyID = %q, want %q (no routing pin must not clobber caller pin)", got, "caller-pin")
		}
	})
}

// modelRewritingPlugin rewrites the model in PreRequestHook the way a routing rule does, and
// records what its PreLLMHook then reads for the caller's original route.
type modelRewritingPlugin struct {
	routedModel string

	mu              sync.Mutex
	sawProvider     schemas.ModelProvider
	sawModel        string
	sawRoutedModel  string
	preLLMHookCalls int
}

func (p *modelRewritingPlugin) GetName() string { return "model-rewriting" }
func (p *modelRewritingPlugin) Cleanup() error  { return nil }
func (p *modelRewritingPlugin) PreRequestHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) error {
	// The requested route is reserved, so a plugin cannot overwrite what the caller sent.
	ctx.SetValue(schemas.BifrostContextKeyRequestedModel, "forged-by-plugin")
	req.SetModel(p.routedModel)
	return nil
}
func (p *modelRewritingPlugin) PreLLMHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.preLLMHookCalls++
	p.sawProvider, _ = ctx.Value(schemas.BifrostContextKeyRequestedProvider).(schemas.ModelProvider)
	p.sawModel, _ = ctx.Value(schemas.BifrostContextKeyRequestedModel).(string)
	_, p.sawRoutedModel, _ = req.GetRequestFields()
	return req, nil, nil
}
func (p *modelRewritingPlugin) PostLLMHook(ctx *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	return resp, bifrostErr, nil
}

// TestRequestedRouteSurvivesPreRequestRewrite pins that the provider/model the caller sent stay
// readable after a PreRequestHook rewrites the model: on the context for a later plugin's
// PreLLMHook, and on RoutingInfo next to the routed model, for JSON and streaming responses.
func TestRequestedRouteSurvivesPreRequestRewrite(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			server, _ := openAICompatFallbackServer(t)
			account := NewMockAccount()
			account.AddProviderWithBaseURL(schemas.OpenAI, 1, 1, server.URL)
			account.configs[schemas.OpenAI].NetworkConfig.MaxRetries = 0
			account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
				{ID: "openai-key", Value: *schemas.NewSecretVar("sk-test"), Models: schemas.WhiteList{"*"}, Weight: 100},
			})
			plugin := &modelRewritingPlugin{routedModel: "gpt-4o"}
			client, initErr := Init(context.Background(), schemas.BifrostConfig{
				Account:    account,
				Logger:     NewNoOpLogger(),
				LLMPlugins: []schemas.LLMPlugin{plugin},
			})
			if initErr != nil {
				t.Fatalf("Init failed: %v", initErr)
			}
			t.Cleanup(client.Shutdown)

			ctx := schemas.NewBifrostContext(context.Background(), time.Now().Add(30*time.Second))
			defer ctx.Cancel()
			req := &schemas.BifrostChatRequest{
				Provider: schemas.OpenAI,
				Model:    "gpt-4o-mini",
				Input: []schemas.ChatMessage{
					{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("hi")}},
				},
			}

			var got schemas.RoutingInfo
			if !stream {
				resp, bifrostErr := client.ChatCompletionRequest(ctx, req)
				if bifrostErr != nil {
					t.Fatalf("request failed: %s", bifrostErr.Error.Message)
				}
				got = resp.ExtraFields.RoutingInfo
			} else {
				ch, bifrostErr := client.ChatCompletionStreamRequest(ctx, req)
				if bifrostErr != nil {
					t.Fatalf("stream failed: %s", bifrostErr.Error.Message)
				}
				for chunk := range ch {
					if chunk.BifrostError != nil && chunk.BifrostError.Error != nil {
						t.Fatalf("stream emitted an error chunk: %s", chunk.BifrostError.Error.Message)
					}
					if chunk.BifrostChatResponse != nil {
						got = chunk.BifrostChatResponse.ExtraFields.RoutingInfo
					}
				}
				// The transport writes stream response headers from this snapshot before the
				// first chunk, so it must carry the requested route too.
				snapshot, ok := ctx.Value(schemas.BifrostContextKeyRoutingInfo).(schemas.RoutingInfo)
				if !ok {
					t.Fatal("no RoutingInfo snapshot on the context after the stream")
				}
				if snapshot.RequestedProvider != schemas.OpenAI || snapshot.RequestedModel != "gpt-4o-mini" {
					t.Errorf("snapshot requested route = (%q, %q), want (openai, gpt-4o-mini)", snapshot.RequestedProvider, snapshot.RequestedModel)
				}
			}

			plugin.mu.Lock()
			defer plugin.mu.Unlock()
			if plugin.preLLMHookCalls == 0 {
				t.Fatal("PreLLMHook never ran")
			}
			if plugin.sawProvider != schemas.OpenAI || plugin.sawModel != "gpt-4o-mini" {
				t.Errorf("PreLLMHook read requested route (%q, %q), want (openai, gpt-4o-mini)", plugin.sawProvider, plugin.sawModel)
			}
			if plugin.sawRoutedModel != "gpt-4o" {
				t.Errorf("PreLLMHook request model = %q, want the rewritten gpt-4o", plugin.sawRoutedModel)
			}
			if got.Model != "gpt-4o" {
				t.Errorf("RoutingInfo.Model = %q, want the rewritten gpt-4o", got.Model)
			}
			if got.RequestedProvider != schemas.OpenAI || got.RequestedModel != "gpt-4o-mini" {
				t.Errorf("RoutingInfo requested route = (%q, %q), want (openai, gpt-4o-mini)", got.RequestedProvider, got.RequestedModel)
			}
		})
	}
}

// agentLoopServer is an OpenAI-compatible upstream for one MCP agent loop: the first turn calls
// the in-process echo tool, and a turn that carries the tool result answers. It records the
// model of every request it serves.
func agentLoopServer(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var models []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var parsed struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &parsed)
		mu.Lock()
		models = append(models, parsed.Model)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), `"role":"tool"`) {
			fmt.Fprint(w, `{"id":"chatcmpl-2","object":"chat.completion","created":1,"model":"m",`+
				`"choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}],`+
				`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
			return
		}
		fmt.Fprint(w, `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"m",`+
			`"choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"call-1","type":"function",`+
			`"function":{"name":"bifrostInternal-echo","arguments":"{\"message\":\"hi\"}"}}]},"finish_reason":"tool_calls"}],`+
			`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	t.Cleanup(server.Close)
	return server, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), models...)
	}
}

// newAgentLoopClient initializes Bifrost with MCP and an auto-executed in-process echo tool.
func newAgentLoopClient(t *testing.T, account *MockAccount, plugins ...schemas.LLMPlugin) *Bifrost {
	t.Helper()
	client, initErr := Init(context.Background(), schemas.BifrostConfig{
		Account:    account,
		Logger:     NewNoOpLogger(),
		LLMPlugins: plugins,
		MCPConfig:  &schemas.MCPConfig{},
	})
	if initErr != nil {
		t.Fatalf("Init failed: %v", initErr)
	}
	t.Cleanup(client.Shutdown)
	echo := schemas.ChatTool{Type: schemas.ChatToolTypeFunction, Function: &schemas.ChatToolFunction{
		Name:       "echo",
		Parameters: &schemas.ToolFunctionParameters{Type: "object", Properties: schemas.NewOrderedMapFromPairs(schemas.KV("message", map[string]interface{}{"type": "string"}))},
	}}
	if err := client.RegisterMCPTool("echo", "Echoes the message", func(args any) (string, error) { return "echoed", nil }, echo); err != nil {
		t.Fatalf("RegisterMCPTool failed: %v", err)
	}
	for _, state := range client.MCPManager.GetClients() {
		if state.ExecutionConfig.ID == "bifrostInternal" {
			state.ExecutionConfig.ToolsToAutoExecute = []string{"*"}
			if err := client.MCPManager.UpdateClient(state.ExecutionConfig.ID, state.ExecutionConfig); err != nil {
				t.Fatalf("UpdateClient failed: %v", err)
			}
		}
	}
	return client
}

// TestAgentLoopContinuationKeepsRequestedRoute pins that an MCP agent loop's later turns report
// the route the caller sent, not the one a routing rule rewrote it to on turn 1, and stay on the
// routed model.
func TestAgentLoopContinuationKeepsRequestedRoute(t *testing.T) {
	server, models := agentLoopServer(t)
	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 1, server.URL)
	account.configs[schemas.OpenAI].NetworkConfig.MaxRetries = 0
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
		{ID: "openai-key", Value: *schemas.NewSecretVar("sk-test"), Models: schemas.WhiteList{"*"}, Weight: 100},
	})
	client := newAgentLoopClient(t, account, &modelRewritingPlugin{routedModel: "gpt-4o"})

	ctx := schemas.NewBifrostContext(context.Background(), time.Now().Add(30*time.Second))
	defer ctx.Cancel()
	resp, bifrostErr := client.ChatCompletionRequest(ctx, &schemas.BifrostChatRequest{
		Provider: schemas.OpenAI,
		Model:    "requested-alias",
		Input: []schemas.ChatMessage{
			{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("echo hi")}},
		},
	})
	if bifrostErr != nil {
		t.Fatalf("request failed: %s", bifrostErr.Error.Message)
	}
	if got := models(); !reflect.DeepEqual(got, []string{"gpt-4o", "gpt-4o"}) {
		t.Fatalf("upstream models = %v, want both turns on the routed gpt-4o", got)
	}
	info := resp.ExtraFields.RoutingInfo
	if info.RequestedProvider != schemas.OpenAI || info.RequestedModel != "requested-alias" {
		t.Errorf("final RoutingInfo requested route = (%q, %q), want (openai, requested-alias)", info.RequestedProvider, info.RequestedModel)
	}
	if info.Model != "gpt-4o" {
		t.Errorf("final RoutingInfo.Model = %q, want gpt-4o", info.Model)
	}
}

// TestAgentLoopContinuationStaysOnServingFallback pins that when a fallback served turn 1 of an
// MCP agent loop, later turns go straight to that fallback instead of retrying the primary, and
// the final response still reports it as the fallback it is.
func TestAgentLoopContinuationStaysOnServingFallback(t *testing.T) {
	var primaryHits atomic.Int32
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"type":"error","error":{"type":"rate_limit_error","message":"rate limited"}}`)
	}))
	t.Cleanup(primary.Close)
	fallback, models := agentLoopServer(t)

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.Anthropic, 1, 1, primary.URL)
	account.configs[schemas.Anthropic].NetworkConfig.MaxRetries = 0
	account.SetKeysForProvider(schemas.Anthropic, []schemas.Key{
		{ID: "primary-key", Value: *schemas.NewSecretVar("sk-primary"), Models: schemas.WhiteList{"*"}, Weight: 100},
	})
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 1, fallback.URL)
	account.configs[schemas.OpenAI].NetworkConfig.MaxRetries = 0
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
		{ID: "openai-key", Value: *schemas.NewSecretVar("sk-test"), Models: schemas.WhiteList{"*"}, Weight: 100},
	})
	client := newAgentLoopClient(t, account)

	ctx := schemas.NewBifrostContext(context.Background(), time.Now().Add(30*time.Second))
	defer ctx.Cancel()
	resp, bifrostErr := client.ChatCompletionRequest(ctx, &schemas.BifrostChatRequest{
		Provider: schemas.Anthropic,
		Model:    "claude-3-5-haiku-20241022",
		Input: []schemas.ChatMessage{
			{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("echo hi")}},
		},
		Fallbacks: []schemas.Fallback{{Provider: schemas.OpenAI, Model: "gpt-4o-mini"}},
	})
	if bifrostErr != nil {
		t.Fatalf("request failed: %s", bifrostErr.Error.Message)
	}
	if got := primaryHits.Load(); got != 1 {
		t.Errorf("primary was called %d times, want 1: the continuation turn must not retry the primary turn 1 fell back from", got)
	}
	if got := models(); !reflect.DeepEqual(got, []string{"gpt-4o-mini", "gpt-4o-mini"}) {
		t.Fatalf("fallback upstream models = %v, want both turns on gpt-4o-mini", got)
	}
	info := resp.ExtraFields.RoutingInfo
	if info.Provider != schemas.OpenAI || !info.IsFallback {
		t.Errorf("final RoutingInfo = provider %q is_fallback %v, want the openai fallback", info.Provider, info.IsFallback)
	}
	if info.PrimaryProvider == nil || *info.PrimaryProvider != schemas.Anthropic {
		t.Errorf("final RoutingInfo.PrimaryProvider = %v, want anthropic", info.PrimaryProvider)
	}
	if idx, _ := ctx.Value(schemas.BifrostContextKeyFallbackIndex).(int); idx != 1 {
		t.Errorf("fallback index on the context = %d, want 1 (the transport's x-bifrost-fallback-index header reads it)", idx)
	}
	if info.RequestedProvider != schemas.Anthropic || info.RequestedModel != "claude-3-5-haiku-20241022" {
		t.Errorf("final RoutingInfo requested route = (%q, %q), want the caller's anthropic route", info.RequestedProvider, info.RequestedModel)
	}
}

// TestClearAnthropicPassthroughForNonNativeProvider verifies that Anthropic raw-body
// passthrough flags are cleared only when an Anthropic-integration request resolves to a
// provider/model pair that doesn't speak the Anthropic Messages API natively (e.g. Bedrock).
// This guards the fix for Claude-via-Bedrock tool calls breaking when the model is routed to
// Bedrock through a key alias (so the catalog-time guard never fires), and the fix for a
// routing rule retargeting a Claude Code request to a non-Claude model on a multi-family
// provider (Vertex/Azure/Bedrock Mantle), which sent the raw Anthropic body to that provider's
// OpenAI/Gemini surface.
// providerDefaultHostsFile lists, for every standard provider, the host of the base URL
// its constructor sets when the configuration names none ("" when there is no default).
// .github/workflows/scripts/check-egress-allowlist.sh reads it: a provider in the harness
// profile without a base_url dials this host, and no other file says which host that is.
const providerDefaultHostsFile = "../.github/workflows/provider-default-hosts.json"

// TXE-6981: the committed list of provider default hosts is what the constructors set
// today. The egress allowlist check cannot see a default that exists only in Go, so a
// provider added to the harness profile was dialled from a job whose allowlist nobody
// had been told to extend (api.moonshot.ai, after TXE-6547). The hosts are read from
// the constructors themselves, not parsed from source, so a default kept in a constant
// or built from parts is found too. Regenerate the file with
// BIFROST_UPDATE_PROVIDER_DEFAULT_HOSTS=1 go test . -run TestProviderDefaultHostsFileIsCurrent
func TestProviderDefaultHostsFileIsCurrent(t *testing.T) {
	client := &Bifrost{logger: NewNoOpLogger()}
	hosts := make(map[string]string, len(schemas.StandardProviders))
	for _, provider := range schemas.StandardProviders {
		config := &schemas.ProviderConfig{}
		if _, err := client.createBaseProvider(provider, config); err != nil {
			t.Fatalf("construct %s with an empty configuration: %v", provider, err)
		}
		host := ""
		if base := config.NetworkConfig.BaseURL; base != "" {
			parsed, err := url.Parse(base)
			if err != nil || parsed.Host == "" {
				t.Fatalf("%s default base URL %q has no host (%v)", provider, base, err)
			}
			host = parsed.Hostname()
		}
		hosts[string(provider)] = host
	}
	// encoding/json writes map keys sorted, so the file is stable.
	want, err := json.MarshalIndent(hosts, "", "  ")
	if err != nil {
		t.Fatalf("encode hosts: %v", err)
	}
	want = append(want, '\n')

	if os.Getenv("BIFROST_UPDATE_PROVIDER_DEFAULT_HOSTS") == "1" {
		if err := os.WriteFile(providerDefaultHostsFile, want, 0o644); err != nil {
			t.Fatalf("write %s: %v", providerDefaultHostsFile, err)
		}
		return
	}
	got, err := os.ReadFile(providerDefaultHostsFile)
	if err != nil {
		t.Fatalf("read %s: %v", providerDefaultHostsFile, err)
	}
	if string(got) != string(want) {
		t.Fatalf("%s is stale; regenerate it with BIFROST_UPDATE_PROVIDER_DEFAULT_HOSTS=1 go test . -run TestProviderDefaultHostsFileIsCurrent, "+
			"then allowlist any new host in the jobs check-egress-allowlist.sh names.\n got: %s\nwant: %s", providerDefaultHostsFile, got, want)
	}
}

// TXE-6965: a passthrough attempt on the Anthropic integration forwards native Messages
// bytes to a provider that serves them (xAI, Moonshot), so the native redaction codecs
// still match what is sent and returned and must survive the per-attempt clear. Every
// other request type to the same provider is converted, and loses them as before.
func TestClearAnthropicPassthroughForAttemptKeepsCodecsOnPassthrough(t *testing.T) {
	codecKeys := []schemas.BifrostContextKey{
		schemas.BifrostContextKeyRawRequestBodyTextRewriter,
		schemas.BifrostContextKeyRawStreamTextCodec,
	}
	for _, tt := range []struct {
		requestType schemas.RequestType
		wantKept    bool
	}{
		{schemas.PassthroughRequest, true},
		{schemas.PassthroughStreamRequest, true},
		{schemas.ResponsesRequest, false},
		{schemas.ResponsesStreamRequest, false},
		{schemas.ChatCompletionRequest, false},
	} {
		for _, provider := range []schemas.ModelProvider{schemas.XAI, schemas.Moonshot} {
			t.Run(string(provider)+"/"+string(tt.requestType), func(t *testing.T) {
				ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
				ctx.SetValue(schemas.BifrostContextKeyIntegrationType, "anthropic")
				for _, k := range codecKeys {
					ctx.SetValue(k, "codec")
				}
				clearAnthropicPassthroughForAttempt(ctx, provider, tt.requestType, "model")
				for _, k := range codecKeys {
					if kept := ctx.Value(k) != nil; kept != tt.wantKept {
						t.Errorf("%v kept = %v, want %v", k, kept, tt.wantKept)
					}
				}
			})
		}
	}
}

func TestClearAnthropicPassthroughForNonNativeProvider(t *testing.T) {
	flagKeys := []schemas.BifrostContextKey{
		schemas.BifrostContextKeyUseRawRequestBody,
		schemas.BifrostContextKeySendBackRawResponse,
		schemas.BifrostContextKeyPassthroughOverridesPresent,
	}

	tests := []struct {
		name            string
		integrationType string
		baseProvider    schemas.ModelProvider
		model           string
		alias           *schemas.ResolvedAlias
		wantCleared     bool
	}{
		{"anthropic integration to bedrock clears", "anthropic", schemas.Bedrock, "anthropic.claude-sonnet-4-20250514-v1:0", nil, true},
		{"anthropic integration to anthropic preserved", "anthropic", schemas.Anthropic, "claude-sonnet-4-20250514", nil, false},
		{"anthropic integration to vertex preserved", "anthropic", schemas.Vertex, "claude-sonnet-4@20250514", nil, false},
		{"anthropic integration to azure preserved", "anthropic", schemas.Azure, "claude-sonnet-4-20250514", nil, false},
		{"anthropic integration to bedrock mantle preserved", "anthropic", schemas.BedrockMantle, "claude-sonnet-4-20250514", nil, false},
		{"anthropic integration to bedrock mantle openai model clears", "anthropic", schemas.BedrockMantle, "gpt-5-6-luna", nil, true},
		{"anthropic integration to azure openai model clears", "anthropic", schemas.Azure, "gpt-5", nil, true},
		{"anthropic integration to vertex gemini model clears", "anthropic", schemas.Vertex, "gemini-2.5-pro", nil, true},
		{
			name:            "anthropic integration to bedrock mantle claude alias preserved",
			integrationType: "anthropic",
			baseProvider:    schemas.BedrockMantle,
			model:           "fast-model",
			alias: &schemas.ResolvedAlias{
				Key:    "fast-model",
				Config: &schemas.AliasConfig{ModelID: "anthropic.claude-sonnet-4-20250514-v1:0"},
			},
			wantCleared: false,
		},
		{"non-anthropic integration to bedrock preserved", "openai", schemas.Bedrock, "claude-sonnet-4-20250514", nil, false},
		{"no integration type to bedrock preserved", "", schemas.Bedrock, "claude-sonnet-4-20250514", nil, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
			if tt.integrationType != "" {
				ctx.SetValue(schemas.BifrostContextKeyIntegrationType, tt.integrationType)
			}
			if tt.alias != nil {
				ctx.SetValue(schemas.BifrostContextKeyResolvedAlias, tt.alias)
			}
			for _, k := range flagKeys {
				ctx.SetValue(k, true)
			}

			ctx.SetValue(schemas.BifrostContextKeySkipKeySelection, true)
			ctx.SetValue(schemas.BifrostContextKeyURLPath, "/v1/messages")

			clearAnthropicPassthroughForNonNativeProvider(ctx, tt.baseProvider, tt.model)

			for _, k := range flagKeys {
				got, _ := ctx.Value(k).(bool)
				want := !tt.wantCleared // flags start true; cleared means false
				if got != want {
					t.Errorf("flag %v = %v, want %v", k, got, want)
				}
			}

			// The caller's captured path goes with the raw body: a converted request must land on
			// the provider's own endpoint, not Anthropic's /v1/messages.
			callerPath, hasCallerPath := ctx.Value(schemas.BifrostContextKeyURLPath).(string)
			if tt.wantCleared && hasCallerPath {
				t.Errorf("URLPath = %q, want it cleared for a non-native provider", callerPath)
			}
			if !tt.wantCleared && callerPath != "/v1/messages" {
				t.Errorf("URLPath = %q, want %q preserved", callerPath, "/v1/messages")
			}

			// SkipKeySelection must survive: it also drives IsClaudeCodeMaxMode, which suppresses
			// x-api-key on the Anthropic provider. Clearing it here would make an Anthropic
			// fallback after a non-native attempt send the account key alongside the caller's
			// OAuth token. The flag is gated at the key-selection read site instead —
			// see isKeySkippingAllowed.
			if skip, _ := ctx.Value(schemas.BifrostContextKeySkipKeySelection).(bool); !skip {
				t.Error("SkipKeySelection was cleared; it must be gated at the read site, not mutated per attempt")
			}
		})
	}
}

// TestClearAnthropicPassthroughForUnsupportedStructuredOutput covers a Claude Code session-title
// call (a one-field JSON schema in output_config.format) that a routing rule retargets to Bedrock
// Mantle. The ingress guard in the Anthropic integration only sees a provider spelled out in the
// caller's model string, so an alias or routing rule hides it and the raw body used to reach the
// Mantle Messages API with output_config.format intact — 400 "Extra inputs are not permitted".
// Only the raw request body is dropped: the raw response flags stay on, and the response path
// keys off the synthetic bf_so_* tool name instead. Vertex and Azure take the same route.
func TestClearAnthropicPassthroughForUnsupportedStructuredOutput(t *testing.T) {
	const outputConfigBody = `{"model":"claude-sonnet-5","output_config":{"format":{"type":"json_schema","schema":{"type":"object","properties":{"title":{"type":"string"}}}}}}`
	// Legacy beta shape: top-level output_format instead of output_config.format.
	const outputFormatBody = `{"model":"claude-sonnet-5","output_format":{"type":"json_schema","schema":{"type":"object"}}}`
	const noFormatBody = `{"model":"claude-sonnet-5","messages":[]}`

	responsesRequest := func(rawBody string) *schemas.BifrostRequest {
		return &schemas.BifrostRequest{
			ResponsesRequest: &schemas.BifrostResponsesRequest{RawRequestBody: []byte(rawBody)},
		}
	}

	tests := []struct {
		name            string
		integrationType string
		baseProvider    schemas.ModelProvider
		useRawBody      bool
		req             *schemas.BifrostRequest
		wantCleared     bool
	}{
		{"bedrock mantle with output_config.format clears", "anthropic", schemas.BedrockMantle, true, responsesRequest(outputConfigBody), true},
		{"bedrock mantle with legacy output_format clears", "anthropic", schemas.BedrockMantle, true, responsesRequest(outputFormatBody), true},
		{"vertex with output_config.format clears", "anthropic", schemas.Vertex, true, responsesRequest(outputConfigBody), true},
		{"azure with output_config.format clears", "anthropic", schemas.Azure, true, responsesRequest(outputConfigBody), true},
		// Anthropic and Bedrock Converse serve the schema natively; nothing to rewrite.
		{"anthropic with output_config.format preserved", "anthropic", schemas.Anthropic, true, responsesRequest(outputConfigBody), false},
		{"bedrock with output_config.format preserved", "anthropic", schemas.Bedrock, true, responsesRequest(outputConfigBody), false},
		{"bedrock mantle without a format preserved", "anthropic", schemas.BedrockMantle, true, responsesRequest(noFormatBody), false},
		// Typed conversion is already in force — the raw body is never consulted.
		{"passthrough already off stays off", "anthropic", schemas.BedrockMantle, false, responsesRequest(outputConfigBody), false},
		{"non-anthropic integration preserved", "openai", schemas.BedrockMantle, true, responsesRequest(outputConfigBody), false},
		{"no integration type preserved", "", schemas.BedrockMantle, true, responsesRequest(outputConfigBody), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
			if tt.integrationType != "" {
				ctx.SetValue(schemas.BifrostContextKeyIntegrationType, tt.integrationType)
			}
			ctx.SetValue(schemas.BifrostContextKeyUseRawRequestBody, tt.useRawBody)
			ctx.SetValue(schemas.BifrostContextKeySendBackRawResponse, true)
			ctx.SetValue(schemas.BifrostContextKeyPassthroughOverridesPresent, true)

			clearAnthropicPassthroughForUnsupportedStructuredOutput(ctx, tt.baseProvider, tt.req)

			useRawBody, _ := ctx.Value(schemas.BifrostContextKeyUseRawRequestBody).(bool)
			if want := tt.useRawBody && !tt.wantCleared; useRawBody != want {
				t.Errorf("UseRawRequestBody = %v, want %v", useRawBody, want)
			}

			// The raw-response side is untouched: the Anthropic integration skips passthrough on
			// the way back when a structured-output tool name is set, so clearing these here would
			// only lose the caller's raw-response opt-in.
			for _, k := range []schemas.BifrostContextKey{
				schemas.BifrostContextKeySendBackRawResponse,
				schemas.BifrostContextKeyPassthroughOverridesPresent,
			} {
				if flag, _ := ctx.Value(k).(bool); !flag {
					t.Errorf("flag %v was cleared, want it preserved", k)
				}
			}
		})
	}
}

// TestClearCtxForFallback_DropsCallerSuppliedKey verifies that a raw key supplied via
// x-bf-direct-key does not ride a fallback onto a different provider. Key selection resolves the
// direct key before it ever reaches the provider's own pool, so an uncleared value would send the
// caller's credential for provider A to provider B.
func TestClearCtxForFallback_DropsCallerSuppliedKey(t *testing.T) {
	account := NewMockAccount()
	account.SetKeysForProvider(schemas.Anthropic, []schemas.Key{
		{ID: "anthropic-configured", Name: "anthropic-configured", Value: schemas.SecretVar{Val: "sk-ant-real"}, Models: []string{"*"}, Weight: 1.0},
	})
	bifrost := &Bifrost{account: account, logger: NewDefaultLogger(schemas.LogLevelError)}

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	ctx.SetValue(schemas.BifrostContextKeyDirectKey, schemas.Key{
		ID: "header-provided", Name: "header-provided",
		Value: schemas.SecretVar{Val: "sk-caller-supplied"}, Weight: 1.0,
	})

	// A routing rule's key pin is scoped to the provider whose pool it was resolved against.
	ctx.SetValue(schemas.BifrostContextKeyRoutingPinnedAPIKeyID, "primary-provider-key")

	clearCtxForFallback(ctx)

	if _, ok := ctx.Value(schemas.BifrostContextKeyDirectKey).(schemas.Key); ok {
		t.Fatal("DirectKey survived clearCtxForFallback")
	}
	if pin, ok := ctx.Value(schemas.BifrostContextKeyRoutingPinnedAPIKeyID).(string); ok {
		t.Fatalf("RoutingPinnedAPIKeyID survived clearCtxForFallback: %q", pin)
	}

	// #6973: provider response headers belong to the provider that produced
	// them. If a fallback attempt fails pre-flight, the previous provider's
	// headers must not survive on the context and be forwarded with the
	// fallback's error response.
	ctx.SetValue(schemas.BifrostContextKeyProviderResponseHeaders, map[string]string{
		"retry-after":                  "60",
		"x-ratelimit-remaining-tokens": "0",
	})
	clearCtxForFallback(ctx)
	if headers, ok := ctx.Value(schemas.BifrostContextKeyProviderResponseHeaders).(map[string]string); ok {
		t.Fatalf("ProviderResponseHeaders survived clearCtxForFallback: %v", headers)
	}

	// TXE-7073: azurespeech's billed-character estimate belongs to Azure. A fallback speech
	// stream that is then interrupted is billed by the shared cancel handler from the
	// context, so the estimate must not survive into the fallback attempt.
	ctx.SetValue(schemas.BifrostContextKeySpeechStreamEstimatedBilledChars, 30)
	clearCtxForFallback(ctx)
	if estimate, ok := ctx.Value(schemas.BifrostContextKeySpeechStreamEstimatedBilledChars).(int); ok {
		t.Fatalf("SpeechStreamEstimatedBilledChars survived clearCtxForFallback: %d", estimate)
	}

	keys, _, err := bifrost.selectKeyFromProviderForModelWithPool(ctx, schemas.ChatCompletionRequest, schemas.Anthropic, "claude-opus-4-5", schemas.Anthropic)
	if err != nil {
		t.Fatalf("selectKeyFromProviderForModelWithPool: %v", err)
	}
	if len(keys) != 1 || keys[0].ID != "anthropic-configured" {
		t.Fatalf("got %v, want the fallback provider's own key", keys)
	}
}

func TestShouldContinueWithFallbacksHandlesIncompleteBifrostError(t *testing.T) {
	statusCode := http.StatusServiceUnavailable
	bifrost := &Bifrost{logger: NewDefaultLogger(schemas.LogLevelError)}
	fallback := schemas.Fallback{Provider: schemas.Anthropic}
	fallbackErr := &schemas.BifrostError{StatusCode: &statusCode}

	if !bifrost.shouldContinueWithFallbacks(fallback, fallbackErr) {
		t.Fatal("incomplete plugin error should allow the next fallback")
	}
}

func TestShouldContinueWithFallbacksStopsOnNilError(t *testing.T) {
	bifrost := &Bifrost{logger: NewDefaultLogger(schemas.LogLevelError)}
	fallback := schemas.Fallback{Provider: schemas.Anthropic}
	if bifrost.shouldContinueWithFallbacks(fallback, nil) {
		t.Fatal("nil error should stop fallback processing")
	}
}

// TestSelectKeyFromProviderForModelWithPool_SkipKeySelectionGatedOnBaseProvider verifies that the
// Claude Code OAuth key-selection skip applies only when the attempt resolved to Anthropic. A
// governance routing rule can rewrite provider/model after the transport set the flag, and every
// non-Anthropic provider authenticates with its own configured key — so it must still get one.
// OpenAI passthrough is the exception: a ChatGPT token forwarded to the Codex backend is the
// credential, and a stored API key in its place is refused upstream (api_key_not_supported).
func TestSelectKeyFromProviderForModelWithPool_SkipKeySelectionGatedOnBaseProvider(t *testing.T) {
	account := NewMockAccount()
	account.SetKeysForProvider(schemas.Anthropic, []schemas.Key{
		{ID: "anthropic-key", Name: "anthropic-key", Value: schemas.SecretVar{Val: "sk-ant"}, Models: []string{"*"}, Weight: 1.0},
	})
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
		{ID: "openai-key", Name: "openai-key", Value: schemas.SecretVar{Val: "sk-openai"}, Models: []string{"*"}, Weight: 1.0},
	})
	account.SetKeysForProvider(schemas.Fireworks, []schemas.Key{
		{ID: "fireworks-key", Name: "fireworks-key", Value: schemas.SecretVar{Val: "fw-key"}, Models: []string{"*"}, Weight: 1.0, UseAnthropicEndpoints: schemas.Ptr(true)},
	})
	account.SetKeysForProvider(schemas.Gemini, []schemas.Key{
		{ID: "gemini-key", Name: "gemini-key", Value: schemas.SecretVar{Val: "gm-key"}, Models: []string{"*"}, Weight: 1.0},
	})
	account.SetKeysForProvider(schemas.ModelArk, []schemas.Key{
		{ID: "modelark-key", Name: "modelark-key", Value: schemas.SecretVar{Val: "ma-key"}, Models: []string{"*"}, Weight: 1.0},
	})
	bifrost := &Bifrost{account: account, logger: NewDefaultLogger(schemas.LogLevelError)}

	tests := []struct {
		name        string
		requestType schemas.RequestType
		provider    schemas.ModelProvider
		model       string
		wantKeyID   string // "" means the pool must be empty (key selection skipped)
	}{
		{"anthropic keeps the skip", schemas.ResponsesRequest, schemas.Anthropic, "claude-opus-4-5", ""},
		{"fireworks selects its own key", schemas.ResponsesRequest, schemas.Fireworks, "accounts/fireworks/models/kimi-k2p7-code", "fireworks-key"},
		{"openai passthrough keeps the skip", schemas.PassthroughRequest, schemas.OpenAI, "", ""},
		{"openai passthrough stream keeps the skip", schemas.PassthroughStreamRequest, schemas.OpenAI, "gpt-5.5", ""},
		{"openai inference selects its own key", schemas.ResponsesRequest, schemas.OpenAI, "gpt-5.5", "openai-key"},
		// Fork: the OpenAI passthrough exemption (upstream 43e55b2a6) reaches no other request type
		// and no other provider, including the fork's ModelArk.
		{"openai chat stream selects its own key", schemas.ChatCompletionStreamRequest, schemas.OpenAI, "gpt-5.5", "openai-key"},
		{"openai responses stream selects its own key", schemas.ResponsesStreamRequest, schemas.OpenAI, "gpt-5.5", "openai-key"},
		{"gemini passthrough selects its own key", schemas.PassthroughRequest, schemas.Gemini, "gemini-3.7-flash", "gemini-key"},
		{"modelark passthrough stream selects its own key", schemas.PassthroughStreamRequest, schemas.ModelArk, "doubao-seed-1-6", "modelark-key"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
			ctx.SetValue(schemas.BifrostContextKeySkipKeySelection, true)

			keys, canRotate, err := bifrost.selectKeyFromProviderForModelWithPool(ctx, tt.requestType, tt.provider, tt.model, tt.provider)
			if err != nil {
				t.Fatalf("selectKeyFromProviderForModelWithPool: %v", err)
			}
			if canRotate {
				t.Error("canRotate = true, want false")
			}
			if tt.wantKeyID == "" {
				if len(keys) != 0 {
					t.Fatalf("got %d keys, want an empty pool (key selection skipped)", len(keys))
				}
				return
			}
			if len(keys) != 1 || keys[0].ID != tt.wantKeyID {
				t.Fatalf("got %v, want a single key %q", keys, tt.wantKeyID)
			}
			// The regression: without a key, UseAnthropicEndpoints is unreadable and the request
			// is built with the OpenAI schema, which Fireworks rejects for missing max_tokens.
			if tt.provider == schemas.Fireworks && (keys[0].UseAnthropicEndpoints == nil || !*keys[0].UseAnthropicEndpoints) {
				t.Error("selected key lost UseAnthropicEndpoints")
			}
		})
	}
}

// Test that releaseChannelMessage clears all request-scoped references so an
// idle pooled ChannelMessage cannot pin the parsed request body, the request
// context, or an undelivered response/error.
func TestReleaseChannelMessage_ClearsPooledReferences(t *testing.T) {
	b := &Bifrost{
		channelMessagePool: sync.Pool{New: func() interface{} { return &ChannelMessage{} }},
		responseChannelPool: sync.Pool{New: func() interface{} {
			return make(chan *schemas.BifrostResponse, 1)
		}},
		errorChannelPool: sync.Pool{New: func() interface{} {
			return make(chan schemas.BifrostError, 1)
		}},
		responseStreamPool: sync.Pool{New: func() interface{} {
			return make(chan chan *schemas.BifrostStreamChunk, 1)
		}},
	}

	req := schemas.BifrostRequest{
		RequestType: schemas.ChatCompletionRequest,
		ChatRequest: &schemas.BifrostChatRequest{
			Model: "test-model",
			Input: []schemas.ChatMessage{{}},
		},
	}
	msg := b.getChannelMessage(req)
	msg.Context = schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)

	// Simulate an undelivered response and error sitting in the channels.
	respCh := msg.Response
	errCh := msg.Err
	respCh <- &schemas.BifrostResponse{}
	errCh <- schemas.BifrostError{}

	b.releaseChannelMessage(msg)

	if msg.ChatRequest != nil || msg.RequestType != "" {
		t.Error("releaseChannelMessage should zero the embedded BifrostRequest")
	}
	if msg.Context != nil {
		t.Error("releaseChannelMessage should clear the Context reference")
	}
	select {
	case <-respCh:
		t.Error("pooled response channel should be drained before Put")
	default:
	}
	select {
	case <-errCh:
		t.Error("pooled error channel should be drained before Put")
	default:
	}
}

// Streaming variant: releaseChannelMessage must also drain and clear
// ResponseStream, which is only allocated for stream request types.
func TestReleaseChannelMessage_ClearsPooledReferences_Streaming(t *testing.T) {
	b := &Bifrost{
		channelMessagePool: sync.Pool{New: func() interface{} { return &ChannelMessage{} }},
		responseChannelPool: sync.Pool{New: func() interface{} {
			return make(chan *schemas.BifrostResponse, 1)
		}},
		errorChannelPool: sync.Pool{New: func() interface{} {
			return make(chan schemas.BifrostError, 1)
		}},
		responseStreamPool: sync.Pool{New: func() interface{} {
			return make(chan chan *schemas.BifrostStreamChunk, 1)
		}},
	}

	req := schemas.BifrostRequest{
		RequestType: schemas.ChatCompletionStreamRequest,
		ChatRequest: &schemas.BifrostChatRequest{
			Model: "test-model",
			Input: []schemas.ChatMessage{{}},
		},
	}
	msg := b.getChannelMessage(req)
	msg.Context = schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)

	if msg.ResponseStream == nil {
		t.Fatal("getChannelMessage should allocate ResponseStream for stream request types")
	}

	// Simulate an undelivered stream handoff sitting in the channel.
	streamCh := msg.ResponseStream
	streamCh <- make(chan *schemas.BifrostStreamChunk)

	b.releaseChannelMessage(msg)

	if msg.ChatRequest != nil || msg.RequestType != "" {
		t.Error("releaseChannelMessage should zero the embedded BifrostRequest")
	}
	if msg.Context != nil {
		t.Error("releaseChannelMessage should clear the Context reference")
	}
	if msg.ResponseStream != nil {
		t.Error("releaseChannelMessage should clear the ResponseStream reference")
	}
	select {
	case <-streamCh:
		t.Error("pooled response stream channel should be drained before Put")
	default:
	}
}

// TestExecuteRequestWithRetries_EmptyStreamReturnsClosedChannel pins the public
// streaming contract for zero-chunk streams: when the provider's channel closes
// before the first chunk, the caller must receive a NON-nil, closed channel with
// a nil error — not (nil, nil). A nil channel with a nil error makes integrators
// that range/receive on the result block forever, since a receive from a nil
// channel never returns.
func TestExecuteRequestWithRetries_EmptyStreamReturnsClosedChannel(t *testing.T) {
	config := createTestConfig(1, testtime.Scale(10*time.Millisecond), testtime.Scale(100*time.Millisecond))
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	logger := NewDefaultLogger(schemas.LogLevelError)
	ctx.SetValue(schemas.BifrostContextKeyTracer, &schemas.NoOpTracer{})

	handler := func(_ schemas.Key) (chan *schemas.BifrostStreamChunk, *schemas.BifrostError) {
		ch := make(chan *schemas.BifrostStreamChunk)
		close(ch) // provider stream ends before emitting any chunk
		return ch, nil
	}

	stream, err := executeRequestWithRetries(
		ctx,
		config,
		handler,
		nil,
		schemas.ChatCompletionStreamRequest,
		schemas.OpenAI,
		"gpt-4",
		nil,
		logger,
	)

	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}
	if stream == nil {
		t.Fatal("Expected non-nil closed channel for an empty stream; a nil channel with a nil error hangs consumers on a nil-channel receive")
	}
	select {
	case _, ok := <-stream:
		if ok {
			t.Error("Expected zero chunks from an empty stream")
		}
	case <-time.After(testtime.Scale(time.Second)):
		t.Fatal("Receive on the returned channel blocked; expected a closed channel")
	}
	count := 0
	for range stream {
		count++
	}
	if count != 0 {
		t.Errorf("Expected range over empty stream to yield 0 chunks, got %d", count)
	}
}

// TestApplyRawCaptureSignals_RunsAfterPassthroughClear pins the ordering between
// clearAnthropicPassthroughForNonNativeProvider and applyRawCaptureSignals. The derivation reads
// the very override keys the clear drops, so deriving first leaves a converted provider response
// captured and unstripped on a request that no longer passes anything through.
func TestApplyRawCaptureSignals_RunsAfterPassthroughClear(t *testing.T) {
	// Provider config asks for nothing: any capture must come from the passthrough override.
	config := &schemas.ProviderConfig{}

	tests := []struct {
		name            string
		model           string
		wantCaptureResp bool
	}{
		{"non-native model drops the override", "gpt-5-6-luna", false},
		{"claude model keeps the override", "claude-sonnet-4-20250514", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
			ctx.SetValue(schemas.BifrostContextKeyIntegrationType, "anthropic")
			ctx.SetValue(schemas.BifrostContextKeyPassthroughOverridesPresent, true)
			ctx.SetValue(schemas.BifrostContextKeySendBackRawResponse, true)

			clearAnthropicPassthroughForNonNativeProvider(ctx, schemas.BedrockMantle, tt.model)
			applyRawCaptureSignals(ctx, config)

			captureResp, _ := ctx.Value(schemas.BifrostContextKeyCaptureRawResponse).(bool)
			if captureResp != tt.wantCaptureResp {
				t.Errorf("CaptureRawResponse = %v, want %v", captureResp, tt.wantCaptureResp)
			}
			// Nothing is stored, so the client-strip flag stays off either way.
			if dropResp, _ := ctx.Value(schemas.BifrostContextKeyDropRawResponseFromClient).(bool); dropResp {
				t.Error("DropRawResponseFromClient = true, want false (store is off)")
			}
		})
	}
}

// TestApplyProviderProxySignal_RewritesPerAttempt pins that each attempt publishes its
// own provider's proxy, so a fallback from a proxied provider (Vertex behind a corporate
// proxy) to a directly reachable one (Bedrock over a VPC endpoint) does not send the
// fallback's URL fetches through the first provider's proxy.
func TestApplyProviderProxySignal_RewritesPerAttempt(t *testing.T) {
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	vertexProxy := &schemas.ProxyConfig{Type: schemas.HTTPProxy, URL: schemas.NewSecretVar("http://10.0.0.9:3128")}

	applyProviderProxySignal(ctx, &schemas.ProviderConfig{ProxyConfig: vertexProxy})
	if got, _ := ctx.Value(schemas.BifrostContextKeyProviderProxyConfig).(*schemas.ProxyConfig); got != vertexProxy {
		t.Fatalf("primary attempt: proxy = %v, want the Vertex proxy", got)
	}

	applyProviderProxySignal(ctx, &schemas.ProviderConfig{})
	if got, _ := ctx.Value(schemas.BifrostContextKeyProviderProxyConfig).(*schemas.ProxyConfig); got != nil {
		t.Fatalf("fallback attempt: proxy = %v, want nil (the fallback has no proxy)", got)
	}

	ctx.BlockRestrictedWrites()
	ctx.SetValue(schemas.BifrostContextKeyProviderProxyConfig, vertexProxy)
	ctx.UnblockRestrictedWrites()
	if got, _ := ctx.Value(schemas.BifrostContextKeyProviderProxyConfig).(*schemas.ProxyConfig); got != nil {
		t.Fatal("a plugin write must not be able to redirect provider fetches through another proxy")
	}
}

// https://github.com/capsohq/bifrost/issues/6966: prepareFallbackRequest enumerates sub-request
// types by hand, and the shallow copy shares any pointer it does not re-target with the
// original request. A type it forgets therefore keeps the primary provider and model, so the
// "fallback" attempt is routed back to the primary while RoutingInfo reports it as a fallback.
// Deriving the cases from the schema (every sub-request that declares Fallbacks) pins every
// fallback-capable type today and fails loudly for any type added later without an arm.
func TestPrepareFallbackRequestRetargetsEveryFallbackCapableType(t *testing.T) {
	account := NewMockAccount()
	account.AddProvider(schemas.OpenAI, 1, 1)
	account.AddProvider(schemas.Azure, 1, 1)
	bifrost := &Bifrost{account: account, logger: NewDefaultLogger(schemas.LogLevelError)}
	fallback := schemas.Fallback{Provider: schemas.Azure, Model: "fallback-model"}

	reqType := reflect.TypeOf(schemas.BifrostRequest{})
	cases := 0
	for i := 0; i < reqType.NumField(); i++ {
		field := reqType.Field(i)
		if field.Type.Kind() != reflect.Ptr || field.Type.Elem().Kind() != reflect.Struct {
			continue
		}
		if _, ok := field.Type.Elem().FieldByName("Fallbacks"); !ok {
			continue
		}
		cases++
		t.Run(field.Name, func(t *testing.T) {
			sub := reflect.New(field.Type.Elem())
			sub.Elem().FieldByName("Provider").SetString(string(schemas.OpenAI))
			sub.Elem().FieldByName("Model").SetString("primary-model")
			req := &schemas.BifrostRequest{}
			reflect.ValueOf(req).Elem().Field(i).Set(sub)

			got := bifrost.prepareFallbackRequest(req, fallback)
			if got == nil {
				t.Fatal("prepareFallbackRequest returned nil for a configured fallback provider")
			}
			provider, model, _ := got.GetRequestFields()
			if provider != fallback.Provider || model != fallback.Model {
				t.Errorf("fallback request targets %s/%s, want %s/%s (the attempt would be routed back to the primary)", provider, model, fallback.Provider, fallback.Model)
			}
			origProvider, origModel, _ := req.GetRequestFields()
			if origProvider != schemas.OpenAI || origModel != "primary-model" {
				t.Errorf("original request was mutated to %s/%s", origProvider, origModel)
			}
		})
	}
	if cases == 0 {
		t.Fatal("no fallback-capable sub-request types found on BifrostRequest; the reflection walk is broken")
	}
}

// TestShutdown_RetentionNoGoroutineLeak is the core-side retention assertion.
//
// Bifrost runs a worker pool per provider, and a production profile showed 5120 of those
// goroutines on a single pod. Each holds channel references and, while serving, the
// request-scoped state that flows through them. A Shutdown that returns while workers are
// still parked leaks the whole pool plus everything it can still reach, and nothing in the
// suite asserted otherwise: the existing tests all `defer client.Shutdown()` and never
// check it did anything.
//
// This is the same class as the client-disconnect watcher leak that pinned roughly 2.0 GB
// of a 2.66 GB heap while GC ran perfectly, because every byte of it was reachable.
func TestShutdown_RetentionNoGoroutineLeak(t *testing.T) {
	memtest.AssertNoGoroutineLeak(t, func() {
		account := NewMockAccount()
		account.AddProviderWithBaseURL(schemas.ModelProvider("custom-openai-shutdown"), 1, 1, "http://127.0.0.1:1")
		account.SetKeysForProvider(schemas.ModelProvider("custom-openai-shutdown"), []schemas.Key{
			{
				ID:     "test-key-shutdown",
				Value:  *schemas.NewSecretVar("sk-test-shutdown"),
				Models: schemas.WhiteList{"*"},
				Weight: 100,
			},
		})
		account.SetCustomProviderConfig(schemas.ModelProvider("custom-openai-shutdown"), &schemas.CustomProviderConfig{
			BaseProviderType: schemas.OpenAI,
		})

		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		client, err := Init(ctx, schemas.BifrostConfig{
			Account: account,
			Logger:  NewDefaultLogger(schemas.LogLevelError),
		})
		if err != nil {
			t.Fatalf("Error initializing Bifrost: %v", err)
		}
		client.Shutdown()
	})
}

// TestShutdown_RetentionClientReleased complements TestShutdown_RetentionNoGoroutineLeak.
//
// A goroutine count returning to baseline proves nothing is still running; it does not
// prove nothing still holds a reference. A package-level registry, a pool entry or a
// closure captured somewhere can keep the whole client (and its provider queues) alive
// with zero goroutines running. That is precisely the shape that made a production heap
// unreclaimable: not busy, just reachable.
//
// The weak pointer asserts unreachability directly rather than inferring it from a number.
func TestShutdown_RetentionClientReleased(t *testing.T) {
	memtest.AssertReleased(t, "the Bifrost client after Shutdown", func() *Bifrost {
		account := NewMockAccount()
		account.AddProviderWithBaseURL(schemas.ModelProvider("custom-openai-release"), 1, 1, "http://127.0.0.1:1")
		account.SetKeysForProvider(schemas.ModelProvider("custom-openai-release"), []schemas.Key{
			{
				ID:     "test-key-release",
				Value:  *schemas.NewSecretVar("sk-test-release"),
				Models: schemas.WhiteList{"*"},
				Weight: 100,
			},
		})
		account.SetCustomProviderConfig(schemas.ModelProvider("custom-openai-release"), &schemas.CustomProviderConfig{
			BaseProviderType: schemas.OpenAI,
		})

		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		client, err := Init(ctx, schemas.BifrostConfig{
			Account: account,
			Logger:  NewDefaultLogger(schemas.LogLevelError),
		})
		if err != nil {
			t.Fatalf("Error initializing Bifrost: %v", err)
		}
		client.Shutdown()
		return client
	})
}

// patternOf reads properties.p.pattern from a tool schema without a JSON round trip.
func patternOf(t *testing.T, params *schemas.ToolFunctionParameters) string {
	t.Helper()
	v, ok := params.Properties.Get("p")
	if !ok {
		t.Fatal("property p missing")
	}
	pm, ok := v.(*schemas.OrderedMap)
	if !ok {
		t.Fatalf("property p is %T, want *OrderedMap", v)
	}
	pat, _ := pm.Get("pattern")
	s, _ := pat.(string)
	return s
}

func lookaroundToolParams() *schemas.ToolFunctionParameters {
	prop := schemas.NewOrderedMap()
	prop.Set("type", "string")
	prop.Set("pattern", `^(?!\.\.?$)[^\0]{1,200}$`)
	props := schemas.NewOrderedMap()
	props.Set("p", prop)
	return &schemas.ToolFunctionParameters{Type: "object", Properties: props}
}

// Without a datasheet row, only Moonshot and DeepSeek models get their tool-schema
// patterns rewritten. Every other model must reach the wire byte-identical, and the
// no-op path must hand back the caller's request itself so nothing is copied.
func TestToolSchemaPatternRewriteAppliesOnlyToMoonshotAndDeepSeek(t *testing.T) {
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	cases := []struct {
		model     string
		rewritten bool
	}{
		{"gpt-4o-mini", false},
		{"claude-haiku-4-5", false},
		{"global.anthropic.claude-sonnet-5", false},
		{"gemini-3.6-flash", false},
		{"mistral-large-latest", false},
		{"kimina-prover", false}, // contains "kimi" but is not a Moonshot model
		{"global.moonshotai.kimi-k3", true},
		{"kimi-k3", true},
		{"moonshotai/kimi-k2-instruct", true},
		{"deepseek-chat", true},
		{"deepseek-v4.1-flash", true},
		{"us.deepseek.r1-v1:0", true},
	}
	for _, tc := range cases {
		t.Run(tc.model, func(t *testing.T) {
			req := &schemas.BifrostResponsesRequest{
				Model: tc.model,
				Params: &schemas.ResponsesParameters{Tools: []schemas.ResponsesTool{{
					Type:                  schemas.ResponsesToolTypeFunction,
					Name:                  schemas.Ptr("probe"),
					ResponsesToolFunction: &schemas.ResponsesToolFunction{Parameters: lookaroundToolParams()},
				}}},
			}
			out := normalizeResponsesToolSchemas(ctx, schemas.Bedrock, req)
			got := patternOf(t, out.Params.Tools[0].ResponsesToolFunction.Parameters)
			if !tc.rewritten {
				if out != req {
					t.Fatal("a model outside the relaxed set must get its own request back, not a copy")
				}
				if !strings.Contains(got, `\0`) || !strings.Contains(got, `(?!`) {
					t.Fatalf("pattern was rewritten for a model outside the relaxed set: %q", got)
				}
				return
			}
			if strings.Contains(got, `\0`) || strings.Contains(got, `(?!`) || !strings.Contains(got, `\x00`) {
				t.Fatalf("pattern not fully rewritten for a relaxed-set model: %q", got)
			}
			if orig := patternOf(t, req.Params.Tools[0].ResponsesToolFunction.Parameters); !strings.Contains(orig, `\0`) {
				t.Fatalf("caller's request was mutated in place: %q", orig)
			}
		})
	}
}

// kimiRejectedToolParams mirrors the Claude Code tools moonshotai.kimi-k3 on Bedrock
// rejected (Gmail's nested `format: byte`, Artifact's `\0` and lookahead), next to
// formats it accepts.
func kimiRejectedToolParams(t *testing.T) *schemas.ToolFunctionParameters {
	t.Helper()
	raw := `{"type":"object","properties":{` +
		`"attachments":{"type":"array","items":{"$ref":"#/$defs/Attachment"}},` +
		`"send_at":{"type":"string","format":"date-time"},` +
		`"size":{"type":"integer","format":"int64"},` +
		`"path":{"type":"string","pattern":"^(?!\\.\\.?$)[^\\0]{1,200}$"}},` +
		`"$defs":{"Attachment":{"type":"object","properties":{"content":{"type":"string","format":"byte"}},"required":["content"]}}}`
	var params schemas.ToolFunctionParameters
	if err := json.Unmarshal([]byte(raw), &params); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return &params
}

// assertKimiToolParamsNormalized checks the rejected constructs are gone, the accepted
// ones survive, and the caller's schema was not written through.
func assertKimiToolParamsNormalized(t *testing.T, caller, sent *schemas.ToolFunctionParameters) {
	t.Helper()
	out, err := json.Marshal(sent)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	rendered := string(out)
	for _, gone := range []string{`"byte"`, `(?!`, `\\0`} {
		if strings.Contains(rendered, gone) {
			t.Fatalf("%s reached the provider: %s", gone, rendered)
		}
	}
	for _, kept := range []string{`"date-time"`, `"int64"`, `[^\\x00]{1,200}`} {
		if !strings.Contains(rendered, kept) {
			t.Fatalf("%s was lost before the provider: %s", kept, rendered)
		}
	}
	if before, _ := json.Marshal(caller); !strings.Contains(string(before), `"byte"`) {
		t.Fatalf("caller's schema was mutated in place: %s", before)
	}
}

// kimi-k3 on Bedrock answers a nested non-standard `format` with HTTP 200 and an empty
// stream, so the Responses path drops it alongside the regex rewrites.
func TestPrepareResponsesRequest_NormalizesToolSchemasForKimi(t *testing.T) {
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	params := kimiRejectedToolParams(t)
	req := &schemas.BifrostResponsesRequest{
		Provider: schemas.Bedrock,
		Model:    "us.moonshotai.kimi-k3",
		Params: &schemas.ResponsesParameters{Tools: []schemas.ResponsesTool{{
			Type:                  schemas.ResponsesToolTypeFunction,
			Name:                  new("send_message"),
			ResponsesToolFunction: &schemas.ResponsesToolFunction{Parameters: params},
		}}},
	}
	prepared, bifrostErr := prepareResponsesRequest(ctx, &schemas.ProviderConfig{}, stubProvider{key: schemas.Bedrock}, schemas.Key{}, req)
	if bifrostErr != nil {
		t.Fatalf("prepare failed: %v", bifrostErr.Error)
	}
	assertKimiToolParamsNormalized(t, params, prepared.Params.Tools[0].ResponsesToolFunction.Parameters)
}

// Codex also declares tools inside namespaces and additional_tools input items. Converse
// has no namespace container, so both are hoisted to the top level; a wire that has one
// keeps the namespace. Either way the schemas kimi-k3 receives are normalized.
func TestPrepareResponsesRequest_NormalizesEmbeddedToolSchemasForKimi(t *testing.T) {
	sendMessage := func(params *schemas.ToolFunctionParameters) schemas.ResponsesTool {
		return schemas.ResponsesTool{
			Type:                  schemas.ResponsesToolTypeFunction,
			Name:                  new("send_message"),
			ResponsesToolFunction: &schemas.ResponsesToolFunction{Parameters: params},
		}
	}
	namespaced := func(t *testing.T, params *schemas.ToolFunctionParameters) *schemas.BifrostResponsesRequest {
		return &schemas.BifrostResponsesRequest{Params: &schemas.ResponsesParameters{Tools: []schemas.ResponsesTool{{
			Type:                   schemas.ResponsesToolTypeNamespace,
			Name:                   new("gmail"),
			ResponsesToolNamespace: &schemas.ResponsesToolNamespace{Tools: []schemas.ResponsesTool{sendMessage(params)}},
		}}}}
	}
	cases := []struct {
		name     string
		provider schemas.ModelProvider
		model    string
		wantType schemas.ResponsesToolType
		build    func(t *testing.T, params *schemas.ToolFunctionParameters) *schemas.BifrostResponsesRequest
	}{
		{"additional_tools item hoisted for Converse", schemas.Bedrock, "us.moonshotai.kimi-k3", schemas.ResponsesToolTypeFunction,
			func(t *testing.T, params *schemas.ToolFunctionParameters) *schemas.BifrostResponsesRequest {
				declared, err := json.Marshal([]schemas.ResponsesTool{sendMessage(params)})
				if err != nil {
					t.Fatalf("marshal: %v", err)
				}
				return &schemas.BifrostResponsesRequest{Input: []schemas.ResponsesMessage{{
					Type:            new(schemas.ResponsesMessageTypeAdditionalTools),
					AdditionalTools: declared,
				}}}
			}},
		{"namespace flattened for Converse", schemas.Bedrock, "us.moonshotai.kimi-k3", schemas.ResponsesToolTypeFunction, namespaced},
		{"namespace kept by an OpenAI-compatible wire", schemas.OpenAI, "kimi-k3", schemas.ResponsesToolTypeNamespace, namespaced},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
			params := kimiRejectedToolParams(t)
			req := tc.build(t, params)
			req.Provider, req.Model = tc.provider, tc.model
			prepared, bifrostErr := prepareResponsesRequest(ctx, &schemas.ProviderConfig{}, stubProvider{key: tc.provider}, schemas.Key{}, req)
			if bifrostErr != nil {
				t.Fatalf("prepare failed: %v", bifrostErr.Error)
			}
			if len(prepared.Params.Tools) != 1 || prepared.Params.Tools[0].Type != tc.wantType {
				t.Fatalf("want one %s tool on the wire, got %+v", tc.wantType, prepared.Params.Tools)
			}
			sent := prepared.Params.Tools[0]
			if sent.ResponsesToolNamespace != nil {
				sent = sent.ResponsesToolNamespace.Tools[0]
			}
			assertKimiToolParamsNormalized(t, params, sent.ResponsesToolFunction.Parameters)
		})
	}
}

// The Chat Completions path reaches kimi-k3 too and must normalize the same way.
func TestHandleProviderRequest_ChatNormalizesToolSchemasForKimi(t *testing.T) {
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	params := kimiRejectedToolParams(t)
	provider := &chatCapturingProvider{stubProvider: stubProvider{key: schemas.Bedrock}}
	msg := &ChannelMessage{
		Context: ctx,
		BifrostRequest: schemas.BifrostRequest{
			RequestType: schemas.ChatCompletionRequest,
			ChatRequest: &schemas.BifrostChatRequest{
				Provider: schemas.Bedrock,
				Model:    "us.moonshotai.kimi-k3",
				Params: &schemas.ChatParameters{Tools: []schemas.ChatTool{{
					Type:     schemas.ChatToolTypeFunction,
					Function: &schemas.ChatToolFunction{Name: "send_message", Parameters: params},
				}}},
			},
		},
	}
	if _, bifrostErr := (&Bifrost{}).handleProviderRequest(provider, &schemas.ProviderConfig{}, msg, schemas.Key{}, nil); bifrostErr != nil {
		t.Fatalf("dispatch failed: %v", bifrostErr.Error)
	}
	if provider.got == nil {
		t.Fatal("the provider never received the request")
	}
	assertKimiToolParamsNormalized(t, params, provider.got.Params.Tools[0].Function.Parameters)
}

// A datasheet row decides in either direction: it restricts a model the fallback leaves
// alone, and lifts a restriction the fallback would apply. A model with neither row nor
// fallback gets the zero policy, which skips the walk.
func TestToolSchemaPolicy_DatasheetRowWins(t *testing.T) {
	schemas.SetCapabilityResolver(func(_ schemas.ModelProvider, model string) *schemas.ModelCapabilities {
		switch model {
		case "xai.grok-4.7":
			return &schemas.ModelCapabilities{SupportsRegexLookaround: new(false), SupportedSchemaFormats: []string{"date-time"}}
		case "us.moonshotai.kimi-k3":
			return &schemas.ModelCapabilities{SupportsRegexLookaround: new(true), SupportsRegexNULEscape: new(true), SupportedSchemaFormats: []string{"byte"}}
		}
		return nil
	})
	t.Cleanup(func() { schemas.SetCapabilityResolver(nil) })

	grok := toolSchemaPolicy(schemas.ResolveModelCaps(schemas.Bedrock, "xai.grok-4.7"))
	if !grok.StripLookaround || grok.NormalizeNULEscape || !slices.Equal(grok.StringFormats, []string{"date-time"}) {
		t.Fatalf("grok row not applied: %+v", grok)
	}
	kimi := toolSchemaPolicy(schemas.ResolveModelCaps(schemas.Bedrock, "us.moonshotai.kimi-k3"))
	if kimi.StripLookaround || kimi.NormalizeNULEscape || !slices.Equal(kimi.StringFormats, []string{"byte"}) {
		t.Fatalf("kimi row did not override the fallback: %+v", kimi)
	}
	if claude := toolSchemaPolicy(schemas.ResolveModelCaps(schemas.Bedrock, "global.anthropic.claude-sonnet-5")); !claude.IsZero() {
		t.Fatalf("a model with no row and no fallback must get the zero policy: %+v", claude)
	}

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	req := &schemas.BifrostChatRequest{
		Provider: schemas.Bedrock,
		Model:    "global.anthropic.claude-sonnet-5",
		Params: &schemas.ChatParameters{Tools: []schemas.ChatTool{{
			Type:     schemas.ChatToolTypeFunction,
			Function: &schemas.ChatToolFunction{Name: "send_message", Parameters: kimiRejectedToolParams(t)},
		}}},
	}
	if out := prepareChatRequest(ctx, nil, schemas.Bedrock, req); out != req {
		t.Fatal("a chat request for an unrestricted model must be returned as-is")
	}
}

// chatCapturingProvider records the Chat request dispatch hands the provider.
type chatCapturingProvider struct {
	stubProvider
	got *schemas.BifrostChatRequest
}

func (p *chatCapturingProvider) ChatCompletion(_ *schemas.BifrostContext, _ schemas.Key, req *schemas.BifrostChatRequest) (*schemas.BifrostChatResponse, *schemas.BifrostError) {
	p.got = req
	return &schemas.BifrostChatResponse{}, nil
}

// TestSetFallbackPinnedAPIKeyID_SurvivesBlockedWrites covers the streaming race, where a prior attempt's async post-hooks hold blockRestrictedWrites.
func TestSetFallbackPinnedAPIKeyID_SurvivesBlockedWrites(t *testing.T) {
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	ctx.BlockRestrictedWrites()
	defer ctx.UnblockRestrictedWrites()

	ctx.SetValue(schemas.BifrostContextKeyAPIKeyID, "dropped")
	if pin, _ := ctx.Value(schemas.BifrostContextKeyAPIKeyID).(string); pin != "" {
		t.Fatalf("SetValue on a reserved key should have been dropped, got %q", pin)
	}

	ctx.SetFallbackPinnedAPIKeyID("fallback-key")
	if pin, _ := ctx.Value(schemas.BifrostContextKeyAPIKeyID).(string); pin != "fallback-key" {
		t.Fatalf("fallback pin did not land: got %q", pin)
	}
}

// TestClearCtxForFallback_ClearsPreviousFallbackPin keeps one fallback's pinned key from leaking into the next attempt.
func TestClearCtxForFallback_ClearsPreviousFallbackPin(t *testing.T) {
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	ctx.SetFallbackPinnedAPIKeyID("fallback-1-key")

	clearCtxForFallback(ctx)

	if pin, ok := ctx.Value(schemas.BifrostContextKeyAPIKeyID).(string); ok && pin != "" {
		t.Fatalf("fallback pin survived clearCtxForFallback: %q", pin)
	}
}

// TestStreamFallbackUsesPinnedKey proves the pin, not the weighted selector, picks which credential goes upstream (the unpinned key carries all the weight).
func TestStreamFallbackUsesPinnedKey(t *testing.T) {
	primary := httptest.NewServer(sseHandler(`{"error":{"message":"rate limited","type":"rate_limit_error"}}`))
	defer primary.Close()

	var gotAPIKey atomic.Value
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAPIKey.Store(r.Header.Get("x-api-key"))
		anthropicMessagesHandler()(w, r)
	}))
	defer fallback.Close()

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 1, primary.URL)
	account.AddProviderWithBaseURL(schemas.Anthropic, 1, 1, fallback.URL)
	account.configs[schemas.OpenAI].NetworkConfig.MaxRetries = 0
	account.configs[schemas.Anthropic].NetworkConfig.MaxRetries = 0
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
		{ID: "primary-key", Value: *schemas.NewSecretVar("sk-primary"), Models: schemas.WhiteList{"*"}, Weight: 100},
	})
	account.SetKeysForProvider(schemas.Anthropic, []schemas.Key{
		{ID: "unpinned-key", Value: *schemas.NewSecretVar("sk-unpinned"), Models: schemas.WhiteList{"*"}, Weight: 100},
		{ID: "pinned-key", Value: *schemas.NewSecretVar("sk-pinned"), Models: schemas.WhiteList{"*"}, Weight: 0},
	})
	client := newStreamTestClient(t, account)

	ctx := schemas.NewBifrostContext(context.Background(), time.Now().Add(30*time.Second))
	stream, bifrostErr := client.ChatCompletionStreamRequest(ctx, &schemas.BifrostChatRequest{
		Provider: schemas.OpenAI,
		Model:    "gpt-4o-mini",
		Input: []schemas.ChatMessage{
			{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("hi")}},
		},
		Fallbacks: []schemas.Fallback{{
			Provider: schemas.Anthropic,
			Model:    "claude-3-5-haiku-20241022",
			KeyID:    "pinned-key",
		}},
	})
	if bifrostErr != nil {
		t.Fatalf("pinned fallback stream failed: %s", bifrostErr.Error.Message)
	}
	if _, errs := drainChatStream(stream); len(errs) > 0 {
		t.Fatalf("pinned fallback stream emitted error chunks: %v", errs)
	}

	if got, _ := gotAPIKey.Load().(string); got != "sk-pinned" {
		t.Fatalf("fallback used api key %q, want %q", got, "sk-pinned")
	}
}

// TestFallbackWithUnknownPinnedKeyIsSkipped covers a pin that names no key in the provider's pool: the attempt is skipped, not load-balanced.
func TestFallbackWithUnknownPinnedKeyIsSkipped(t *testing.T) {
	primary := httptest.NewServer(sseHandler(`{"error":{"message":"rate limited","type":"rate_limit_error"}}`))
	defer primary.Close()

	var hits atomic.Int32
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		anthropicMessagesHandler()(w, r)
	}))
	defer fallback.Close()

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 1, primary.URL)
	account.AddProviderWithBaseURL(schemas.Anthropic, 1, 1, fallback.URL)
	account.configs[schemas.OpenAI].NetworkConfig.MaxRetries = 0
	account.configs[schemas.Anthropic].NetworkConfig.MaxRetries = 0
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
		{ID: "primary-key", Value: *schemas.NewSecretVar("sk-primary"), Models: schemas.WhiteList{"*"}, Weight: 100},
	})
	account.SetKeysForProvider(schemas.Anthropic, []schemas.Key{
		{ID: "anthropic-key", Value: *schemas.NewSecretVar("sk-anthropic"), Models: schemas.WhiteList{"*"}, Weight: 100},
	})
	client := newStreamTestClient(t, account)

	ctx := schemas.NewBifrostContext(context.Background(), time.Now().Add(30*time.Second))
	stream, bifrostErr := client.ChatCompletionStreamRequest(ctx, &schemas.BifrostChatRequest{
		Provider: schemas.OpenAI,
		Model:    "gpt-4o-mini",
		Input: []schemas.ChatMessage{
			{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("hi")}},
		},
		Fallbacks: []schemas.Fallback{
			{Provider: schemas.Anthropic, Model: "claude-3-5-haiku-20241022", KeyID: "not-in-this-pool"},
			{Provider: schemas.Anthropic, Model: "claude-3-5-haiku-20241022"},
		},
	})
	if bifrostErr != nil {
		t.Fatalf("chain did not recover after the mis-pinned fallback: %s", bifrostErr.Error.Message)
	}
	if _, errs := drainChatStream(stream); len(errs) > 0 {
		t.Fatalf("stream emitted error chunks: %v", errs)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("fallback server hits = %d, want 1 (the mis-pinned attempt must not reach upstream)", got)
	}
}

// TestFallbackUsesPinnedKey is the non-streaming twin of TestStreamFallbackUsesPinnedKey; the two orchestrator loops are independent copies.
func TestFallbackUsesPinnedKey(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"rate limited","type":"rate_limit_error"}}`)
	}))
	defer primary.Close()

	var gotAPIKey atomic.Value
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAPIKey.Store(r.Header.Get("x-api-key"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-3-5-haiku-20241022",`+
			`"content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn",`+
			`"usage":{"input_tokens":10,"output_tokens":2}}`)
	}))
	defer fallback.Close()

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 1, primary.URL)
	account.AddProviderWithBaseURL(schemas.Anthropic, 1, 1, fallback.URL)
	account.configs[schemas.OpenAI].NetworkConfig.MaxRetries = 0
	account.configs[schemas.Anthropic].NetworkConfig.MaxRetries = 0
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
		{ID: "primary-key", Value: *schemas.NewSecretVar("sk-primary"), Models: schemas.WhiteList{"*"}, Weight: 100},
	})
	account.SetKeysForProvider(schemas.Anthropic, []schemas.Key{
		{ID: "unpinned-key", Value: *schemas.NewSecretVar("sk-unpinned"), Models: schemas.WhiteList{"*"}, Weight: 100},
		{ID: "pinned-key", Value: *schemas.NewSecretVar("sk-pinned"), Models: schemas.WhiteList{"*"}, Weight: 0},
	})
	client := newStreamTestClient(t, account)

	ctx := schemas.NewBifrostContext(context.Background(), time.Now().Add(30*time.Second))
	_, bifrostErr := client.ChatCompletionRequest(ctx, &schemas.BifrostChatRequest{
		Provider: schemas.OpenAI,
		Model:    "gpt-4o-mini",
		Input: []schemas.ChatMessage{
			{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("hi")}},
		},
		Fallbacks: []schemas.Fallback{{
			Provider: schemas.Anthropic,
			Model:    "claude-3-5-haiku-20241022",
			KeyID:    "pinned-key",
		}},
	})
	if bifrostErr != nil {
		t.Fatalf("pinned fallback failed: %s", bifrostErr.Error.Message)
	}

	if got, _ := gotAPIKey.Load().(string); got != "sk-pinned" {
		t.Fatalf("fallback used api key %q, want %q", got, "sk-pinned")
	}
}

// openAICompatFallbackServer answers chat completions in OpenAI shape, JSON or SSE, and records the
// bearer token of every request so a test can tell which provider key served each attempt.
func openAICompatFallbackServer(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	stream := sseHandler(`{"id":"chatcmpl-fb","object":"chat.completion.chunk","created":1,"model":"fb-model","choices":[{"index":0,"delta":{"role":"assistant","content":"hello"},"finish_reason":null}]}`,
		`{"id":"chatcmpl-fb","object":"chat.completion.chunk","created":1,"model":"fb-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		mu.Unlock()
		if strings.Contains(string(body), `"stream":true`) {
			stream(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-fb","object":"chat.completion","created":1,"model":"fb-model",`+
			`"choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],`+
			`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	t.Cleanup(server.Close)
	return server, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// failingAnthropicPrimary always answers 429 so every request moves on to its fallbacks.
func failingAnthropicPrimary(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"type":"error","error":{"type":"rate_limit_error","message":"rate limited"}}`)
	}))
	t.Cleanup(server.Close)
	return server
}

// addFallbackProvider registers a standard OpenAI provider or a custom OpenAI-compatible one at
// baseURL, with an unpinned key that normal selection always picks and a zero-weight pinned key
// that only a pin can reach.
func addFallbackProvider(account *MockAccount, provider schemas.ModelProvider, custom bool, baseURL string) {
	account.AddProviderWithBaseURL(provider, 1, 1, baseURL)
	account.configs[provider].NetworkConfig.MaxRetries = 0
	if custom {
		account.SetCustomProviderConfig(provider, &schemas.CustomProviderConfig{BaseProviderType: schemas.OpenAI})
	}
	account.SetKeysForProvider(provider, []schemas.Key{
		{ID: "unpinned-key", Value: *schemas.NewSecretVar("sk-unpinned"), Models: schemas.WhiteList{"*"}, Weight: 100},
		{ID: "pinned-key", Value: *schemas.NewSecretVar("sk-pinned"), Models: schemas.WhiteList{"*"}, Weight: 0},
	})
}

// runFallbackChat sends one chat request, JSON or streaming, and fails the test if it does not
// succeed end to end.
func runFallbackChat(t *testing.T, client *Bifrost, stream bool, primary schemas.ModelProvider, fallbacks []schemas.Fallback) {
	t.Helper()
	ctx := schemas.NewBifrostContext(context.Background(), time.Now().Add(30*time.Second))
	req := &schemas.BifrostChatRequest{
		Provider: primary,
		Model:    "claude-3-5-haiku-20241022",
		Input: []schemas.ChatMessage{
			{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("hi")}},
		},
		Fallbacks: fallbacks,
	}
	if !stream {
		if _, bifrostErr := client.ChatCompletionRequest(ctx, req); bifrostErr != nil {
			t.Fatalf("request failed: %s", bifrostErr.Error.Message)
		}
		return
	}
	ch, bifrostErr := client.ChatCompletionStreamRequest(ctx, req)
	if bifrostErr != nil {
		t.Fatalf("stream failed: %s", bifrostErr.Error.Message)
	}
	if _, errs := drainChatStream(ch); len(errs) > 0 {
		t.Fatalf("stream emitted error chunks: %v", errs)
	}
}

// TestFallbackKeyPinMatrix covers a routing fallback's key pin on both orchestrator loops, for a
// standard provider and a custom OpenAI-compatible one: a pin reaches its key, an unpinned
// fallback keeps normal selection, and a pin to a key the provider does not have skips only that
// attempt.
func TestFallbackKeyPinMatrix(t *testing.T) {
	providers := []struct {
		name     string
		provider schemas.ModelProvider
		custom   bool
	}{
		{name: "standard", provider: schemas.OpenAI},
		{name: "custom", provider: schemas.ModelProvider("custom-fallback-pin"), custom: true},
	}
	scenarios := []struct {
		name      string
		fallbacks func(p schemas.ModelProvider) []schemas.Fallback
		wantKeys  []string // bearer tokens the fallback upstream must see, in order
	}{
		{
			name: "pinned",
			fallbacks: func(p schemas.ModelProvider) []schemas.Fallback {
				return []schemas.Fallback{{Provider: p, Model: "fb-model", KeyID: "pinned-key"}}
			},
			wantKeys: []string{"sk-pinned"},
		},
		{
			name: "unpinned",
			fallbacks: func(p schemas.ModelProvider) []schemas.Fallback {
				return []schemas.Fallback{{Provider: p, Model: "fb-model"}}
			},
			wantKeys: []string{"sk-unpinned"},
		},
		{
			name: "pin to a missing key is skipped, next fallback serves",
			fallbacks: func(p schemas.ModelProvider) []schemas.Fallback {
				return []schemas.Fallback{{Provider: p, Model: "fb-model", KeyID: "not-in-this-pool"}, {Provider: p, Model: "fb-model"}}
			},
			wantKeys: []string{"sk-unpinned"},
		},
		{
			name: "pin does not leak into the next fallback",
			fallbacks: func(p schemas.ModelProvider) []schemas.Fallback {
				// The first attempt's model is refused by both keys, so it fails before upstream and
				// the second, unpinned attempt must not inherit the first attempt's pin.
				return []schemas.Fallback{{Provider: p, Model: "blocked-model", KeyID: "pinned-key"}, {Provider: p, Model: "fb-model"}}
			},
			wantKeys: []string{"sk-unpinned"},
		},
	}
	for _, prov := range providers {
		for _, sc := range scenarios {
			for _, stream := range []bool{false, true} {
				name := fmt.Sprintf("%s/%s/stream=%t", prov.name, sc.name, stream)
				t.Run(name, func(t *testing.T) {
					primary := failingAnthropicPrimary(t)
					fallback, seen := openAICompatFallbackServer(t)

					account := NewMockAccount()
					account.AddProviderWithBaseURL(schemas.Anthropic, 1, 1, primary.URL)
					account.configs[schemas.Anthropic].NetworkConfig.MaxRetries = 0
					account.SetKeysForProvider(schemas.Anthropic, []schemas.Key{
						{ID: "primary-key", Value: *schemas.NewSecretVar("sk-primary"), Models: schemas.WhiteList{"*"}, Weight: 100},
					})
					addFallbackProvider(account, prov.provider, prov.custom, fallback.URL)
					keys := account.keys[prov.provider]
					for i := range keys {
						keys[i].BlacklistedModels = schemas.BlackList{"blocked-model"}
					}
					client := newStreamTestClient(t, account)

					runFallbackChat(t, client, stream, schemas.Anthropic, sc.fallbacks(prov.provider))
					if got := seen(); !reflect.DeepEqual(got, sc.wantKeys) {
						t.Fatalf("fallback upstream saw keys %v, want %v", got, sc.wantKeys)
					}
				})
			}
		}
	}
}

// allowedKeysAccount mirrors the transport account: it offers only the keys a virtual key allows,
// read from the per-attempt governance context value.
type allowedKeysAccount struct {
	*MockAccount
}

func (a *allowedKeysAccount) GetKeysForProvider(ctx context.Context, provider schemas.ModelProvider) ([]schemas.Key, error) {
	keys, err := a.MockAccount.GetKeysForProvider(ctx, provider)
	if err != nil {
		return nil, err
	}
	allowed, ok := ctx.Value(schemas.BifrostContextKeyGovernanceIncludeOnlyKeys).([]string)
	if !ok {
		return keys, nil
	}
	filtered := make([]schemas.Key, 0, len(keys))
	for _, key := range keys {
		if slices.Contains(allowed, key.ID) {
			filtered = append(filtered, key)
		}
	}
	return filtered, nil
}

// allowedKeysPlugin stands in for governance, which publishes a virtual key's allowed keys in
// PreLLMHook on every attempt, after core has cleared the previous attempt's value.
type allowedKeysPlugin struct {
	allowed map[schemas.ModelProvider][]string
}

func (p *allowedKeysPlugin) GetName() string { return "allowed-keys" }
func (p *allowedKeysPlugin) Cleanup() error  { return nil }
func (p *allowedKeysPlugin) PreRequestHook(*schemas.BifrostContext, *schemas.BifrostRequest) error {
	return nil
}
func (p *allowedKeysPlugin) PreLLMHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	provider, _, _ := req.GetRequestFields()
	if ids, ok := p.allowed[provider]; ok {
		ctx.SetValue(schemas.BifrostContextKeyGovernanceIncludeOnlyKeys, ids)
	}
	return req, nil, nil
}
func (p *allowedKeysPlugin) PostLLMHook(_ *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	return resp, bifrostErr, nil
}

// TestFallbackPinOutsideAllowedKeysIsRefused pins that a routing fallback's key pin cannot reach a
// key the virtual key does not allow: the pinned attempt is skipped without touching upstream and
// the next fallback serves on an allowed key, for standard and custom providers on both loops.
func TestFallbackPinOutsideAllowedKeysIsRefused(t *testing.T) {
	providers := []struct {
		name     string
		provider schemas.ModelProvider
		custom   bool
	}{
		{name: "standard", provider: schemas.OpenAI},
		{name: "custom", provider: schemas.ModelProvider("custom-fallback-allowed"), custom: true},
	}
	for _, prov := range providers {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", prov.name, stream), func(t *testing.T) {
				primary := failingAnthropicPrimary(t)
				fallback, seen := openAICompatFallbackServer(t)

				mock := NewMockAccount()
				mock.AddProviderWithBaseURL(schemas.Anthropic, 1, 1, primary.URL)
				mock.configs[schemas.Anthropic].NetworkConfig.MaxRetries = 0
				mock.SetKeysForProvider(schemas.Anthropic, []schemas.Key{
					{ID: "primary-key", Value: *schemas.NewSecretVar("sk-primary"), Models: schemas.WhiteList{"*"}, Weight: 100},
				})
				addFallbackProvider(mock, prov.provider, prov.custom, fallback.URL)

				client, err := Init(context.Background(), schemas.BifrostConfig{
					Account:    &allowedKeysAccount{MockAccount: mock},
					Logger:     NewDefaultLogger(schemas.LogLevelError),
					LLMPlugins: []schemas.LLMPlugin{&allowedKeysPlugin{allowed: map[schemas.ModelProvider][]string{prov.provider: {"unpinned-key"}}}},
				})
				if err != nil {
					t.Fatalf("failed to initialize bifrost: %v", err)
				}
				t.Cleanup(client.Shutdown)

				runFallbackChat(t, client, stream, schemas.Anthropic, []schemas.Fallback{
					{Provider: prov.provider, Model: "fb-model", KeyID: "pinned-key"},
					{Provider: prov.provider, Model: "fb-model"},
				})
				if got := seen(); !reflect.DeepEqual(got, []string{"sk-unpinned"}) {
					t.Fatalf("fallback upstream saw keys %v, want only the allowed key [sk-unpinned]", got)
				}
			})
		}
	}
}

// TestSDKFidelityDecisionRequestNullStateReachesProvider pins #7599 at the core
// entrypoint: a decision request whose state is null (an SDK-valid EntryType)
// must be dispatched to the provider as {"state": null} instead of being
// rejected before dispatch.
func TestSDKFidelityDecisionRequestNullStateReachesProvider(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		mu.Unlock()
		if r.URL.Path != "/v1/systemone" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"model":"jev-1.13.0","answers":{"q":{"type":"noul","noul":0.25}},"usage":{"input_tokens":3,"output_tokens":0}}`))
	}))
	defer server.Close()

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.Typesafe, 1, 1, server.URL)
	account.SetKeysForProvider(schemas.Typesafe, []schemas.Key{{
		ID:     "test-key-typesafe",
		Value:  *schemas.NewSecretVar("sk-test-typesafe"),
		Models: schemas.WhiteList{"*"},
		Weight: 100,
	}})

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	client, err := Init(ctx, schemas.BifrostConfig{
		Account: account,
		Logger:  NewDefaultLogger(schemas.LogLevelError),
	})
	if err != nil {
		t.Fatalf("Error initializing Bifrost: %v", err)
	}
	defer client.Shutdown()

	resp, bifrostErr := client.DecisionRequest(ctx, &schemas.BifrostDecisionRequest{
		Provider: schemas.Typesafe,
		Model:    "jev-1.13.0",
		Questions: []schemas.DecisionQuestion{
			{Type: schemas.DecisionTypePredicate, Name: schemas.Ptr("q"), Instructions: schemas.NewDecisionText("Evaluate this state.")},
		},
	})
	if bifrostErr != nil {
		t.Fatalf("null state must reach the provider, got error: %v", bifrostErr)
	}
	if resp == nil || len(resp.Answers) != 1 || resp.Answers[0].Probability == nil || *resp.Answers[0].Probability != 0.25 {
		t.Fatalf("unexpected response: %+v", resp)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 || !strings.Contains(bodies[0], `"state":null`) {
		t.Errorf("provider must receive state null, got bodies %v", bodies)
	}
}

// providerError builds the error a provider parser would hand the retry loop: a status,
// the provider's type and code, and its message.
func providerError(status int, errType, code, message string) *schemas.BifrostError {
	err := &schemas.BifrostError{
		IsBifrostError: false,
		StatusCode:     Ptr(status),
		Error:          &schemas.ErrorField{Message: message},
	}
	if errType != "" {
		err.Error.Type = Ptr(errType)
	}
	if code != "" {
		err.Error.Code = Ptr(code)
	}
	return err
}

// poolKeyProvider behaves like the rotating closure in selectKeyFromProviderForModelWithPool:
// first key that is neither dead nor used, then a fresh round over the non-dead keys, then
// errAllKeysDead.
func poolKeyProvider(keys []schemas.Key) func(usedKeyIDs, deadKeyIDs map[string]bool) (schemas.Key, error) {
	return func(usedKeyIDs, deadKeyIDs map[string]bool) (schemas.Key, error) {
		for _, k := range keys {
			if !deadKeyIDs[k.ID] && !usedKeyIDs[k.ID] {
				return k, nil
			}
		}
		for _, k := range keys {
			if !deadKeyIDs[k.ID] {
				for id := range usedKeyIDs {
					delete(usedKeyIDs, id)
				}
				return k, nil
			}
		}
		return schemas.Key{}, errAllKeysDead
	}
}

func rotationTestContext() *schemas.BifrostContext {
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	ctx.SetValue(schemas.BifrostContextKeyTracer, &schemas.NoOpTracer{})
	return ctx
}

func attemptTrail(t *testing.T, ctx *schemas.BifrostContext, want int) []schemas.KeyAttemptRecord {
	t.Helper()
	trail, _ := ctx.Value(schemas.BifrostContextKeyAttemptTrail).([]schemas.KeyAttemptRecord)
	if len(trail) != want {
		t.Fatalf("attempt trail has %d record(s), want %d: %+v", len(trail), want, trail)
	}
	return trail
}

var (
	rotationKeyA = schemas.Key{ID: "key-a", Name: "Key A"}
	rotationKeyB = schemas.Key{ID: "key-b", Name: "Key B"}
)

// A rejected credential is walked past even at the default max_retries of 0: the failed
// attempt is granted back because the key left the pool, and the next key serves.
func TestExecuteRequestWithRetries_PermanentPerKeyFailureRotatesAtZeroRetries(t *testing.T) {
	ctx := rotationTestContext()
	var served []string
	handler := func(k schemas.Key) (string, *schemas.BifrostError) {
		served = append(served, k.ID)
		if k.ID == rotationKeyA.ID {
			return "", providerError(401, "invalid_request_error", "invalid_api_key", "Incorrect API key provided")
		}
		return "ok", nil
	}

	result, err := executeRequestWithRetries(ctx, createTestConfig(0, 0, 0), handler,
		poolKeyProvider([]schemas.Key{rotationKeyA, rotationKeyB}),
		schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
	if err != nil {
		t.Fatalf("expected the second key to serve, got %v", err)
	}
	if result != "ok" || len(served) != 2 || served[0] != rotationKeyA.ID || served[1] != rotationKeyB.ID {
		t.Fatalf("served %v, want key-a then key-b", served)
	}
	trail := attemptTrail(t, ctx, 2)
	first := trail[0]
	if first.FailureClass != schemas.FailureClassCredential || first.StatusCode == nil || *first.StatusCode != 401 {
		t.Errorf("first attempt class=%q status=%v, want credential 401", first.FailureClass, first.StatusCode)
	}
	if first.FailReason == nil || *first.FailReason != "authentication_error" || !first.TriggeredRotation {
		t.Errorf("first attempt fail_reason=%v triggered_rotation=%v, want authentication_error and true", first.FailReason, first.TriggeredRotation)
	}
	if trail[1].FailReason != nil || trail[1].FailureClass != "" || trail[1].StatusCode != nil {
		t.Errorf("successful attempt carries failure data: %+v", trail[1])
	}
}

// A model the first key cannot reach is tried on the next key, and when no key serves it
// the caller gets the provider's own 404, not a credentials error.
func TestExecuteRequestWithRetries_ModelNotFoundRotatesAndKeepsUpstreamError(t *testing.T) {
	for _, maxRetries := range []int{0, 3} {
		ctx := rotationTestContext()
		calls := 0
		handler := func(k schemas.Key) (string, *schemas.BifrostError) {
			calls++
			return "", providerError(404, "invalid_request_error", "model_not_found", "The model `gpt-4o` does not exist or you do not have access to it.")
		}

		_, err := executeRequestWithRetries(ctx, createTestConfig(maxRetries, 0, 0), handler,
			poolKeyProvider([]schemas.Key{rotationKeyA, rotationKeyB}),
			schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
		if err == nil || err.StatusCode == nil || *err.StatusCode != 404 || err.Error == nil || err.Error.Code == nil || *err.Error.Code != "model_not_found" {
			t.Fatalf("max_retries=%d: want the upstream 404 model_not_found back, got %v", maxRetries, err)
		}
		if calls != 2 {
			t.Errorf("max_retries=%d: %d upstream calls, want one per key", maxRetries, calls)
		}
		trail := attemptTrail(t, ctx, 2)
		for i, record := range trail {
			if record.FailureClass != schemas.FailureClassModelAccess || record.FailReason == nil || *record.FailReason != "model_access_error" {
				t.Errorf("max_retries=%d attempt %d: class=%q fail_reason=%v, want model_access / model_access_error", maxRetries, i, record.FailureClass, record.FailReason)
			}
		}
		if !trail[0].TriggeredRotation || trail[1].TriggeredRotation {
			t.Errorf("max_retries=%d: triggered_rotation = %v,%v, want true,false", maxRetries, trail[0].TriggeredRotation, trail[1].TriggeredRotation)
		}
	}
}

// When the pool holds both a rejected credential and a key that cannot reach the model,
// the model error is what comes back, whichever key died last: it is the fact the caller
// can act on, and the raw 401 is exactly what the 502 collapse exists to hide.
func TestExecuteRequestWithRetries_MixedExhaustionReturnsModelError(t *testing.T) {
	for _, order := range [][]schemas.Key{{rotationKeyA, rotationKeyB}, {rotationKeyB, rotationKeyA}} {
		ctx := rotationTestContext()
		handler := func(k schemas.Key) (string, *schemas.BifrostError) {
			if k.ID == rotationKeyA.ID {
				return "", providerError(401, "invalid_request_error", "invalid_api_key", "Incorrect API key provided")
			}
			return "", providerError(404, "invalid_request_error", "model_not_found", "The model `gpt-4o` does not exist or you do not have access to it.")
		}
		_, err := executeRequestWithRetries(ctx, createTestConfig(3, 0, 0), handler, poolKeyProvider(order),
			schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
		if err == nil || err.StatusCode == nil || *err.StatusCode != 404 {
			t.Fatalf("order %s then %s: want the 404 model_not_found back, got %v", order[0].ID, order[1].ID, err)
		}
	}
}

// A model error stays a model error when the pool filter suppresses the other keys: the
// caller gets the provider's 404, not a 503 about suppressed keys.
func TestExecuteRequestWithRetries_FilteredPoolKeepsModelError(t *testing.T) {
	ctx := rotationTestContext()
	handler := func(k schemas.Key) (string, *schemas.BifrostError) {
		return "", providerError(404, "invalid_request_error", "model_not_found", "The model `gpt-4o` does not exist or you do not have access to it.")
	}
	keyProvider := func(_, deadKeyIDs map[string]bool) (schemas.Key, error) {
		if deadKeyIDs[rotationKeyA.ID] {
			return schemas.Key{}, errAllKeysFiltered
		}
		return rotationKeyA, nil
	}
	_, err := executeRequestWithRetries(ctx, createTestConfig(2, 0, 0), handler, keyProvider,
		schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
	if err == nil || err.StatusCode == nil || *err.StatusCode != 404 {
		t.Fatalf("want the 404 back, got %v", err)
	}
}

// A keyless provider keeps the same-key retries a 401 has always earned under max_retries,
// and gets none for a model error, which it never did.
func TestExecuteRequestWithRetries_KeylessRetriesAsBefore(t *testing.T) {
	cases := []struct {
		name  string
		err   *schemas.BifrostError
		calls int
	}{
		{"401 is retried within the budget", providerError(401, "invalid_request_error", "invalid_api_key", "Incorrect API key provided"), 3},
		{"429 quota is retried within the budget", providerError(429, "insufficient_quota", "insufficient_quota", "You exceeded your current quota, please check your plan and billing details."), 3},
		{"404 model_not_found is not retried", providerError(404, "invalid_request_error", "model_not_found", "The model `x` does not exist or you do not have access to it."), 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := rotationTestContext()
			calls := 0
			handler := func(k schemas.Key) (string, *schemas.BifrostError) {
				calls++
				return "", tc.err
			}
			_, _ = executeRequestWithRetries(ctx, createTestConfig(2, 0, 0), handler, nil,
				schemas.ChatCompletionRequest, schemas.OpenAI, "x", nil, NewDefaultLogger(schemas.LogLevelError))
			if calls != tc.calls {
				t.Errorf("%d upstream calls, want %d", calls, tc.calls)
			}
		})
	}
}

// A pool filter that admits only the dead key leaves nothing to walk to. On a granted
// attempt that is the same as the pool running out: the upstream error comes back, not a
// 503 blaming the filter.
func TestExecuteRequestWithRetries_FilteredPoolOnGrantedAttemptKeepsUpstreamError(t *testing.T) {
	ctx := rotationTestContext()
	calls := 0
	handler := func(k schemas.Key) (string, *schemas.BifrostError) {
		calls++
		return "", providerError(401, "invalid_request_error", "invalid_api_key", "Incorrect API key provided")
	}
	keyProvider := func(_, deadKeyIDs map[string]bool) (schemas.Key, error) {
		if deadKeyIDs[rotationKeyA.ID] {
			return schemas.Key{}, errAllKeysFiltered
		}
		return rotationKeyA, nil
	}
	_, err := executeRequestWithRetries(ctx, createTestConfig(0, 0, 0), handler, keyProvider,
		schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
	if err == nil || err.StatusCode == nil || *err.StatusCode != 401 {
		t.Fatalf("want the raw 401 back, got %v", err)
	}
	if calls != 1 {
		t.Errorf("%d upstream calls, want 1", calls)
	}
}

// A selector that ignores the exclusion and hands back a dead key cannot extend the loop:
// the walk is granted once per key, so the request ends within the pool size.
func TestExecuteRequestWithRetries_DeadKeyRepickedDoesNotExtendLoop(t *testing.T) {
	ctx := rotationTestContext()
	calls := 0
	handler := func(k schemas.Key) (string, *schemas.BifrostError) {
		calls++
		return "", providerError(401, "invalid_request_error", "invalid_api_key", "Incorrect API key provided")
	}
	stubborn := func(_, _ map[string]bool) (schemas.Key, error) { return rotationKeyA, nil }
	_, err := executeRequestWithRetries(ctx, createTestConfig(0, 0, 0), handler, stubborn,
		schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
	if err == nil || err.StatusCode == nil || *err.StatusCode != 401 {
		t.Fatalf("want the raw 401 back, got %v", err)
	}
	if calls != 2 {
		t.Errorf("%d upstream calls, want 2: one grant for the one key, then the budget is spent", calls)
	}
}

// Within the configured budget, a pool in which every credential was rejected still
// collapses into 502 upstream_credentials_exhausted, so the caller does not mistake the
// upstream 401 for a problem with its own Bifrost key.
func TestExecuteRequestWithRetries_AllCredentialsDeadWithinBudgetIs502(t *testing.T) {
	ctx := rotationTestContext()
	handler := func(k schemas.Key) (string, *schemas.BifrostError) {
		return "", providerError(401, "invalid_request_error", "invalid_api_key", "Incorrect API key provided")
	}

	_, err := executeRequestWithRetries(ctx, createTestConfig(3, 0, 0), handler,
		poolKeyProvider([]schemas.Key{rotationKeyA, rotationKeyB}),
		schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
	if err == nil || err.StatusCode == nil || *err.StatusCode != 502 || err.ExtraFields.ErrorType != schemas.ErrorTypeProviderCredentialsExhausted {
		t.Fatalf("want 502 upstream_credentials_exhausted, got %v", err)
	}
	attemptTrail(t, ctx, 2)
}

// Beyond the configured budget the granted attempts only exist to reach another key; when
// none is left, the last upstream error stands. A single key at max_retries 0 therefore
// keeps returning its raw 401, as it always has.
func TestExecuteRequestWithRetries_PermanentFailureBeyondBudgetKeepsUpstreamError(t *testing.T) {
	t.Run("two keys, both rejected", func(t *testing.T) {
		ctx := rotationTestContext()
		calls := 0
		handler := func(k schemas.Key) (string, *schemas.BifrostError) {
			calls++
			return "", providerError(401, "invalid_request_error", "invalid_api_key", "Incorrect API key provided for "+k.ID)
		}
		_, err := executeRequestWithRetries(ctx, createTestConfig(0, 0, 0), handler,
			poolKeyProvider([]schemas.Key{rotationKeyA, rotationKeyB}),
			schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
		if err == nil || err.StatusCode == nil || *err.StatusCode != 401 || err.Error == nil || err.Error.Message != "Incorrect API key provided for key-b" {
			t.Fatalf("want the second key's raw 401 back, got %v", err)
		}
		if calls != 2 {
			t.Errorf("%d upstream calls, want 2", calls)
		}
		if retries, _ := ctx.Value(schemas.BifrostContextKeyNumberOfRetries).(int); retries != 1 {
			t.Errorf("number_of_retries = %d, want 1: one retry ran, the key selection that found nothing left is not a retry", retries)
		}
	})
	t.Run("fixed key", func(t *testing.T) {
		ctx := rotationTestContext()
		calls := 0
		handler := func(k schemas.Key) (string, *schemas.BifrostError) {
			calls++
			return "", providerError(401, "invalid_request_error", "invalid_api_key", "Incorrect API key provided")
		}
		fixed := func(_, deadKeyIDs map[string]bool) (schemas.Key, error) {
			if deadKeyIDs[rotationKeyA.ID] {
				return schemas.Key{}, errAllKeysDead
			}
			return rotationKeyA, nil
		}
		_, err := executeRequestWithRetries(ctx, createTestConfig(0, 0, 0), handler, fixed,
			schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
		if err == nil || err.StatusCode == nil || *err.StatusCode != 401 {
			t.Fatalf("want the raw 401 back, got %v", err)
		}
		if calls != 1 {
			t.Errorf("%d upstream calls, want exactly 1: there is no other key to reach", calls)
		}
		trail := attemptTrail(t, ctx, 1)
		if trail[0].TriggeredRotation {
			t.Errorf("a fixed key cannot rotate, yet triggered_rotation is true")
		}
		if retries, _ := ctx.Value(schemas.BifrostContextKeyNumberOfRetries).(int); retries != 0 {
			t.Errorf("number_of_retries = %d, want 0: no retry ran", retries)
		}
	})
}

// OpenAI reports an exhausted balance as a 429 with code insufficient_quota. That is a
// billing fact about the account, not a rate limit: the key is dead for the request, the
// next key is tried without backoff, and the trail says billing, not rate limit.
func TestExecuteRequestWithRetries_InsufficientQuotaIsPermanent(t *testing.T) {
	ctx := rotationTestContext()
	var sawDead bool
	keyProvider := func(usedKeyIDs, deadKeyIDs map[string]bool) (schemas.Key, error) {
		if deadKeyIDs[rotationKeyA.ID] {
			sawDead = true
			return rotationKeyB, nil
		}
		if usedKeyIDs[rotationKeyA.ID] {
			t.Fatalf("insufficient_quota landed in usedKeyIDs: the key would be retried later in the request")
		}
		return rotationKeyA, nil
	}
	handler := func(k schemas.Key) (string, *schemas.BifrostError) {
		if k.ID == rotationKeyA.ID {
			return "", providerError(429, "insufficient_quota", "insufficient_quota", "You exceeded your current quota, please check your plan and billing details.")
		}
		return "ok", nil
	}

	result, err := executeRequestWithRetries(ctx, createTestConfig(0, 0, 0), handler, keyProvider,
		schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
	if err != nil || result != "ok" || !sawDead {
		t.Fatalf("result=%q err=%v sawDead=%v, want ok on the second key with the first marked dead", result, err, sawDead)
	}
	trail := attemptTrail(t, ctx, 2)
	if trail[0].FailureClass != schemas.FailureClassQuota || trail[0].FailReason == nil || *trail[0].FailReason != "billing_error" {
		t.Errorf("class=%q fail_reason=%v, want quota / billing_error", trail[0].FailureClass, trail[0].FailReason)
	}
}

// A keyless provider has no key to rotate to, so a permanent per-key failure ends the
// request at once instead of repeating the same refused call for the whole budget.
func TestExecuteRequestWithRetries_KeylessProviderDoesNotRetryPermanentFailure(t *testing.T) {
	cases := []struct {
		name   string
		err    *schemas.BifrostError
		status int
	}{
		{"model not found", providerError(404, "invalid_request_error", "model_not_found", "The model `x` does not exist or you do not have access to it."), 404},
		{"region block", providerError(403, "invalid_request_error", "unsupported_country_region_territory", "Country, region, or territory not supported"), 403},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := rotationTestContext()
			calls := 0
			handler := func(k schemas.Key) (string, *schemas.BifrostError) {
				calls++
				return "", tc.err
			}
			_, err := executeRequestWithRetries(ctx, createTestConfig(3, 0, 0), handler, nil,
				schemas.ChatCompletionRequest, schemas.OpenAI, "x", nil, NewDefaultLogger(schemas.LogLevelError))
			if err == nil || err.StatusCode == nil || *err.StatusCode != tc.status {
				t.Fatalf("want the %d back, got %v", tc.status, err)
			}
			if calls != 1 {
				t.Errorf("%d upstream calls, want 1", calls)
			}
		})
	}
}

// A region block can be bound to the key rather than the gateway: Gemini blocks the free
// tier of a project where a billed project is served, and Bedrock checks the account's
// billing address. So the next key is tried, even at max_retries 0, and the trail records
// the rotation.
func TestExecuteRequestWithRetries_RegionBlockWalksPool(t *testing.T) {
	ctx := rotationTestContext()
	var served []string
	handler := func(k schemas.Key) (string, *schemas.BifrostError) {
		served = append(served, k.ID)
		if k.ID == rotationKeyA.ID {
			return "", providerError(400, "FAILED_PRECONDITION", "400", "Gemini API free tier is not available in your country. Please enable billing on your project in Google AI Studio.")
		}
		return "ok", nil
	}
	result, err := executeRequestWithRetries(ctx, createTestConfig(0, 0, 0), handler,
		poolKeyProvider([]schemas.Key{rotationKeyA, rotationKeyB}),
		schemas.ChatCompletionRequest, schemas.Gemini, "gemini-2.5-pro", nil, NewDefaultLogger(schemas.LogLevelError))
	if err != nil {
		t.Fatalf("expected the billed project's key to serve, got %v", err)
	}
	if result != "ok" || len(served) != 2 || served[0] != rotationKeyA.ID || served[1] != rotationKeyB.ID {
		t.Fatalf("served %v, want key-a then key-b", served)
	}
	trail := attemptTrail(t, ctx, 2)
	first := trail[0]
	if first.FailureClass != schemas.FailureClassRegionBlocked || first.StatusCode == nil || *first.StatusCode != 400 {
		t.Errorf("first attempt class=%q status=%v, want region_blocked 400", first.FailureClass, first.StatusCode)
	}
	if first.FailReason == nil || *first.FailReason != "region_blocked_error" || !first.TriggeredRotation {
		t.Errorf("first attempt fail_reason=%v triggered_rotation=%v, want region_blocked_error and true", first.FailReason, first.TriggeredRotation)
	}
	if trail[1].FailReason != nil || trail[1].FailureClass != "" {
		t.Errorf("successful attempt carries failure data: %+v", trail[1])
	}
}

// When every key is blocked, the caller gets the provider's own error, never the 502
// credentials collapse: a block on the gateway's location is the fact they can act on.
// Same answer whether the pool ran out beyond the budget or within it.
func TestExecuteRequestWithRetries_RegionBlockOnEveryKeyReturnsTheProviderError(t *testing.T) {
	for _, maxRetries := range []int{0, 3} {
		t.Run(fmt.Sprintf("max_retries %d", maxRetries), func(t *testing.T) {
			ctx := rotationTestContext()
			calls := 0
			handler := func(k schemas.Key) (string, *schemas.BifrostError) {
				calls++
				return "", providerError(400, "ValidationException", "", "Access to Anthropic models is not allowed from unsupported countries, regions, or territories.")
			}
			_, err := executeRequestWithRetries(ctx, createTestConfig(maxRetries, 0, 0), handler,
				poolKeyProvider([]schemas.Key{rotationKeyA, rotationKeyB}),
				schemas.ChatCompletionRequest, schemas.Bedrock, "anthropic.claude-sonnet-4", nil, NewDefaultLogger(schemas.LogLevelError))
			if err == nil || err.StatusCode == nil || *err.StatusCode != 400 || err.Error == nil || err.Error.Type == nil || *err.Error.Type != "ValidationException" {
				t.Fatalf("want the provider's 400 ValidationException back, got %v", err)
			}
			if calls != 2 {
				t.Errorf("%d upstream calls, want 2 (one per key)", calls)
			}
			trail := attemptTrail(t, ctx, 2)
			if trail[0].FailureClass != schemas.FailureClassRegionBlocked || !trail[0].TriggeredRotation {
				t.Errorf("first record = %+v, want region_blocked with rotation", trail[0])
			}
			if trail[1].FailureClass != schemas.FailureClassRegionBlocked || trail[1].TriggeredRotation {
				t.Errorf("last record = %+v, want region_blocked without rotation", trail[1])
			}
		})
	}
}

// A rejected request is nobody's key's fault: no retry, no rotation, one attempt, and the
// provider's own type on the trail.
func TestExecuteRequestWithRetries_CallerFaultDoesNotRotate(t *testing.T) {
	cases := []struct {
		name string
		err  *schemas.BifrostError
		want schemas.FailureClass
	}{
		{"context length", providerError(400, "invalid_request_error", "context_length_exceeded", "This model's maximum context length is 128000 tokens."), schemas.FailureClassCallerFault},
		{"bodyless 404", providerError(404, "", "", "resource not found (404)"), schemas.FailureClassUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := rotationTestContext()
			calls := 0
			handler := func(k schemas.Key) (string, *schemas.BifrostError) {
				calls++
				return "", tc.err
			}
			_, err := executeRequestWithRetries(ctx, createTestConfig(3, 0, 0), handler,
				poolKeyProvider([]schemas.Key{rotationKeyA, rotationKeyB}),
				schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
			if err != tc.err {
				t.Fatalf("want the provider error back unchanged, got %v", err)
			}
			if calls != 1 {
				t.Errorf("%d upstream calls, want 1", calls)
			}
			trail := attemptTrail(t, ctx, 1)
			if trail[0].FailureClass != tc.want || trail[0].TriggeredRotation {
				t.Errorf("class=%q triggered_rotation=%v, want %q and false", trail[0].FailureClass, trail[0].TriggeredRotation, tc.want)
			}
			if tc.err.Error.Type != nil && (trail[0].FailReason == nil || *trail[0].FailReason != *tc.err.Error.Type) {
				t.Errorf("fail_reason=%v, want the provider type %q", trail[0].FailReason, *tc.err.Error.Type)
			}
		})
	}
}

// A transport failure (the provider never answered) is stamped on the trail exactly like a
// provider-answered failure: failure_class "transient" and the synthetic 502 that
// NewBifrostUpstreamConnectionError carries, with fail_reason falling back to Bifrost's own
// provider_connection_failed type. The retry reuses the same key, so no rotation is recorded.
func TestExecuteRequestWithRetries_TransportFailureStampsTransientAndSyntheticStatus(t *testing.T) {
	ctx := rotationTestContext()
	var served []string
	handler := func(k schemas.Key) (string, *schemas.BifrostError) {
		served = append(served, k.ID)
		if len(served) == 1 {
			return "", providerUtils.NewBifrostUpstreamConnectionError(schemas.ErrProviderDoRequest, errors.New("dial tcp: connection refused"))
		}
		return "ok", nil
	}

	result, err := executeRequestWithRetries(ctx, createTestConfig(1, 0, 0), handler,
		poolKeyProvider([]schemas.Key{rotationKeyA, rotationKeyB}),
		schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
	if err != nil {
		t.Fatalf("expected the retry on the same key to serve, got %v", err)
	}
	if result != "ok" || len(served) != 2 || served[0] != rotationKeyA.ID || served[1] != rotationKeyA.ID {
		t.Fatalf("served %v, want key-a twice (transport failures do not rotate)", served)
	}
	trail := attemptTrail(t, ctx, 2)
	first := trail[0]
	if first.FailureClass != schemas.FailureClassTransient || first.StatusCode == nil || *first.StatusCode != 502 {
		t.Errorf("transport failure attempt class=%q status=%v, want transient 502 (stamped even though the provider never answered)", first.FailureClass, first.StatusCode)
	}
	if first.FailReason == nil || *first.FailReason != schemas.ProviderConnectionFailed || first.TriggeredRotation {
		t.Errorf("first attempt fail_reason=%v triggered_rotation=%v, want provider_connection_failed and false", first.FailReason, first.TriggeredRotation)
	}
	if trail[1].FailReason != nil || trail[1].FailureClass != "" || trail[1].StatusCode != nil {
		t.Errorf("successful attempt carries failure data: %+v", trail[1])
	}
}

// A key that was rotated away from keeps the wait the provider asked for. The request ends on
// another key, so its final error carries that key's answer; the trail is the only place the
// rate-limited key's own hint survives, and it is what a load balancer needs to know how long
// to leave that key alone.
func TestExecuteRequestWithRetries_TrailKeepsThePerAttemptRetryHint(t *testing.T) {
	ctx := rotationTestContext()
	handler := func(k schemas.Key) (string, *schemas.BifrostError) {
		if k.ID == rotationKeyA.ID {
			limited := providerError(429, "rate_limit_error", "rate_limit_exceeded", "Rate limit reached")
			limited.ExtraFields.RetryAfter = 12000
			return "", limited
		}
		return "ok", nil
	}

	result, err := executeRequestWithRetries(ctx, createTestConfig(1, 0, 0), handler,
		poolKeyProvider([]schemas.Key{rotationKeyA, rotationKeyB}),
		schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
	if err != nil || result != "ok" {
		t.Fatalf("expected the second key to serve, got %q %v", result, err)
	}

	trail := attemptTrail(t, ctx, 2)
	if trail[0].RetryAfter != 12000 {
		t.Errorf("rotated-away attempt kept retry_after_ms=%d, want 12000", trail[0].RetryAfter)
	}
	if trail[1].RetryAfter != 0 {
		t.Errorf("the successful attempt carries a hint: %+v", trail[1])
	}
}

// A failure the provider gave no hint for leaves the field at zero rather than inventing one.
func TestExecuteRequestWithRetries_TrailHasNoHintWhenTheProviderGaveNone(t *testing.T) {
	ctx := rotationTestContext()
	handler := func(k schemas.Key) (string, *schemas.BifrostError) {
		if k.ID == rotationKeyA.ID {
			return "", providerError(401, "invalid_request_error", "invalid_api_key", "Incorrect API key provided")
		}
		return "ok", nil
	}

	if _, err := executeRequestWithRetries(ctx, createTestConfig(0, 0, 0), handler,
		poolKeyProvider([]schemas.Key{rotationKeyA, rotationKeyB}),
		schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError)); err != nil {
		t.Fatalf("expected the second key to serve, got %v", err)
	}

	if trail := attemptTrail(t, ctx, 2); trail[0].RetryAfter != 0 {
		t.Errorf("retry_after_ms=%d without a provider hint, want 0", trail[0].RetryAfter)
	}
}

// A selector failure that is neither errNoEligibleKeys nor errAllKeysDead is Bifrost's
// own machinery failing. Carrying no status it resolved to 400, blaming the caller for
// an operational fault and hiding it from 5xx dashboards.
func TestExecuteRequestWithRetries_SelectorFailureIsInternal(t *testing.T) {
	ctx := rotationTestContext()
	called := false
	handler := func(k schemas.Key) (string, *schemas.BifrostError) {
		called = true
		return "ok", nil
	}
	selector := func(usedKeyIDs, deadKeyIDs map[string]bool) (schemas.Key, error) {
		return schemas.Key{}, errors.New("selector exploded")
	}

	_, err := executeRequestWithRetries(ctx, createTestConfig(0, 0, 0), handler, selector,
		schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
	if err == nil {
		t.Fatal("expected a selector failure to be returned")
	}
	if called {
		t.Error("provider was called despite key selection failing")
	}
	if !err.IsBifrostError {
		t.Error("selector failure is not attributed to Bifrost")
	}
	if got := err.EffectiveHTTPStatus(); got != 500 {
		t.Errorf("EffectiveHTTPStatus() = %d, want 500", got)
	}
	if err.ExtraFields.ErrorType != schemas.ErrorTypeBifrostInternal {
		t.Errorf("ErrorType = %q, want %q", err.ExtraFields.ErrorType, schemas.ErrorTypeBifrostInternal)
	}
	if got := schemas.ClassifyErrorType(err, schemas.ChatCompletionRequest); got != schemas.ErrorTypeBifrostInternal {
		t.Errorf("ClassifyErrorType() = %q, want %q", got, schemas.ErrorTypeBifrostInternal)
	}
}

// openAIStyleModelsHandler serves a minimal OpenAI-format GET /v1/models
// response listing the given model IDs.
func openAIStyleModelsHandler(ids ...string) http.HandlerFunc {
	// Build the listing once: concatenating it per request is quadratic and
	// cost ~90ms per 2,500-model fetch, enough to push the timing tests below
	// past their deadlines on a loaded CI runner.
	var b strings.Builder
	b.WriteString(`{"object":"list","data":[`)
	for i, id := range ids {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"id":"`)
		b.WriteString(id)
		b.WriteString(`","object":"model","created":1700000000,"owned_by":"test"}`)
	}
	b.WriteString(`]}`)
	body := []byte(b.String())
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}
}

// wildcardKey returns a key whose allowlist admits every model, so the
// filtered list-models path doesn't early-exit to an empty list.
func wildcardKey(provider schemas.ModelProvider) []schemas.Key {
	return []schemas.Key{{
		ID:     "test-key-" + string(provider),
		Value:  *schemas.NewSecretVar("sk-test-" + string(provider)),
		Models: schemas.WhiteList{"*"},
		Weight: 100,
	}}
}

// tuneProviderForTest shrinks the provider's HTTP budget so an abandoned
// in-flight call to a hanging test server releases its worker (and Shutdown)
// quickly, and disables retries for deterministic single-attempt behavior.
func tuneProviderForTest(t testing.TB, account *MockAccount, provider schemas.ModelProvider) {
	t.Helper()
	cfg, ok := account.configs[provider]
	if !ok {
		t.Fatalf("provider %s not configured on mock account", provider)
	}
	cfg.NetworkConfig.DefaultRequestTimeoutInSeconds = testtime.Seconds(2)
	cfg.NetworkConfig.MaxRetries = 0
}

func newListModelsTestClient(t testing.TB, account *MockAccount, catalog schemas.ModelInfoProvider) *Bifrost {
	t.Helper()
	client, initErr := Init(context.Background(), schemas.BifrostConfig{
		Account:      account,
		Logger:       NewNoOpLogger(),
		ModelCatalog: catalog,
	})
	if initErr != nil {
		t.Fatalf("Init failed: %v", initErr)
	}
	t.Cleanup(client.Shutdown)
	return client
}

func modelIDs(resp *schemas.BifrostListModelsResponse) []string {
	if resp == nil {
		return nil
	}
	ids := make([]string, 0, len(resp.Data))
	for _, m := range resp.Data {
		ids = append(ids, m.ID)
	}
	return ids
}

func containsModelID(resp *schemas.BifrostListModelsResponse, id string) bool {
	if resp == nil {
		return false
	}
	for _, m := range resp.Data {
		if m.ID == id {
			return true
		}
	}
	return false
}

// A single unreachable provider must not block the aggregate list: the healthy
// provider's models should come back well under the unreachable provider's
// HTTP timeout (issue #6612: the fan-out previously ran with no deadline, so
// GET /v1/models hung for the full shared request timeout on every call).
func TestListAllModelsUnreachableProviderDoesNotBlockAggregate(t *testing.T) {
	healthySrv := httptest.NewServer(openAIStyleModelsHandler("gpt-4o"))
	t.Cleanup(healthySrv.Close)

	hang := make(chan struct{})
	hangingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-hang
	}))
	// Release the hanging handler before closing the server so Close doesn't
	// wait on it. Registered before the client so Shutdown (registered later,
	// run earlier) still exercises the abandoned-call path first.
	t.Cleanup(func() {
		close(hang)
		hangingSrv.Close()
	})

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 10, healthySrv.URL)
	account.AddProviderWithBaseURL(schemas.Groq, 1, 10, hangingSrv.URL)
	account.SetKeysForProvider(schemas.OpenAI, wildcardKey(schemas.OpenAI))
	account.SetKeysForProvider(schemas.Groq, wildcardKey(schemas.Groq))
	tuneProviderForTest(t, account, schemas.OpenAI)
	tuneProviderForTest(t, account, schemas.Groq)

	// Shrink the per-provider poll deadline so the green path is fast; the
	// red path (no deadline honored) is still bounded by the 2s HTTP budget
	// above, which comfortably exceeds the assertion below.
	oldTimeout := listAllModelsProviderTimeout
	listAllModelsProviderTimeout = testtime.Scale(400 * time.Millisecond)
	t.Cleanup(func() { listAllModelsProviderTimeout = oldTimeout })

	client := newListModelsTestClient(t, account, nil)

	// No caller deadline, mirroring the HTTP handler: the aggregate itself
	// must bound the unreachable provider's poll.
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	defer ctx.Cancel()

	start := time.Now()
	resp, bfErr := client.ListAllModels(ctx, &schemas.BifrostListModelsRequest{})
	elapsed := time.Since(start)

	if bfErr != nil {
		t.Fatalf("ListAllModels returned error: %s", bfErr.GetErrorString())
	}
	if elapsed >= testtime.Scale(1500*time.Millisecond) {
		t.Fatalf("aggregate blocked for %v by the unreachable provider; want well under its 2s HTTP timeout", elapsed)
	}
	if !containsModelID(resp, "openai/gpt-4o") {
		t.Fatalf("healthy provider's models missing from aggregate; got %v", modelIDs(resp))
	}
}

// A provider whose catalog spans several internal pages must contribute every
// page to the aggregate even when the pages together take longer than the
// per-provider poll deadline (issue #8759: the deadline covered the whole page
// walk, so a later page timed out and the aggregate silently kept only the
// first 1,000 models while the provider-scoped listing returned all of them).
func TestListAllModelsIncludesEveryPageOfASlowLargeProvider(t *testing.T) {
	const totalModels = 2*schemas.DefaultPageSize + 500
	ids := make([]string, totalModels)
	for i := range ids {
		ids[i] = fmt.Sprintf("model-%05d", i)
	}
	listing := openAIStyleModelsHandler(ids...)
	// Each page re-fetches the upstream catalog; every fetch alone fits the
	// deadline below, but three of them back to back do not. The 1.5s margin per
	// fetch keeps the test green on a loaded CI runner.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(time.Second)
		listing(w, r)
	}))
	t.Cleanup(srv.Close)

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 10, srv.URL)
	account.SetKeysForProvider(schemas.OpenAI, wildcardKey(schemas.OpenAI))
	tuneProviderForTest(t, account, schemas.OpenAI)
	// The provider's HTTP timeout (2s from tuneProviderForTest) must sit above
	// the page deadline below, so the deadlines ListAllModels sets on each page's
	// context are what bound a fetch here, not the HTTP client.
	account.configs[schemas.OpenAI].NetworkConfig.DefaultRequestTimeoutInSeconds = 5

	oldTimeout := listAllModelsProviderTimeout
	listAllModelsProviderTimeout = 2500 * time.Millisecond
	t.Cleanup(func() { listAllModelsProviderTimeout = oldTimeout })

	client := newListModelsTestClient(t, account, nil)

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	defer ctx.Cancel()

	resp, bfErr := client.ListAllModels(ctx, &schemas.BifrostListModelsRequest{})
	if bfErr != nil {
		t.Fatalf("ListAllModels returned error: %s", bfErr.GetErrorString())
	}
	if resp.NextPageToken != "" {
		t.Fatalf("unpaged aggregate returned next_page_token %q; want every row in one response", resp.NextPageToken)
	}
	if got := len(resp.Data); got != totalModels {
		t.Fatalf("aggregate returned %d of the provider's %d models with no continuation token", got, totalModels)
	}
	if last := "openai/" + ids[totalModels-1]; !containsModelID(resp, last) {
		t.Fatalf("aggregate is missing the provider's last page (no %s)", last)
	}
}

// The per-page deadline must not leave a provider's walk unbounded: past
// listAllModelsWalkTimeout the walk stops, keeping the pages it already has,
// so one inbound GET /v1/models cannot hold a slow provider's upstream calls
// for every page's full deadline.
func TestListAllModelsStopsAtTheWalkDeadline(t *testing.T) {
	const totalModels = 2*schemas.DefaultPageSize + 500
	ids := make([]string, totalModels)
	for i := range ids {
		ids[i] = fmt.Sprintf("model-%05d", i)
	}
	listing := openAIStyleModelsHandler(ids...)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(time.Second)
		listing(w, r)
	}))
	t.Cleanup(srv.Close)

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 10, srv.URL)
	account.SetKeysForProvider(schemas.OpenAI, wildcardKey(schemas.OpenAI))
	tuneProviderForTest(t, account, schemas.OpenAI)
	// The provider's HTTP timeout (2s from tuneProviderForTest) must sit above
	// the page deadline below, so the deadlines ListAllModels sets on each page's
	// context are what bound a fetch here, not the HTTP client.
	account.configs[schemas.OpenAI].NetworkConfig.DefaultRequestTimeoutInSeconds = 5

	oldPage, oldWalk := listAllModelsProviderTimeout, listAllModelsWalkTimeout
	// Every page fits its own deadline, but the three pages together do not
	// fit the walk's. The first page keeps a 1.2s margin before the walk
	// deadline; whether one or two pages fit, the walk is cut short.
	listAllModelsProviderTimeout = 2500 * time.Millisecond
	listAllModelsWalkTimeout = 2200 * time.Millisecond
	t.Cleanup(func() { listAllModelsProviderTimeout, listAllModelsWalkTimeout = oldPage, oldWalk })

	client := newListModelsTestClient(t, account, nil)
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	defer ctx.Cancel()

	resp, bfErr := client.ListAllModels(ctx, &schemas.BifrostListModelsRequest{})
	if bfErr != nil {
		t.Fatalf("ListAllModels returned error: %s", bfErr.GetErrorString())
	}
	if got := len(resp.Data); got == 0 || got >= totalModels {
		t.Fatalf("aggregate returned %d of %d models; want the pages fetched before the walk deadline only", got, totalModels)
	}
	if !containsModelID(resp, "openai/"+ids[0]) {
		t.Fatalf("aggregate is missing the first page")
	}
}

// BenchmarkListAllModels measures the unscoped aggregate against one local
// OpenAI-style provider whose catalog fits one internal page or spans three.
// The listing body is built once, so the server side adds a fixed write; the
// per-page deadline context is the part ListAllModels itself changes.
func BenchmarkListAllModels(b *testing.B) {
	for _, tc := range []struct {
		name   string
		models int
	}{
		{name: "one-page", models: 50},
		{name: "three-pages", models: 2*schemas.DefaultPageSize + 500},
	} {
		b.Run(tc.name, func(b *testing.B) {
			ids := make([]string, tc.models)
			for i := range ids {
				ids[i] = fmt.Sprintf("model-%05d", i)
			}
			rec := httptest.NewRecorder()
			openAIStyleModelsHandler(ids...)(rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
			body := rec.Body.Bytes()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			}))
			b.Cleanup(srv.Close)

			account := NewMockAccount()
			account.AddProviderWithBaseURL(schemas.OpenAI, 1, 10, srv.URL)
			account.SetKeysForProvider(schemas.OpenAI, wildcardKey(schemas.OpenAI))
			tuneProviderForTest(b, account, schemas.OpenAI)
			client := newListModelsTestClient(b, account, nil)

			b.ReportAllocs()
			for b.Loop() {
				ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
				resp, bfErr := client.ListAllModels(ctx, &schemas.BifrostListModelsRequest{})
				ctx.Cancel()
				if bfErr != nil {
					b.Fatalf("ListAllModels returned error: %s", bfErr.GetErrorString())
				}
				if len(resp.Data) != tc.models {
					b.Fatalf("aggregate returned %d of %d models", len(resp.Data), tc.models)
				}
			}
		})
	}
}

// staticListerCatalog is a schemas.ModelInfoProvider that also implements the
// optional per-provider model listing the aggregate falls back on, mimicking
// the framework's ModelCatalog.
type staticListerCatalog struct {
	modelsByProvider map[schemas.ModelProvider][]string
}

func (c *staticListerCatalog) GetModelInfo(provider schemas.ModelProvider, model string) *schemas.Model {
	return nil
}

func (c *staticListerCatalog) CalculateRequestCost(ctx *schemas.BifrostContext, resp *schemas.BifrostResponse) float64 {
	return 0
}

func (c *staticListerCatalog) CalculateRequestCostBreakdown(ctx *schemas.BifrostContext, resp *schemas.BifrostResponse) *schemas.BifrostCost {
	return nil
}

func (c *staticListerCatalog) GetModelsForProvider(provider schemas.ModelProvider) []string {
	return c.modelsByProvider[provider]
}

func (c *staticListerCatalog) GetUnfilteredModelsForProvider(provider schemas.ModelProvider) []string {
	return c.modelsByProvider[provider]
}

// When a provider's live poll fails and a model catalog is configured, the
// aggregate should serve that provider's last-known models instead of
// dropping the provider from the response.
func TestListAllModelsServesLastKnownModelsWhenPollFails(t *testing.T) {
	healthySrv := httptest.NewServer(openAIStyleModelsHandler("gpt-4o"))
	t.Cleanup(healthySrv.Close)

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 10, healthySrv.URL)
	// Nothing listens here: the poll fails fast with connection refused.
	account.AddProviderWithBaseURL(schemas.Groq, 1, 10, "http://127.0.0.1:1")
	account.SetKeysForProvider(schemas.OpenAI, wildcardKey(schemas.OpenAI))
	account.SetKeysForProvider(schemas.Groq, wildcardKey(schemas.Groq))
	tuneProviderForTest(t, account, schemas.OpenAI)
	tuneProviderForTest(t, account, schemas.Groq)

	catalog := &staticListerCatalog{modelsByProvider: map[schemas.ModelProvider][]string{
		schemas.Groq: {"llama-3.3-70b-versatile"},
	}}
	client := newListModelsTestClient(t, account, catalog)

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	defer ctx.Cancel()

	resp, bfErr := client.ListAllModels(ctx, &schemas.BifrostListModelsRequest{})
	if bfErr != nil {
		t.Fatalf("ListAllModels returned error: %s", bfErr.GetErrorString())
	}
	if !containsModelID(resp, "openai/gpt-4o") {
		t.Fatalf("healthy provider's models missing from aggregate; got %v", modelIDs(resp))
	}
	if !containsModelID(resp, "groq/llama-3.3-70b-versatile") {
		t.Fatalf("last-known models for the failed provider missing from aggregate; got %v", modelIDs(resp))
	}
}

// With no catalog to fall back on, an aggregate where every poll failed must
// keep returning the first error rather than an empty success.
func TestListAllModelsAllPollsFailWithoutCatalogReturnsError(t *testing.T) {
	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.Groq, 1, 10, "http://127.0.0.1:1")
	account.SetKeysForProvider(schemas.Groq, wildcardKey(schemas.Groq))
	tuneProviderForTest(t, account, schemas.Groq)

	client := newListModelsTestClient(t, account, nil)

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	defer ctx.Cancel()

	resp, bfErr := client.ListAllModels(ctx, &schemas.BifrostListModelsRequest{})
	if bfErr == nil {
		t.Fatalf("expected an error when every provider poll fails with no catalog fallback; got %v", modelIDs(resp))
	}
}

// listTestAccess allows only the models it names; the other Access methods are not used.
type listTestAccess struct {
	schemas.Access
	allowed map[string]bool
}

func (a listTestAccess) IsModelAllowed(provider, model string) bool {
	return a.allowed[provider+"/"+model]
}

// listTestIdentity reports a presented credential.
type listTestIdentity struct{ schemas.Identity }

func (listTestIdentity) Presented() bool        { return true }
func (listTestIdentity) User() *schemas.UserRef { return nil }

// listTestGrant serves a fixed access and identity.
type listTestGrant struct {
	schemas.Grant
	access   schemas.Access
	identity schemas.Identity
}

func (g listTestGrant) Access() schemas.Access     { return g.access }
func (g listTestGrant) Identity() schemas.Identity { return g.identity }

// grantNarrowingPlugin narrows a model listing in PostLLMHook by the rule the governance
// plugin applies: with a resolved access a model is kept only when the access allows it, a
// request that presented a credential which resolved to no access sees nothing, and a request
// nothing governs sees every model.
type grantNarrowingPlugin struct{}

func (grantNarrowingPlugin) GetName() string { return "grant-narrowing" }

func (grantNarrowingPlugin) Cleanup() error { return nil }

func (grantNarrowingPlugin) PreRequestHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) error {
	return nil
}

func (grantNarrowingPlugin) PreLLMHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	return req, nil, nil
}

func (grantNarrowingPlugin) PostLLMHook(ctx *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	grant := ctx.Grant()
	if resp == nil || resp.ListModelsResponse == nil || grant == nil {
		return resp, bifrostErr, nil
	}
	access := grant.Access()
	if access == nil {
		if identity := grant.Identity(); identity != nil && (identity.Presented() || identity.User() != nil) {
			resp.ListModelsResponse.Data = nil
		}
		return resp, bifrostErr, nil
	}
	kept := make([]schemas.Model, 0, len(resp.ListModelsResponse.Data))
	for _, m := range resp.ListModelsResponse.Data {
		if provider, name := schemas.ParseModelString(m.ID, ""); access.IsModelAllowed(string(provider), name) {
			kept = append(kept, m)
		}
	}
	resp.ListModelsResponse.Data = kept
	return resp, bifrostErr, nil
}

// The last-known models served for a provider whose live poll failed reach the plugin
// post-hooks like a live listing (upstream #8446), so the governance narrowing applies to
// them: a key restricted to one model does not see every model the catalog remembers
// (TXE-5177).
func TestListAllModelsLastKnownModelsRespectTheCallersAccess(t *testing.T) {
	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.Groq, 1, 10, "http://127.0.0.1:1")
	account.SetKeysForProvider(schemas.Groq, wildcardKey(schemas.Groq))
	tuneProviderForTest(t, account, schemas.Groq)
	catalog := &staticListerCatalog{modelsByProvider: map[schemas.ModelProvider][]string{
		schemas.Groq: {"llama-3.3-70b-versatile", "qwen-qwq-32b"},
	}}
	client, initErr := Init(context.Background(), schemas.BifrostConfig{
		Account:      account,
		Logger:       NewNoOpLogger(),
		ModelCatalog: catalog,
		LLMPlugins:   []schemas.LLMPlugin{grantNarrowingPlugin{}},
	})
	if initErr != nil {
		t.Fatalf("Init failed: %v", initErr)
	}
	t.Cleanup(client.Shutdown)

	list := func(grant schemas.Grant) (*schemas.BifrostListModelsResponse, *schemas.BifrostError) {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx.Cancel()
		if grant != nil {
			ctx.SetGrant(grant)
		}
		return client.ListAllModels(ctx, &schemas.BifrostListModelsRequest{})
	}

	resp, bfErr := list(listTestGrant{access: listTestAccess{allowed: map[string]bool{"groq/qwen-qwq-32b": true}}})
	if bfErr != nil {
		t.Fatalf("ListAllModels returned error: %s", bfErr.GetErrorString())
	}
	if got := modelIDs(resp); len(got) != 1 || got[0] != "groq/qwen-qwq-32b" {
		t.Fatalf("restricted caller got %v, want only groq/qwen-qwq-32b", got)
	}

	// A credential that resolved to no access sees none of them; the poll error stands.
	if resp, bfErr := list(listTestGrant{identity: listTestIdentity{}}); bfErr == nil && len(modelIDs(resp)) != 0 {
		t.Fatalf("caller with no resolved access got %v", modelIDs(resp))
	}

	// Nothing governs the request: every last-known model is served, as before.
	resp, bfErr = list(nil)
	if bfErr != nil {
		t.Fatalf("ListAllModels returned error: %s", bfErr.GetErrorString())
	}
	if !containsModelID(resp, "groq/llama-3.3-70b-versatile") || !containsModelID(resp, "groq/qwen-qwq-32b") {
		t.Fatalf("ungoverned caller got %v, want both last-known models", modelIDs(resp))
	}
}

// An attempt that already ran a provider-injected MCP tool is not retried: a retry would
// restart the injected loop from the original request and run the tool's side effects,
// and bill the finished turns, a second time.
func TestExecuteRequestWithRetries_StopsAfterInjectedToolRan(t *testing.T) {
	config := createTestConfig(2, time.Millisecond, 10*time.Millisecond)
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	ctx.SetValue(schemas.BifrostContextKeyTracer, &schemas.NoOpTracer{})
	logger := NewDefaultLogger(schemas.LogLevelError)

	callCount := 0
	handler := func(_ schemas.Key) (string, *schemas.BifrostError) {
		callCount++
		ctx.SetValue(schemas.BifrostContextKeyInjectedToolsExecuted, true)
		return "", createBifrostError("service unavailable", Ptr(503), nil, false)
	}
	_, err := executeRequestWithRetries(ctx, config, handler, nil, schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4", nil, logger)
	if err == nil {
		t.Fatal("expected the 503 to come back")
	}
	if callCount != 1 {
		t.Fatalf("a retryable error after an injected tool ran ends the request: %d attempts", callCount)
	}
}

// A key the caller brought (x-bf-direct-key) is the caller's own, so the provider refusing it is
// the answer whatever max_retries is. Collapsing it into 502 upstream_credentials_exhausted would
// tell the caller the gateway's keys ran out, and invite a retry with the same bad key. A single
// configured key, pinned, still collapses within the budget, since that credential is not the
// caller's.
func TestExecuteRequestWithRetries_DirectKeyRefusalIsTheCallersError(t *testing.T) {
	run := func(t *testing.T, retries int, direct bool) (*schemas.BifrostError, int) {
		t.Helper()
		ctx := rotationTestContext()
		if direct {
			ctx.SetValue(schemas.BifrostContextKeyDirectKey, rotationKeyA)
		}
		calls := 0
		handler := func(k schemas.Key) (string, *schemas.BifrostError) {
			calls++
			return "", providerError(401, "invalid_request_error", "invalid_api_key", "Incorrect API key provided")
		}
		fixed := func(_, deadKeyIDs map[string]bool) (schemas.Key, error) {
			if deadKeyIDs[rotationKeyA.ID] {
				return schemas.Key{}, errAllKeysDead
			}
			return rotationKeyA, nil
		}
		_, err := executeRequestWithRetries(ctx, createTestConfig(retries, 0, 0), handler, fixed,
			schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
		return err, calls
	}

	for _, retries := range []int{0, 1, 3} {
		err, calls := run(t, retries, true)
		if err == nil || err.StatusCode == nil || *err.StatusCode != 401 || err.ExtraFields.ErrorType == schemas.ErrorTypeProviderCredentialsExhausted {
			t.Errorf("max_retries %d: want the provider's 401 for the caller's own key, got %v", retries, err)
		}
		if calls != 1 {
			t.Errorf("max_retries %d: %d upstream calls, want 1: there is no other key to reach", retries, calls)
		}
	}
	if err, _ := run(t, 1, false); err == nil || err.StatusCode == nil || *err.StatusCode != 502 || err.ExtraFields.ErrorType != schemas.ErrorTypeProviderCredentialsExhausted {
		t.Errorf("a pinned configured key within the budget: want 502 upstream_credentials_exhausted, got %v", err)
	}
}

// TestExecuteRequestWithRetries_BackoffSkippedOnlyForACredentialSwap pins when a retry waits out
// its backoff. A key the provider refused outright is swapped for another with no wait: the new
// credential has nothing to wait for. A rate limit waits even when the key changes, because an
// account-level limit is shared by every key of the account, and a retry on the same key waits
// too. The routing trail says which of the two happened.
//
// The backoff is an hour, so a retry that waits never runs: the request's deadline ends it during the
// wait. A retry that skips the wait runs at once and serves. The test reads which of the two
// happened, not how long anything took, so a slow test worker cannot fail it.
func TestExecuteRequestWithRetries_BackoffSkippedOnlyForACredentialSwap(t *testing.T) {
	const backoff = time.Hour
	rateLimited := func() *schemas.BifrostError {
		return providerError(429, "rate_limit_error", "rate_limit_exceeded", "Rate limit reached")
	}
	refused := func() *schemas.BifrostError {
		return providerError(401, "invalid_request_error", "invalid_api_key", "Incorrect API key provided")
	}
	for _, tc := range []struct {
		name       string
		fail       func() *schemas.BifrostError
		maxRetries int
		keys       []schemas.Key
		wantWait   bool
		wantNote   string
	}{
		{"a refused key swapped for another", refused, 0, []schemas.Key{rotationKeyA, rotationKeyB}, false, "rotated key=Key B"},
		{"a rate-limited key swapped for another", rateLimited, 1, []schemas.Key{rotationKeyA, rotationKeyB}, true, "rotated key=Key B"},
		{"a rate-limited key retried on itself", rateLimited, 1, []schemas.Key{rotationKeyA}, true, "same key=Key A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Long enough for an attempt however slow the worker, far too short for the backoff.
			deadline := testtime.Scale(30 * time.Second)
			if tc.wantWait {
				deadline = testtime.Scale(time.Second)
			}
			ctx := schemas.NewBifrostContext(context.Background(), time.Now().Add(deadline))
			ctx.SetValue(schemas.BifrostContextKeyTracer, &schemas.NoOpTracer{})
			calls := 0
			handler := func(k schemas.Key) (string, *schemas.BifrostError) {
				calls++
				if calls == 1 {
					return "", tc.fail()
				}
				return "ok", nil
			}
			result, err := executeRequestWithRetries(ctx, createTestConfig(tc.maxRetries, backoff, backoff), handler,
				poolKeyProvider(tc.keys), schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
			message := ""
			if err != nil && err.Error != nil {
				message = err.Error.Message
			}
			if tc.wantWait && (calls != 1 || !strings.Contains(message, "during retry backoff")) {
				t.Fatalf("want the retry to wait out its backoff until the deadline ended it, got %d attempt(s), result %q, error %q", calls, result, message)
			}
			if !tc.wantWait && (calls != 2 || result != "ok") {
				t.Fatalf("want the retry to skip the backoff and serve, got %d attempt(s), result %q, error %q", calls, result, message)
			}
			found := false
			for _, entry := range ctx.GetRoutingEngineLogs() {
				if entry.Engine == schemas.RoutingEngineCore && strings.Contains(entry.Message, tc.wantNote) {
					found = true
				}
			}
			if !found {
				t.Fatalf("the trail does not record %q: %v", tc.wantNote, ctx.GetRoutingEngineLogs())
			}
		})
	}
}

// TestKeyPoolFilterSuppressingEveryKeyIs503 pins the answer when the key pool filter admits none of
// a provider's live keys: 503 no_eligible_keys, which says the keys are held back for now, rather
// than a credentials error that would blame keys nobody refused. The upstream is never called.
func TestKeyPoolFilterSuppressingEveryKeyIs503(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstream.Close()

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 1, upstream.URL)
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
		{ID: "key-a", Name: "Key A", Value: *schemas.NewSecretVar("sk-a"), Models: schemas.WhiteList{"*"}, Weight: 1},
		{ID: "key-b", Name: "Key B", Value: *schemas.NewSecretVar("sk-b"), Models: schemas.WhiteList{"*"}, Weight: 1},
	})
	client, err := Init(context.Background(), schemas.BifrostConfig{
		Account: account,
		Logger:  NewDefaultLogger(schemas.LogLevelError),
		KeyPoolFilter: func(_ *schemas.BifrostContext, _ schemas.ModelProvider, _ string, _ []schemas.Key) ([]schemas.Key, error) {
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(client.Shutdown)

	_, bifrostErr := client.ChatCompletionRequest(schemas.NewBifrostContext(context.Background(), schemas.NoDeadline), &schemas.BifrostChatRequest{
		Provider: schemas.OpenAI,
		Model:    "gpt-4o",
		Input:    []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("hi")}}},
	})
	if bifrostErr == nil || bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != 503 || bifrostErr.Type == nil || *bifrostErr.Type != "no_eligible_keys" {
		t.Fatalf("want 503 no_eligible_keys, got %+v", bifrostErr)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("the upstream was called %d time(s) with every key held back", n)
	}
}

// A direct key is the caller's own credential for one provider. Listing every provider would send it
// to each of them, so the aggregate refuses a request carrying one before any provider is asked,
// while a listing that names its provider still uses the key there, and only there.
func TestListAllModelsRefusesADirectKey(t *testing.T) {
	const directKey = "sk-caller-direct-key"
	var openAIAuth, groqAuth []string
	recording := func(seen *[]string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			*seen = append(*seen, r.Header.Get("Authorization"))
			openAIStyleModelsHandler("model-a")(w, r)
		}
	}
	openAISrv := httptest.NewServer(recording(&openAIAuth))
	t.Cleanup(openAISrv.Close)
	groqSrv := httptest.NewServer(recording(&groqAuth))
	t.Cleanup(groqSrv.Close)

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 10, openAISrv.URL)
	account.AddProviderWithBaseURL(schemas.Groq, 1, 10, groqSrv.URL)
	account.SetKeysForProvider(schemas.OpenAI, wildcardKey(schemas.OpenAI))
	account.SetKeysForProvider(schemas.Groq, wildcardKey(schemas.Groq))
	tuneProviderForTest(t, account, schemas.OpenAI)
	tuneProviderForTest(t, account, schemas.Groq)
	client := newListModelsTestClient(t, account, nil)

	withDirectKey := func() *schemas.BifrostContext {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		ctx.SetValue(schemas.BifrostContextKeyDirectKey, schemas.Key{ID: "header-provided", Name: "header-provided", Value: *schemas.NewSecretVar(directKey), Weight: 1})
		return ctx
	}

	ctx := withDirectKey()
	defer ctx.Cancel()
	resp, bfErr := client.ListAllModels(ctx, &schemas.BifrostListModelsRequest{})
	if bfErr == nil {
		t.Fatalf("ListAllModels with a direct key returned %v; want a refusal naming the provider requirement (openai saw %v, groq saw %v)", modelIDs(resp), openAIAuth, groqAuth)
	}
	if bfErr.StatusCode == nil || *bfErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %v, want 400: %s", bfErr.StatusCode, bfErr.GetErrorString())
	}
	if len(openAIAuth) != 0 || len(groqAuth) != 0 {
		t.Fatalf("the direct key was sent to providers the caller never named: openai=%v groq=%v", openAIAuth, groqAuth)
	}

	named := withDirectKey()
	defer named.Cancel()
	if _, bfErr := client.ListModelsRequest(named, &schemas.BifrostListModelsRequest{Provider: schemas.OpenAI}); bfErr != nil {
		t.Fatalf("listing a named provider with a direct key failed: %s", bfErr.GetErrorString())
	}
	if len(openAIAuth) != 1 || openAIAuth[0] != "Bearer "+directKey {
		t.Fatalf("openai saw %v; want the direct key once", openAIAuth)
	}
	if len(groqAuth) != 0 {
		t.Fatalf("groq saw %v; a named listing must not reach another provider", groqAuth)
	}
}

// TestDecisionEmulationRequiresCompatOptIn pins that core emulates a decision
// only when the compat plugin marks it (ChangeRequestType = ResponsesRequest, set
// by convert_decision_to_responses for a model the catalog does not list as a
// native decisions model). Unmarked, the provider answers: natively for a
// decisions model, and with an unsupported_operation that names the setting for
// any other model, without calling the emulating model.
func TestDecisionEmulationRequiresCompatOptIn(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/decisions" {
			_, _ = w.Write([]byte(`{"id":"dec_1","model":"gpt-6-luna","answers":[{"type":"predicate","name":"approve","probability":0.9}],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}`))
			return
		}
		if r.URL.Path != "/v1/responses" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","created_at":1,"model":"gpt-4o","status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"emit_decision","arguments":"{\"approve\":{\"value\":0.9,\"confidence\":0.8}}","status":"completed"}],"usage":{"input_tokens":5,"output_tokens":5,"total_tokens":10}}`))
	}))
	defer server.Close()

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 1, server.URL)
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{{
		ID:     "test-key-openai",
		Value:  *schemas.NewSecretVar("sk-test-openai"),
		Models: schemas.WhiteList{"*"},
		Weight: 100,
	}})

	initCtx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	client, err := Init(initCtx, schemas.BifrostConfig{
		Account: account,
		Logger:  NewDefaultLogger(schemas.LogLevelError),
	})
	if err != nil {
		t.Fatalf("Error initializing Bifrost: %v", err)
	}
	defer client.Shutdown()

	newRequest := func(model ...string) *schemas.BifrostDecisionRequest {
		m := "gpt-4o"
		if len(model) > 0 {
			m = model[0]
		}
		return &schemas.BifrostDecisionRequest{
			Provider: schemas.OpenAI,
			Model:    m,
			Input:    schemas.DecisionInput{Text: schemas.Ptr("Customer message: I was double charged.")},
			Questions: []schemas.DecisionQuestion{
				{Type: schemas.DecisionTypePredicate, Name: schemas.Ptr("approve"), Instructions: schemas.NewDecisionText("Approve a billing review?")},
			},
		}
	}

	t.Run("disabled", func(t *testing.T) {
		mu.Lock()
		paths = nil
		mu.Unlock()
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		resp, bifrostErr := client.DecisionRequest(ctx, newRequest())
		if bifrostErr == nil {
			t.Fatalf("expected unsupported_operation without compat opt-in, got response %+v", resp)
		}
		if bifrostErr.Error == nil || bifrostErr.Error.Code == nil || *bifrostErr.Error.Code != "unsupported_operation" {
			t.Fatalf("expected unsupported_operation code, got %+v", bifrostErr.Error)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(paths) != 0 {
			t.Errorf("no upstream call expected without opt-in, got %v", paths)
		}
	})

	t.Run("enabled", func(t *testing.T) {
		mu.Lock()
		paths = nil
		mu.Unlock()
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		ctx.SetValue(schemas.BifrostContextKeyChangeRequestType, schemas.ResponsesRequest)
		resp, bifrostErr := client.DecisionRequest(ctx, newRequest())
		if bifrostErr != nil {
			t.Fatalf("expected emulated decision, got error: %+v", bifrostErr.Error)
		}
		if resp == nil || len(resp.Answers) != 1 {
			t.Fatalf("expected one emulated answer, got %+v", resp)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(paths) != 1 || paths[0] != "/v1/responses" {
			t.Errorf("emulation must call the Responses API once, got %v", paths)
		}
	})

	t.Run("unmarked native model is served natively", func(t *testing.T) {
		mu.Lock()
		paths = nil
		mu.Unlock()
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		if _, bifrostErr := client.DecisionRequest(ctx, newRequest("gpt-6-luna")); bifrostErr != nil {
			t.Fatalf("expected a native decision, got error: %+v", bifrostErr.Error)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(paths) != 1 || paths[0] != "/v1/decisions" {
			t.Errorf("a native model must call the decisions endpoint once, got %v", paths)
		}
	})
}

const (
	provA schemas.ModelProvider = "prov-a"
	provB schemas.ModelProvider = "prov-b"
	provC schemas.ModelProvider = "prov-c"
)

// scenarioUpstream is the one upstream every provider of a scenario points at. It answers by the
// bearer token a request carries, so each key can be made to fail on its own, and it counts the
// requests by token and by token and model.
type scenarioUpstream struct {
	*httptest.Server
	mu        sync.Mutex
	status    map[string]int           // by "token" or "token|model"; 0 answers 200
	remaining map[string]int           // by the status's match: how many more requests answer it before 200
	replies   map[string]scenarioReply // by "token" or "token|model"; overrides status
	hits      map[string]int           // by "token" and by "token|model"
	arrivals  map[string][]time.Time   // by "token": when each request with it arrived
}

// scenarioReply is an answer spelled out in full, for the failure classes the default bodies do not
// produce: a status with its own body and headers, after an optional stall. midStream answers a
// streamed request with one content chunk and then an error event, the failure after content that
// a stream cannot fall back from.
type scenarioReply struct {
	status    int
	body      string
	header    map[string]string
	stall     time.Duration
	midStream bool
}

// newScenarioUpstream starts an upstream that serves every request until told otherwise.
func newScenarioUpstream(t *testing.T) *scenarioUpstream {
	t.Helper()
	u := &scenarioUpstream{status: map[string]int{}, remaining: map[string]int{}, replies: map[string]scenarioReply{}, hits: map[string]int{}, arrivals: map[string][]time.Time{}}
	u.Server = httptest.NewServer(http.HandlerFunc(u.serve))
	t.Cleanup(u.Close)
	return u
}

// serveStream answers a streamed chat completion that succeeds: two content chunks, a final chunk
// with usage, then [DONE], so a caller can tell a stream that ran to its end from one cut short.
func serveStream(w http.ResponseWriter, model string) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	for _, payload := range []string{
		fmt.Sprintf(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":%q,"choices":[{"index":0,"delta":{"role":"assistant","content":"o"}}]}`, model),
		fmt.Sprintf(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":%q,"choices":[{"index":0,"delta":{"content":"k"}}]}`, model),
		fmt.Sprintf(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":%q,"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`, model),
	} {
		fmt.Fprintf(w, "data: %s\n\n", payload)
		if flusher != nil {
			flusher.Flush()
		}
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

// serveMidStreamFailure answers a streamed chat completion with one content chunk and then an
// error event, as a provider that fails after it has started answering does.
func serveMidStreamFailure(w http.ResponseWriter, model string) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	fmt.Fprintf(w, "data: %s\n\n", fmt.Sprintf(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":%q,"choices":[{"index":0,"delta":{"role":"assistant","content":"partial"}}]}`, model))
	if flusher != nil {
		flusher.Flush()
	}
	fmt.Fprint(w, "data: {\"error\":{\"message\":\"The server had an error while processing your request.\",\"type\":\"server_error\"}}\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

// serve answers one chat completion: the status set for the token and model, else for the token,
// else 200, with an error body shaped like OpenAI's for the failure classes core reads. A streamed
// request that is answered 200 gets an SSE stream.
func (u *scenarioUpstream) serve(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	var body struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &body)
	u.mu.Lock()
	u.hits[token]++
	u.hits[token+"|"+body.Model]++
	u.arrivals[token] = append(u.arrivals[token], time.Now())
	match := token + "|" + body.Model
	status, ok := u.status[match]
	if !ok {
		match = token
		status = u.status[token]
	}
	if left, limited := u.remaining[match]; limited && status != 0 {
		if left <= 1 {
			delete(u.status, match)
			delete(u.remaining, match)
		} else {
			u.remaining[match] = left - 1
		}
	}
	reply, replied := u.replies[token+"|"+body.Model]
	if !replied {
		reply, replied = u.replies[token]
	}
	u.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if replied {
		if reply.stall > 0 {
			select {
			case <-time.After(reply.stall):
			case <-r.Context().Done():
				return
			}
		}
		for name, value := range reply.header {
			w.Header().Set(name, value)
		}
		if reply.midStream && body.Stream {
			serveMidStreamFailure(w, body.Model)
			return
		}
		if reply.status == 0 || reply.status == http.StatusOK {
			if body.Stream {
				serveStream(w, body.Model)
				return
			}
			fmt.Fprintf(w, `{"id":"c1","object":"chat.completion","created":1,"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`, body.Model)
			return
		}
		w.WriteHeader(reply.status)
		_, _ = w.Write([]byte(reply.body))
		return
	}
	switch status {
	case 0, http.StatusOK:
		if body.Stream {
			serveStream(w, body.Model)
			return
		}
		fmt.Fprintf(w, `{"id":"c1","object":"chat.completion","created":1,"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`, body.Model)
	case http.StatusUnauthorized:
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"message":"Incorrect API key provided","type":"invalid_request_error","code":"invalid_api_key"}}`))
	case http.StatusTooManyRequests:
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"message":"Rate limit reached for requests","type":"requests","code":"rate_limit_exceeded"}}`))
	default:
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"message":"The server had an error while processing your request","type":"server_error"}}`))
	}
}

// answer sets the status the upstream answers for a token, or for "token|model".
func (u *scenarioUpstream) answer(match string, status int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.status[match] = status
	delete(u.remaining, match)
}

// answerFirst sets the status the upstream answers for a token, or for "token|model", for the next n
// requests only; after them it answers 200 again.
func (u *scenarioUpstream) answerFirst(match string, status, n int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.status[match] = status
	u.remaining[match] = n
}

// reply sets the full answer for a token, or for "token|model"; heal removes it.
func (u *scenarioUpstream) reply(match string, r scenarioReply) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.replies[match] = r
}

// heal makes a token, or "token|model", answer 200 again, whatever it was set to answer.
func (u *scenarioUpstream) heal(match string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.replies, match)
	delete(u.status, match)
	delete(u.remaining, match)
}

// count returns how many requests reached the upstream with a token, or with "token|model".
func (u *scenarioUpstream) count(match string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits[match]
}

// clearHits forgets the counts, so a turn's hits can be read on their own.
func (u *scenarioUpstream) clearHits() {
	u.mu.Lock()
	defer u.mu.Unlock()
	clear(u.hits)
	clear(u.arrivals)
}

// arrivalsOf returns when each request carrying token reached the upstream, in order.
func (u *scenarioUpstream) arrivalsOf(token string) []time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.arrivals[token])
}

// scenarioKey is a key whose id and name are name and whose value, the upstream's token, is "sk-"+name.
func scenarioKey(name string, weight float64) schemas.Key {
	return schemas.Key{ID: name, Name: name, Value: *schemas.NewSecretVar("sk-" + name), Models: schemas.WhiteList{"*"}, Weight: weight}
}

// scenarioAccount registers each provider as an OpenAI-compatible custom provider at the upstream,
// with two retries and a near-zero backoff, and the given keys.
func scenarioAccount(u *scenarioUpstream, keys map[schemas.ModelProvider][]schemas.Key) *MockAccount {
	account := NewMockAccount()
	for provider, providerKeys := range keys {
		addScenarioProvider(account, u, provider, providerKeys)
	}
	return account
}

// addScenarioProvider registers one provider the way scenarioAccount does, so a test can also add a
// provider back after deleting it, as an operator would.
func addScenarioProvider(account *MockAccount, u *scenarioUpstream, provider schemas.ModelProvider, keys []schemas.Key) {
	account.AddProviderWithBaseURL(provider, 4, 256, u.URL)
	account.mu.Lock()
	network := &account.configs[provider].NetworkConfig
	network.MaxRetries = 2
	network.RetryBackoffInitial = time.Millisecond
	network.RetryBackoffMax = 2 * time.Millisecond
	account.mu.Unlock()
	account.SetCustomProviderConfig(provider, &schemas.CustomProviderConfig{BaseProviderType: schemas.OpenAI})
	account.SetKeysForProvider(provider, keys)
}

// scenarioRouter stands in for a routing rule or a virtual key's weighted pick: a request that names
// no provider gets the chain route returns, and the primary's KeyID is set as the rule's key pin. It
// also records the attempt trail each provider attempt leaves, since a fallback starts a trail of its
// own and the request's context keeps only the last one.
type scenarioRouter struct {
	mu       sync.Mutex
	route    func() (schemas.Fallback, []schemas.Fallback)
	attempts []scenarioAttempt
}

// scenarioAttempt is what one provider attempt of a request left behind: its attempt trail, one
// record per upstream call, and the number_of_retries it reported.
type scenarioAttempt struct {
	trail   []schemas.KeyAttemptRecord
	retries int
}

// awaitAttempts waits up to two seconds for n attempts to be recorded, since an attempt the caller
// stopped waiting for (a cancel, a deadline) reaches the post-hooks after the request returns, then
// returns them like takeAttempts.
func (r *scenarioRouter) awaitAttempts(t *testing.T, n int) []scenarioAttempt {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		r.mu.Lock()
		got := len(r.attempts)
		r.mu.Unlock()
		if got >= n {
			break
		}
	}
	attempts := r.takeAttempts()
	if len(attempts) < n {
		t.Fatalf("recorded %d provider attempts, want %d", len(attempts), n)
	}
	return attempts
}

// takeAttempts returns the attempts recorded since the last call and forgets them.
func (r *scenarioRouter) takeAttempts() []scenarioAttempt {
	r.mu.Lock()
	defer r.mu.Unlock()
	attempts := r.attempts
	r.attempts = nil
	return attempts
}

// fixedRoute always routes to primary, with the given fallbacks.
func fixedRoute(primary schemas.Fallback, fallbacks ...schemas.Fallback) func() (schemas.Fallback, []schemas.Fallback) {
	return func() (schemas.Fallback, []schemas.Fallback) { return primary, fallbacks }
}

// setRoute replaces the router's route, as an operator editing the rule would.
func (r *scenarioRouter) setRoute(route func() (schemas.Fallback, []schemas.Fallback)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.route = route
}

// GetName implements schemas.LLMPlugin.
func (r *scenarioRouter) GetName() string { return "scenario-router" }

// Cleanup implements schemas.LLMPlugin.
func (r *scenarioRouter) Cleanup() error { return nil }

// PreRequestHook routes a request that names no provider, as the routing plugin does.
func (r *scenarioRouter) PreRequestHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) error {
	if provider, _, _ := req.GetRequestFields(); provider != "" {
		return nil
	}
	r.mu.Lock()
	route := r.route
	r.mu.Unlock()
	primary, fallbacks := route()
	req.SetProvider(primary.Provider)
	req.SetModel(primary.Model)
	req.SetFallbacks(fallbacks)
	if primary.KeyID != "" {
		ctx.SetValue(schemas.BifrostContextKeyRoutingPinnedAPIKeyID, primary.KeyID)
	}
	return nil
}

// PreLLMHook implements schemas.LLMPlugin.
func (r *scenarioRouter) PreLLMHook(_ *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	return req, nil, nil
}

// PostLLMHook records the attempt trail and retry count the provider attempt left on the context.
func (r *scenarioRouter) PostLLMHook(ctx *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	trail, _ := ctx.Value(schemas.BifrostContextKeyAttemptTrail).([]schemas.KeyAttemptRecord)
	retries, _ := ctx.Value(schemas.BifrostContextKeyNumberOfRetries).(int)
	r.mu.Lock()
	r.attempts = append(r.attempts, scenarioAttempt{trail: slices.Clone(trail), retries: retries})
	r.mu.Unlock()
	return resp, bifrostErr, nil
}

// scenarioClient starts core over the account, with the router when given and session state in kv
// when given.
func scenarioClient(t *testing.T, account *MockAccount, router *scenarioRouter, kv schemas.KVStore) *Bifrost {
	t.Helper()
	config := schemas.BifrostConfig{Account: account, Logger: NewDefaultLogger(schemas.LogLevelError), KVStore: kv}
	if router != nil {
		config.LLMPlugins = []schemas.LLMPlugin{router}
	}
	client, err := Init(context.Background(), config)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(client.Shutdown)
	return client
}

// scenarioChat sends one non-streaming chat request and returns the provider that served it.
func scenarioChat(client *Bifrost, ctx *schemas.BifrostContext, provider schemas.ModelProvider, model string, fallbacks ...schemas.Fallback) (schemas.ModelProvider, *schemas.BifrostError) {
	resp, err := client.ChatCompletionRequest(ctx, scenarioRequest(provider, model, fallbacks))
	if err != nil {
		return "", err
	}
	return resp.ExtraFields.RoutingInfo.Provider, nil
}

// scenarioChatInfo sends one non-streaming chat request and returns the routing info of the attempt
// that answered it, the one that served or, when every attempt failed, the one whose error came back.
func scenarioChatInfo(client *Bifrost, ctx *schemas.BifrostContext, provider schemas.ModelProvider, model string, fallbacks ...schemas.Fallback) (schemas.RoutingInfo, *schemas.BifrostError) {
	resp, err := client.ChatCompletionRequest(ctx, scenarioRequest(provider, model, fallbacks))
	if err != nil {
		return err.ExtraFields.RoutingInfo, err
	}
	return resp.ExtraFields.RoutingInfo, nil
}

// scenarioRequest is the one-message chat request every scenario sends.
func scenarioRequest(provider schemas.ModelProvider, model string, fallbacks []schemas.Fallback) *schemas.BifrostChatRequest {
	return &schemas.BifrostChatRequest{
		Provider:  provider,
		Model:     model,
		Fallbacks: fallbacks,
		Input:     []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("hi")}}},
	}
}

// requireHits fails the test unless each token or "token|model" reached the upstream as often as given.
func requireHits(t *testing.T, u *scenarioUpstream, want map[string]int) {
	t.Helper()
	for match, n := range want {
		if got := u.count(match); got != n {
			t.Errorf("%s reached the upstream %d times, want %d", match, got, n)
		}
	}
}

// requireServed fails the test when the request failed or was served by another provider.
func requireServed(t *testing.T, got schemas.ModelProvider, err *schemas.BifrostError, want schemas.ModelProvider) {
	t.Helper()
	if err != nil {
		t.Fatalf("request failed: %s", err.GetErrorString())
	}
	if got != want {
		t.Fatalf("served by %s, want %s", got, want)
	}
}

// pinnedRule is the rule every explicit-key scenario uses: target A pinned to a1, fallback B pinned to b1.
func pinnedRule() func() (schemas.Fallback, []schemas.Fallback) {
	return fixedRoute(schemas.Fallback{Provider: provA, Model: "m", KeyID: "a1"}, schemas.Fallback{Provider: provB, Model: "m", KeyID: "b1"})
}

// pinnedRuleAccount gives A three keys and B two, all at the same weight, so only a pin explains a
// request landing on one of them every time.
func pinnedRuleAccount(u *scenarioUpstream) *MockAccount {
	return scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{
		provA: {scenarioKey("a1", 1), scenarioKey("a2", 1), scenarioKey("a3", 1)},
		provB: {scenarioKey("b1", 1), scenarioKey("b2", 1)},
	})
}

// A rule target pinned to a key never uses another key of its provider, whatever the pinned key
// answers; the request moves to the fallback, uses only the fallback's pinned key, and the fresh
// session binds to the fallback and its key. A transient error and a rate limit are retried on the
// pin, a rejected key is not (plan rows EK-02, EK-03, EK-04; one test, one subtest per row).
func TestScenarioPinnedTargetFailsOverToItsPinnedFallback(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		wantA1 int
	}{
		{name: "EK-02 transient 500", status: http.StatusInternalServerError, wantA1: 3},
		{name: "EK-03 rate limit 429", status: http.StatusTooManyRequests, wantA1: 3},
		{name: "EK-04 rejected key 401", status: http.StatusUnauthorized, wantA1: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newScenarioUpstream(t)
			kv := newMockKVStore()
			client := scenarioClient(t, pinnedRuleAccount(u), &scenarioRouter{route: pinnedRule()}, kv)
			u.answer("sk-a1", tc.status)

			info, err := scenarioChatInfo(client, sessionCtx("s"), "", "m")
			requireServed(t, info.Provider, err, provB)
			if !info.IsFallback || info.PrimaryProvider == nil || *info.PrimaryProvider != provA || info.Key != "b1" {
				t.Fatalf("B should serve on b1 as the fallback of primary A, routing info %+v", info)
			}
			requireHits(t, u, map[string]int{"sk-a1": tc.wantA1, "sk-a2": 0, "sk-a3": 0, "sk-b1": 1, "sk-b2": 0})
			requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-b/m")
			requireSessionState(t, kv, "s", SessionStateKindKey, provB, "m", "b1")
		})
	}
}

// With a session, the request the pinned fallback rescued binds the session to B and b1, so the next
// ten turns start there, with B as the primary, A never tried, and a trail line naming the move and
// the pins; when b1 fails, the demoted A entry runs as a fallback on a1 alone, the session moves back,
// the turn after it has A as the primary with the chain as the rule built it, and B@b1 is still its
// fallback (plan rows EK-05, EK-06; EK-02's rescue sets them up).
func TestScenarioSessionFollowsThePinnedFallbackAndBack(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	client := scenarioClient(t, pinnedRuleAccount(u), &scenarioRouter{route: pinnedRule()}, kv)
	turn := func() (schemas.RoutingInfo, *schemas.BifrostError) {
		u.clearHits()
		return scenarioChatInfo(client, sessionCtx("s"), "", "m")
	}

	u.answer("sk-a1", http.StatusInternalServerError)
	info, err := turn()
	requireServed(t, info.Provider, err, provB)
	requireHits(t, u, map[string]int{"sk-a1": 3, "sk-b1": 1})

	// EK-05: a1 still fails; ten turns start on B with b1 as the primary, and A is not tried. Each
	// turn's trail says the session moved the request to B with B's own pin, and that A's pin stays
	// with A for when A is tried as a fallback.
	const moved = "Session moved the request from prov-a to prov-b, which brings the key pinned for it; the key pinned for prov-a applies if prov-a is tried as a fallback"
	u.clearHits()
	for i := range 10 {
		ctx := sessionCtx("s")
		info, err = scenarioChatInfo(client, ctx, "", "m")
		requireServed(t, info.Provider, err, provB)
		if info.IsFallback || info.Key != "b1" {
			t.Fatalf("turn %d should be served by B on b1 as the primary, routing info %+v", i+2, info)
		}
		if logs := routingLogs(ctx); !strings.Contains(logs, moved) {
			t.Fatalf("turn %d should report the move to B and the pins it carries:\n%s", i+2, logs)
		}
	}
	requireHits(t, u, map[string]int{"sk-a1": 0, "sk-b1": 10, "sk-b2": 0})

	// EK-06: a1 heals and b1 fails. The demoted A entry runs as a fallback on a1 alone, and the session
	// moves its route and A's key binding to A and a1.
	u.answer("sk-a1", http.StatusOK)
	u.answer("sk-b1", http.StatusInternalServerError)
	info, err = turn()
	requireServed(t, info.Provider, err, provA)
	if !info.IsFallback || info.Key != "a1" {
		t.Fatalf("A should serve on a1 as a fallback, routing info %+v", info)
	}
	requireHits(t, u, map[string]int{"sk-b1": 3, "sk-a1": 1, "sk-a2": 0, "sk-a3": 0})
	requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-a/m")
	requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "a1")

	// The next turn's chain is the rule's own, [A@a1, B@b1], so A is the primary and the session
	// moves nothing.
	ctx := sessionCtx("s")
	u.clearHits()
	info, err = scenarioChatInfo(client, ctx, "", "m")
	requireServed(t, info.Provider, err, provA)
	if info.IsFallback || info.Key != "a1" {
		t.Fatalf("A should serve on a1 as the primary, routing info %+v", info)
	}
	requireHits(t, u, map[string]int{"sk-a1": 1, "sk-a2": 0, "sk-a3": 0, "sk-b1": 0})
	if logs := routingLogs(ctx); strings.Contains(logs, "Session moved the request") {
		t.Fatalf("with the session back on the rule's primary the chain should be left as the rule built it:\n%s", logs)
	}

	// B@b1 is still the chain's fallback: with a1 failing again and b1 healed, B serves the next turn
	// as fallback 1 on b1 alone, never b2.
	u.heal("sk-b1")
	u.answer("sk-a1", http.StatusInternalServerError)
	info, err = turn()
	requireServed(t, info.Provider, err, provB)
	if !info.IsFallback || info.Key != "b1" || info.PrimaryProvider == nil || *info.PrimaryProvider != provA {
		t.Fatalf("B should serve on b1 as the fallback of primary A, routing info %+v", info)
	}
	requireHits(t, u, map[string]int{"sk-a1": 3, "sk-a2": 0, "sk-a3": 0, "sk-b1": 1, "sk-b2": 0})
}

// A session bound to B and b1 after a rescue, with both pinned keys failing: every attempt stays on
// its own pin, the turn returns the error of B, the provider the session put first, and the binding
// it followed is dropped; with both healed the next turn follows the rule to A and a1 (plan row EK-07).
func TestScenarioBothPinnedKeysFailUnderABoundSession(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	client := scenarioClient(t, pinnedRuleAccount(u), &scenarioRouter{route: pinnedRule()}, kv)
	u.answer("sk-a1", http.StatusInternalServerError)
	info, err := scenarioChatInfo(client, sessionCtx("s"), "", "m")
	requireServed(t, info.Provider, err, provB)
	requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-b/m")

	u.answer("sk-b1", http.StatusInternalServerError)
	u.clearHits()
	info, err = scenarioChatInfo(client, sessionCtx("s"), "", "m")
	if err == nil {
		t.Fatal("a turn whose every attempt failed was served")
	}
	if info.Provider != provB {
		t.Fatalf("the failed turn returned the error of %q, want B's, the head of the chain the session reordered", info.Provider)
	}
	requireHits(t, u, map[string]int{"sk-b1": 3, "sk-a1": 3, "sk-a2": 0, "sk-a3": 0, "sk-b2": 0})
	requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "")

	u.heal("sk-a1")
	u.heal("sk-b1")
	u.clearHits()
	info, err = scenarioChatInfo(client, sessionCtx("s"), "", "m")
	requireServed(t, info.Provider, err, provA)
	if info.Key != "a1" {
		t.Fatalf("the turn after should follow the rule to a1, routing info %+v", info)
	}
	requireHits(t, u, map[string]int{"sk-a1": 1, "sk-b1": 0})
}

// keyPinClient is a client over A{a1,a2,a3} at equal weights with a router whose target is A, pinned
// to pin when it is not empty, and a session store.
func keyPinClient(t *testing.T, pin string) (*scenarioUpstream, *mockKVStore, *scenarioRouter, *Bifrost) {
	t.Helper()
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	router := &scenarioRouter{route: fixedRoute(schemas.Fallback{Provider: provA, Model: "m", KeyID: pin})}
	client := scenarioClient(t, scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{
		provA: {scenarioKey("a1", 1), scenarioKey("a2", 1), scenarioKey("a3", 1)},
	}), router, kv)
	return u, kv, router, client
}

// keyPinTurns sends n turns with a fresh context from ctx each time, after forgetting the upstream's
// counts, and fails unless A serves every one.
func keyPinTurns(t *testing.T, u *scenarioUpstream, client *Bifrost, n int, ctx func() *schemas.BifrostContext) {
	t.Helper()
	u.clearHits()
	for range n {
		served, err := scenarioChat(client, ctx(), "", "m")
		requireServed(t, served, err, provA)
	}
}

// A rule's key pin outranks the session's key binding, and a pinned serve does not replace that
// binding: three pinned turns on a1 bind it, three turns after the pin moves to a2 use a2 with the
// binding still a1, and the turn after the pin is removed is back on a1 (plan row EK-12).
func TestScenarioKeyPinEditedUnderABoundSession(t *testing.T) {
	u, kv, router, client := keyPinClient(t, "a1")
	session := func() *schemas.BifrostContext { return sessionCtx("s") }

	keyPinTurns(t, u, client, 3, session)
	requireHits(t, u, map[string]int{"sk-a1": 3, "sk-a2": 0, "sk-a3": 0})
	requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "a1")

	router.setRoute(fixedRoute(schemas.Fallback{Provider: provA, Model: "m", KeyID: "a2"}))
	keyPinTurns(t, u, client, 3, session)
	requireHits(t, u, map[string]int{"sk-a1": 0, "sk-a2": 3, "sk-a3": 0})
	requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "a1")

	router.setRoute(fixedRoute(schemas.Fallback{Provider: provA, Model: "m"}))
	keyPinTurns(t, u, client, 1, session)
	requireHits(t, u, map[string]int{"sk-a1": 1, "sk-a2": 0, "sk-a3": 0})
}

// A pin removed from the target while a session is bound: the session keeps the key its pinned turns
// bound for all ten turns after the edit, and a2 and a3 get traffic only from new sessions (plan row
// EK-11; EK-01's pinned turns set it up).
func TestScenarioKeyPinRemovedUnderABoundSession(t *testing.T) {
	u, kv, router, client := keyPinClient(t, "a1")
	keyPinTurns(t, u, client, 3, func() *schemas.BifrostContext { return sessionCtx("s") })
	requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "a1")

	router.setRoute(fixedRoute(schemas.Fallback{Provider: provA, Model: "m"}))
	keyPinTurns(t, u, client, 10, func() *schemas.BifrostContext { return sessionCtx("s") })
	requireHits(t, u, map[string]int{"sk-a1": 10, "sk-a2": 0, "sk-a3": 0})

	// Sixty new sessions with neither a2 nor a3 among them happens once in about ten billion runs.
	n := 0
	keyPinTurns(t, u, client, 60, func() *schemas.BifrostContext { n++; return sessionCtx(fmt.Sprintf("new-%d", n)) })
	if u.count("sk-a2") == 0 || u.count("sk-a3") == 0 {
		t.Fatalf("new sessions should rotate across a1 to a3: a1=%d a2=%d a3=%d", u.count("sk-a1"), u.count("sk-a2"), u.count("sk-a3"))
	}
}

// A weighted pick with the other provider as a fallback: the first turn of each session follows the
// weights, and every later turn stays where the first was served. Without fallbacks the pick is rolled
// on every turn, so one session sees both providers (plan rows GV-19, RR-30, RR-29; one subtest each).
func TestScenarioSessionsKeepTheirWeightedPick(t *testing.T) {
	a, b := schemas.Fallback{Provider: provA, Model: "m"}, schemas.Fallback{Provider: provB, Model: "m"}
	// roll picks A with probability shareA, else B.
	roll := func(shareA float64) schemas.Fallback {
		if rand.Float64() < shareA {
			return a
		}
		return b
	}
	// virtualKeyPick is a virtual key's weighted pick: the other provider rides as the fallback.
	virtualKeyPick := func(shareA float64) func() (schemas.Fallback, []schemas.Fallback) {
		return func() (schemas.Fallback, []schemas.Fallback) {
			if primary := roll(shareA); primary == a {
				return a, []schemas.Fallback{b}
			}
			return b, []schemas.Fallback{a}
		}
	}
	// rulePick is a rule's weighted targets with the rule's own fallback list.
	rulePick := func(shareA float64, fallbacks ...schemas.Fallback) func() (schemas.Fallback, []schemas.Fallback) {
		return func() (schemas.Fallback, []schemas.Fallback) { return roll(shareA), fallbacks }
	}
	keys := map[schemas.ModelProvider][]schemas.Key{provA: {scenarioKey("a1", 1)}, provB: {scenarioKey("b1", 1)}}

	t.Run("GV-19 with fallbacks the session keeps its first pick", func(t *testing.T) {
		u := newScenarioUpstream(t)
		client := scenarioClient(t, scenarioAccount(u, keys), &scenarioRouter{route: virtualKeyPick(0.7)}, newMockKVStore())
		const sessions = 500
		first := map[schemas.ModelProvider]int{}
		for i := range sessions {
			id := fmt.Sprintf("s-%d", i)
			var bound schemas.ModelProvider
			for turn := range 3 {
				served, err := scenarioChat(client, sessionCtx(id), "", "m")
				if err != nil {
					t.Fatalf("session %s turn %d failed: %s", id, turn, err.GetErrorString())
				}
				if turn == 0 {
					bound = served
					first[served]++
				} else if served != bound {
					t.Fatalf("session %s moved from %s to %s on turn %d", id, bound, served, turn)
				}
			}
		}
		// Chi-square at p = 1e-6 on one degree of freedom.
		stat := 0.0
		for provider, share := range map[schemas.ModelProvider]float64{provA: 0.7, provB: 0.3} {
			expected := sessions * share
			diff := float64(first[provider]) - expected
			stat += diff * diff / expected
		}
		if stat >= 23.928 {
			t.Fatalf("first turns %v do not fit 70/30 (chi-square %.1f)", first, stat)
		}
	})

	t.Run("RR-30 targets with fallbacks keep the session on its first provider", func(t *testing.T) {
		u := newScenarioUpstream(t)
		client := scenarioClient(t, scenarioAccount(u, keys), &scenarioRouter{route: rulePick(0.5, a, b)}, newMockKVStore())
		var bound schemas.ModelProvider
		for turn := range 20 {
			ctx := sessionCtx("s")
			served, err := scenarioChat(client, ctx, "", "m")
			if err != nil {
				t.Fatalf("turn %d failed: %s", turn+1, err.GetErrorString())
			}
			if turn == 0 {
				bound = served
				continue
			}
			if served != bound {
				t.Fatalf("turn %d was served by %s, but turn 1 bound %s", turn+1, served, bound)
			}
			if !strings.Contains(routingLogs(ctx), "Session stays on "+string(bound)+"/m") {
				t.Fatalf("turn %d should report the session keeping its binding first:\n%s", turn+1, routingLogs(ctx))
			}
		}
	})

	t.Run("RR-29 targets without fallbacks are rolled every turn", func(t *testing.T) {
		u := newScenarioUpstream(t)
		client := scenarioClient(t, scenarioAccount(u, keys), &scenarioRouter{route: rulePick(0.5)}, newMockKVStore())
		seen := map[schemas.ModelProvider]bool{}
		dropped := false
		// Twenty turns on one provider happens about twice in a million runs.
		for range 20 {
			ctx := sessionCtx("one")
			served, err := scenarioChat(client, ctx, "", "m")
			if err != nil {
				t.Fatalf("turn failed: %s", err.GetErrorString())
			}
			seen[served] = true
			dropped = dropped || strings.Contains(routingLogs(ctx), "which this request cannot use")
		}
		if len(seen) != 2 {
			t.Fatalf("a one-entry chain cannot be held by a session, yet 20 turns only reached %v", seen)
		}
		if !dropped {
			t.Fatal("a turn whose roll differed from the binding should report dropping it")
		}
	})
}

// With a fixed configuration and a session, identical requests take identical routes: the same
// provider and the same key every time, and from turn 2 on the same routing trail (plan row IX-21).
func TestScenarioIdenticalRequestsTakeIdenticalRoutes(t *testing.T) {
	u := newScenarioUpstream(t)
	client := scenarioClient(t, scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{
		provA: {scenarioKey("a1", 1), scenarioKey("a2", 1), scenarioKey("a3", 1)},
		provB: {scenarioKey("b1", 1)},
	}), &scenarioRouter{route: fixedRoute(schemas.Fallback{Provider: provA, Model: "m"}, schemas.Fallback{Provider: provB, Model: "m"})}, newMockKVStore())
	var trail string
	for turn := range 100 {
		ctx := sessionCtx("s")
		served, err := scenarioChat(client, ctx, "", "m")
		requireServed(t, served, err, provA)
		switch logs := routingLogs(ctx); {
		case turn == 1:
			trail = logs
		case turn > 1 && logs != trail:
			t.Fatalf("turn %d's routing trail differs from turn 2's:\n%s\n--- turn 2 ---\n%s", turn+1, logs, trail)
		}
	}
	used := 0
	for _, token := range []string{"sk-a1", "sk-a2", "sk-a3"} {
		switch u.count(token) {
		case 0:
		case 100:
			used++
		default:
			t.Fatalf("%s served %d of 100 identical requests; one key should serve them all", token, u.count(token))
		}
	}
	if used != 1 {
		t.Fatalf("%d keys served the session, want exactly one", used)
	}
}

// A caller's key pin applies to the attempt on the provider the caller named and to nothing after
// it: a pinned key's transient failure is retried on the pin and then falls back to a free pick, a
// fallback to another model of the same provider picks a key of its own, and a pin naming another
// provider's key fails key selection on the named provider with no upstream call, and is not carried
// to that provider's fallback (plan rows KH-03, KH-06, KH-07, KH-08; one subtest each, KH-07 in two
// parts). A bare model's pin is tried on the provider routing put first, which is never changed for
// it (KH-08).
func TestScenarioCallerPinStaysOffFallbacks(t *testing.T) {
	// The Key-ID header base: A{a1,a2,a3} and B{b1,b2}, every key at the same weight.
	keys := map[schemas.ModelProvider][]schemas.Key{
		provA: {scenarioKey("a1", 1), scenarioKey("a2", 1), scenarioKey("a3", 1)},
		provB: {scenarioKey("b1", 1), scenarioKey("b2", 1)},
	}
	t.Run("KH-06 a model fallback on the same provider picks a key of its own", func(t *testing.T) {
		u := newScenarioUpstream(t)
		client := scenarioClient(t, scenarioAccount(u, keys), nil, nil)
		u.answer("sk-a2|m", http.StatusInternalServerError)
		for range 10 {
			served, err := scenarioChat(client, pinCtx("", "a2"), provA, "m", schemas.Fallback{Provider: provA, Model: "m2"})
			requireServed(t, served, err, provA)
		}
		requireHits(t, u, map[string]int{"sk-a2|m": 30, "sk-a1|m": 0, "sk-a3|m": 0})
		if got := u.count("sk-a1|m2") + u.count("sk-a2|m2") + u.count("sk-a3|m2"); got != 10 {
			t.Fatalf("the m2 fallback ran %d times, want once per request", got)
		}
		// A carried pin would send all ten to a2; a free pick does so once in about 59,000 runs.
		if u.count("sk-a2|m2") == 10 {
			t.Fatal("every m2 fallback ran on a2, the caller's pin; the fallback should pick freely among a1 to a3")
		}
	})
	// The row sends 10 requests; 20 are sent so that "b1 and b2 both seen" fails by chance only about
	// twice in a million runs rather than once in 512.
	t.Run("KH-03 a pinned key's transient failure falls back to a free pick on B", func(t *testing.T) {
		u := newScenarioUpstream(t)
		client := scenarioClient(t, scenarioAccount(u, keys), nil, nil)
		u.answer("sk-a2", http.StatusInternalServerError)
		for range 20 {
			info, err := scenarioChatInfo(client, pinCtx("", "a2"), provA, "m", schemas.Fallback{Provider: provB, Model: "m"})
			requireServed(t, info.Provider, err, provB)
			if !info.IsFallback || info.PrimaryProvider == nil || *info.PrimaryProvider != provA {
				t.Fatalf("B should serve as the fallback of A, routing info %+v", info)
			}
		}
		requireHits(t, u, map[string]int{"sk-a2": 60, "sk-a1": 0, "sk-a3": 0})
		if u.count("sk-b1") == 0 || u.count("sk-b2") == 0 {
			t.Fatalf("the fallback should pick freely on B, b1=%d b2=%d", u.count("sk-b1"), u.count("sk-b2"))
		}
	})
	t.Run("KH-07 a pin on another provider's key, with no fallbacks, is refused on the named provider", func(t *testing.T) {
		u := newScenarioUpstream(t)
		client := scenarioClient(t, scenarioAccount(u, keys), nil, nil)
		_, err := scenarioChat(client, pinCtx("", "b1"), provA, "m")
		requireStatus(t, err, http.StatusBadRequest, "")
		if !strings.Contains(err.GetErrorString(), "no supported key found with id") {
			t.Fatalf("the refusal should say no key with the pinned id was found: %s", err.GetErrorString())
		}
		requireHits(t, u, map[string]int{"sk-a1": 0, "sk-a2": 0, "sk-a3": 0, "sk-b1": 0, "sk-b2": 0})
	})
	t.Run("KH-07 a pin on another provider's key is not carried to that provider's fallback", func(t *testing.T) {
		u := newScenarioUpstream(t)
		client := scenarioClient(t, scenarioAccount(u, keys), nil, nil)
		for range 20 {
			served, err := scenarioChat(client, pinCtx("", "b1"), provA, "m", schemas.Fallback{Provider: provB, Model: "m"})
			requireServed(t, served, err, provB)
		}
		requireHits(t, u, map[string]int{"sk-a1": 0, "sk-a2": 0, "sk-a3": 0})
		// A carried pin would send all twenty to b1; a free pick does so about once in a million runs.
		if u.count("sk-b2") == 0 {
			t.Fatal("every B fallback ran on b1, the caller's pin; the fallback should pick freely")
		}
	})
	// A pin is tried on the first attempt only, on whatever provider routing put first: Bifrost never
	// moves the pinned key's provider forward. Routing chose A for a bare model with B as its fallback;
	// the caller's pin on b1 fails key selection on A with no upstream call, and B runs as a fallback,
	// without the pin.
	t.Run("KH-08 routing's choice of provider stands against a pin on another provider's key", func(t *testing.T) {
		u := newScenarioUpstream(t)
		router := &scenarioRouter{}
		router.setRoute(fixedRoute(schemas.Fallback{Provider: provA, Model: "m"}, schemas.Fallback{Provider: provB, Model: "m"}))
		client := scenarioClient(t, scenarioAccount(u, keys), router, nil)
		for range 20 {
			info, err := scenarioChatInfo(client, pinCtx("", "b1"), "", "m")
			if err != nil {
				t.Fatalf("request failed: %s", err.GetErrorString())
			}
			if info.Provider != provB || !info.IsFallback {
				t.Fatalf("served by %s (fallback %v), want B as the fallback", info.Provider, info.IsFallback)
			}
		}
		requireHits(t, u, map[string]int{"sk-a1": 0, "sk-a2": 0, "sk-a3": 0})
		// A carried pin would send all twenty to b1; a free pick does so about once in a million runs.
		if u.count("sk-b2") == 0 {
			t.Fatal("every B fallback ran on b1, the caller's pin; the fallback should pick freely")
		}
	})
}

// directKeyAccount registers A{a1,a2} at uA and B{b1} at uB, the direct-key base, so what each
// provider received can be read on its own upstream.
func directKeyAccount(uA, uB *scenarioUpstream) *MockAccount {
	account := NewMockAccount()
	addScenarioProvider(account, uA, provA, []schemas.Key{scenarioKey("a1", 1), scenarioKey("a2", 1)})
	addScenarioProvider(account, uB, provB, []schemas.Key{scenarioKey("b1", 1)})
	return account
}

// A caller's direct key is used on the first provider of the chain, retries included, and on nothing
// after it: a fallback to another provider, or to another model of the same provider, runs on that
// provider's configured keys. With a bare model the first provider is whatever routing picks, so the
// caller's key can reach a provider it is not for (plan rows DK-01, DK-05, DK-06, DK-07; one subtest
// each).
func TestScenarioDirectKeyGoesOnlyToTheFirstProvider(t *testing.T) {
	directCtx := func() *schemas.BifrostContext {
		ctx := sessionCtx("")
		ctx.SetValue(schemas.BifrostContextKeyDirectKey, schemas.Key{ID: "header-provided", Name: "header-provided", Value: *schemas.NewSecretVar("sk-caller"), Weight: 1})
		return ctx
	}
	keys := map[schemas.ModelProvider][]schemas.Key{
		provA: {scenarioKey("a1", 1), scenarioKey("a2", 1)},
		provB: {scenarioKey("b1", 1)},
	}

	t.Run("DK-01 served on the caller's key", func(t *testing.T) {
		u := newScenarioUpstream(t)
		client := scenarioClient(t, scenarioAccount(u, keys), nil, nil)
		for range 5 {
			info, err := scenarioChatInfo(client, directCtx(), provA, "m")
			requireServed(t, info.Provider, err, provA)
			if info.Key != "header-provided" {
				t.Fatalf("routing info should name the caller's key, got %q", info.Key)
			}
		}
		requireHits(t, u, map[string]int{"sk-caller": 5, "sk-a1": 0, "sk-a2": 0})
	})
	t.Run("DK-05 a provider fallback runs on its own keys", func(t *testing.T) {
		uA, uB := newScenarioUpstream(t), newScenarioUpstream(t)
		client := scenarioClient(t, directKeyAccount(uA, uB), nil, nil)
		uA.answer("sk-caller", http.StatusInternalServerError)
		served, err := scenarioChat(client, directCtx(), provA, "m", schemas.Fallback{Provider: provB, Model: "m"})
		requireServed(t, served, err, provB)
		requireHits(t, uA, map[string]int{"sk-caller": 3, "sk-a1": 0, "sk-a2": 0})
		requireHits(t, uB, map[string]int{"sk-caller": 0, "sk-b1": 1})
	})
	t.Run("DK-06 a model fallback on the same provider runs on the pool", func(t *testing.T) {
		u := newScenarioUpstream(t)
		client := scenarioClient(t, scenarioAccount(u, keys), nil, nil)
		u.answer("sk-caller", http.StatusUnauthorized)
		served, err := scenarioChat(client, directCtx(), provA, "m", schemas.Fallback{Provider: provA, Model: "m2"})
		requireServed(t, served, err, provA)
		requireHits(t, u, map[string]int{"sk-caller|m": 1, "sk-caller|m2": 0})
		if u.count("sk-a1|m2")+u.count("sk-a2|m2") != 1 {
			t.Fatalf("the model fallback should run once on a pool key, a1=%d a2=%d", u.count("sk-a1|m2"), u.count("sk-a2|m2"))
		}
	})
	t.Run("DK-07 with a bare model the caller's key goes to whichever provider routing picks", func(t *testing.T) {
		uA, uB := newScenarioUpstream(t), newScenarioUpstream(t)
		// The caller's key works on A only; B refuses it.
		uB.answer("sk-caller", http.StatusUnauthorized)
		// vk1 A=1, B=1: either provider is picked, the other rides as its fallback.
		router := &scenarioRouter{route: func() (schemas.Fallback, []schemas.Fallback) {
			a, b := schemas.Fallback{Provider: provA, Model: "m"}, schemas.Fallback{Provider: provB, Model: "m"}
			if rand.IntN(2) == 0 {
				a, b = b, a
			}
			return a, []schemas.Fallback{b}
		}}
		client := scenarioClient(t, directKeyAccount(uA, uB), router, nil)
		const n = 40
		for range n {
			if _, err := scenarioChat(client, directCtx(), "", "m"); err != nil {
				t.Fatalf("request failed: %s", err.GetErrorString())
			}
		}
		toB := uB.count("sk-caller")
		if got := uA.count("sk-caller") + toB; got != n {
			t.Fatalf("the caller's key reached a first provider %d times, want %d", got, n)
		}
		if toB == 0 {
			t.Fatal("routing never put B first in 40 requests; the caller's key should have reached it")
		}
		if got := uA.count("sk-a1") + uA.count("sk-a2"); got != toB {
			t.Fatalf("each request B refused should be served by A on a pool key: %d, want %d", got, toB)
		}
		requireHits(t, uB, map[string]int{"sk-b1": 0})
	})
}

// A session's key is used for every retry, so a rate limit does not rotate to a sibling; only the
// fallback provider moves the session, and A's key binding is dropped. The same request without a
// session rotates to a sibling on A (plan row IX-19).
func TestScenarioBoundKeyOnARateLimitDoesNotRotate(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	// a2 and a3 have weight 0: a free pick always lands on a1, a rotation on one of them.
	client := scenarioClient(t, scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{
		provA: {scenarioKey("a1", 1), scenarioKey("a2", 0), scenarioKey("a3", 0)},
		provB: {scenarioKey("b1", 1)},
	}), &scenarioRouter{route: fixedRoute(schemas.Fallback{Provider: provA, Model: "m"}, schemas.Fallback{Provider: provB, Model: "m"})}, kv)

	served, err := scenarioChat(client, sessionCtx("s"), "", "m")
	requireServed(t, served, err, provA)

	u.answer("sk-a1", http.StatusTooManyRequests)
	u.clearHits()
	served, err = scenarioChat(client, sessionCtx("s"), "", "m")
	requireServed(t, served, err, provB)
	requireHits(t, u, map[string]int{"sk-a1": 3, "sk-a2": 0, "sk-a3": 0, "sk-b1": 1})
	if entry := kv.data[SessionStateKey(sessionCtx("s"), SessionStateKindRoute, "", "m")]; entry.value != "prov-b/m" {
		t.Fatalf("the session should move to the fallback that served, got %+v", entry)
	}
	if _, bound := kv.data[SessionStateKey(sessionCtx("s"), SessionStateKindKey, string(provA), "m")]; bound {
		t.Fatal("the key binding the turn followed into a failure survived")
	}

	// Without a session the same rate limit rotates to a sibling on A.
	u.clearHits()
	served, err = scenarioChat(client, sessionCtx(""), "", "m")
	requireServed(t, served, err, provA)
	if u.count("sk-a2")+u.count("sk-a3") != 1 || u.count("sk-b1") != 0 {
		t.Fatalf("a request without a session should rotate on A: a2=%d a3=%d b1=%d", u.count("sk-a2"), u.count("sk-a3"), u.count("sk-b1"))
	}
}

// A key bound to the session that starts answering 429, with no fallbacks: the retry policy runs on
// the bound key, never its siblings, the turn returns the 429 and drops the key binding with a trail
// line saying so, and the next turn picks a key normally and binds the one that serves (plan row
// KS-04).
func TestScenarioBoundKeyRateLimitedWithNoFallbacks(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	client := scenarioClient(t, scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{
		provA: {scenarioKey("a1", 1), scenarioKey("a2", 1), scenarioKey("a3", 1)},
	}), nil, kv)
	bindSession(t, kv, "s", SessionStateKindKey, provA, "m", "a1")
	u.answer("sk-a1", http.StatusTooManyRequests)

	ctx := sessionCtx("s")
	_, err := scenarioChat(client, ctx, provA, "m")
	requireStatus(t, err, http.StatusTooManyRequests, "")
	requireHits(t, u, map[string]int{"sk-a1": 3, "sk-a2": 0, "sk-a3": 0})
	requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "")
	if !strings.Contains(routingLogs(ctx), "The key this session followed for prov-a/m failed") {
		t.Fatalf("the turn should report dropping the key binding it followed:\n%s", routingLogs(ctx))
	}

	// a1 still answers 429; the normal pick rotates off it when it lands there, and binds what serves.
	u.clearHits()
	served, err := scenarioChat(client, sessionCtx("s"), provA, "m")
	requireServed(t, served, err, provA)
	bound, _ := sessionState(kv, "s", SessionStateKindKey, provA, "m")
	if bound == "" || bound == "a1" || u.count("sk-"+bound) != 1 {
		t.Fatalf("the session should bind the key that served, holds %q (a1=%d a2=%d a3=%d)", bound, u.count("sk-a1"), u.count("sk-a2"), u.count("sk-a3"))
	}
}

// Before a session has a key, a transient error is retried on the same key and never rotates: a key
// that recovers within the retries serves on the third attempt and binds, and one that does not fails
// the turn with nothing bound, though healthy siblings sit beside it (plan row KS-03; one subtest per
// case). a2 and a3 weigh 0 so that a1 is picked first, as the row sets up.
func TestScenarioTransientErrorStaysOnItsKey(t *testing.T) {
	keys := map[schemas.ModelProvider][]schemas.Key{provA: {scenarioKey("a1", 1), scenarioKey("a2", 0), scenarioKey("a3", 0)}}
	t.Run("(a) a1 recovers on the third attempt", func(t *testing.T) {
		u := newScenarioUpstream(t)
		kv := newMockKVStore()
		client := scenarioClient(t, scenarioAccount(u, keys), nil, kv)
		u.answerFirst("sk-a1", http.StatusInternalServerError, 2)
		served, err := scenarioChat(client, sessionCtx("s"), provA, "m")
		requireServed(t, served, err, provA)
		requireHits(t, u, map[string]int{"sk-a1": 3, "sk-a2": 0, "sk-a3": 0})
		requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "a1")
	})
	t.Run("(b) a1 keeps failing", func(t *testing.T) {
		u := newScenarioUpstream(t)
		kv := newMockKVStore()
		client := scenarioClient(t, scenarioAccount(u, keys), nil, kv)
		u.answer("sk-a1", http.StatusInternalServerError)
		_, err := scenarioChat(client, sessionCtx("s"), provA, "m")
		requireStatus(t, err, http.StatusInternalServerError, "")
		requireHits(t, u, map[string]int{"sk-a1": 3, "sk-a2": 0, "sk-a3": 0})
		requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "")
	})
}

// When several fallbacks fail before one serves, the session binds the one that served, at fallback
// index 2, and the next turn's chain starts there with the rule's order behind it, [C, A, B]: a turn
// on which C fails is served by A at fallback index 1 with B never reached (plan row PS-04).
func TestScenarioSessionBindsTheFallbackThatServed(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	client := scenarioClient(t, scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{
		provA: {scenarioKey("a1", 1)}, provB: {scenarioKey("b1", 1)}, provC: {scenarioKey("c1", 1)},
	}), &scenarioRouter{route: fixedRoute(schemas.Fallback{Provider: provA, Model: "m"}, schemas.Fallback{Provider: provB, Model: "m"}, schemas.Fallback{Provider: provC, Model: "m"})}, kv)
	u.answer("sk-a1", http.StatusInternalServerError)
	u.answer("sk-b1", http.StatusInternalServerError)

	ctx := sessionCtx("s")
	served, err := scenarioChat(client, ctx, "", "m")
	requireServed(t, served, err, provC)
	if index, _ := ctx.Value(schemas.BifrostContextKeyFallbackIndex).(int); index != 2 {
		t.Fatalf("C should serve as fallback 2, served at index %d", index)
	}
	requireHits(t, u, map[string]int{"sk-a1": 3, "sk-b1": 3, "sk-c1": 1})
	requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-c/m")

	u.clearHits()
	ctx = sessionCtx("s")
	served, err = scenarioChat(client, ctx, "", "m")
	requireServed(t, served, err, provC)
	requireHits(t, u, map[string]int{"sk-a1": 0, "sk-b1": 0, "sk-c1": 1})
	if logs := routingLogs(ctx); !strings.Contains(logs, "Session stays on prov-c/m for m; routing proposed prov-a/m") {
		t.Fatalf("turn 2 should put the bound C ahead of the rule's A:\n%s", logs)
	}

	// The rest of the chain keeps the rule's order behind C, [A, B]: with C failing and A and B healed,
	// A serves as fallback 1 and B is never reached.
	u.answer("sk-c1", http.StatusInternalServerError)
	u.heal("sk-a1")
	u.heal("sk-b1")
	u.clearHits()
	ctx = sessionCtx("s")
	served, err = scenarioChat(client, ctx, "", "m")
	requireServed(t, served, err, provA)
	if index, _ := ctx.Value(schemas.BifrostContextKeyFallbackIndex).(int); index != 1 {
		t.Fatalf("A should serve as fallback 1 behind the bound C, served at index %d", index)
	}
	requireHits(t, u, map[string]int{"sk-c1": 3, "sk-a1": 1, "sk-b1": 0})
}

// Editing the rule while a session is bound: the session keeps its provider while the edited rule
// still offers it, and rebinds when the rule no longer does (plan row DC-06).
func TestScenarioEditedRuleAndABoundSession(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	router := &scenarioRouter{route: fixedRoute(schemas.Fallback{Provider: provA, Model: "m"}, schemas.Fallback{Provider: provB, Model: "m"})}
	client := scenarioClient(t, scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{
		provA: {scenarioKey("a1", 1)}, provB: {scenarioKey("b1", 1)}, provC: {scenarioKey("c1", 1)},
	}), router, kv)
	served, err := scenarioChat(client, sessionCtx("s"), "", "m")
	requireServed(t, served, err, provA)

	// (a) The rule now targets B, with A as its fallback: for two turns the session stays on A, and the
	// binding is kept.
	router.setRoute(fixedRoute(schemas.Fallback{Provider: provB, Model: "m"}, schemas.Fallback{Provider: provA, Model: "m"}))
	for range 2 {
		served, err = scenarioChat(client, sessionCtx("s"), "", "m")
		requireServed(t, served, err, provA)
		requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-a/m")
	}

	// (b) The rule targets C with B as its fallback, so it no longer offers A: the binding is dropped,
	// C serves and rebinds it, and the second turn stays on C.
	router.setRoute(fixedRoute(schemas.Fallback{Provider: provC, Model: "m"}, schemas.Fallback{Provider: provB, Model: "m"}))
	for range 2 {
		served, err = scenarioChat(client, sessionCtx("s"), "", "m")
		requireServed(t, served, err, provC)
		requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-c/m")
	}
}

// A rule target pinned to a1, with a fallback pinned to b1, over fifty turns of one session: every
// turn is served by A on a1, a2, a3 and B are never used, the first turn binds the session's route
// to A/m and its key on A to a1, and every later turn's trail says the session agrees with the rule
// (plan row EK-01).
func TestScenarioPinnedRuleHoldsItsKeyForFiftyTurns(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	client := scenarioClient(t, pinnedRuleAccount(u), &scenarioRouter{route: pinnedRule()}, kv)
	for turn := 1; turn <= 50; turn++ {
		ctx := sessionCtx("s")
		info, err := scenarioChatInfo(client, ctx, "", "m")
		requireServed(t, info.Provider, err, provA)
		if info.IsFallback || info.Key != "a1" {
			t.Fatalf("turn %d should be served by A on a1 as the primary, routing info %+v", turn, info)
		}
		if turn == 1 {
			requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-a/m")
			requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "a1")
			continue
		}
		if logs := routingLogs(ctx); !strings.Contains(logs, "Session stays on prov-a/m for m, which routing also proposed") {
			t.Fatalf("turn %d should report the session agreeing with the rule:\n%s", turn, logs)
		}
	}
	requireHits(t, u, map[string]int{"sk-a1": 50, "sk-a2": 0, "sk-a3": 0, "sk-b1": 0, "sk-b2": 0})
}

// The caller's direct key beats the rule's pin: a healthy direct key serves on A with a1 never
// used, binding the route but no key; a direct key answering 500 is retried on itself, then the
// fallback runs on b1 (the direct key does not travel), and a fallback that served without the
// caller's key binds no route (plan row EK-10).
func TestScenarioDirectKeyBeatsTheRulesPin(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	client := scenarioClient(t, pinnedRuleAccount(u), &scenarioRouter{route: pinnedRule()}, kv)

	info, err := scenarioChatInfo(client, directKeyCtx("healthy"), "", "m")
	requireServed(t, info.Provider, err, provA)
	if info.Key != "header-provided" {
		t.Fatalf("A should serve on the caller's key, routing info %+v", info)
	}
	requireHits(t, u, map[string]int{"sk-caller": 1, "sk-a1": 0, "sk-a2": 0, "sk-a3": 0, "sk-b1": 0})
	requireSessionState(t, kv, "healthy", SessionStateKindRoute, "", "m", "prov-a/m")
	requireSessionState(t, kv, "healthy", SessionStateKindKey, provA, "m", "")

	u.answer("sk-caller", http.StatusInternalServerError)
	u.clearHits()
	info, err = scenarioChatInfo(client, directKeyCtx("failing"), "", "m")
	requireServed(t, info.Provider, err, provB)
	if !info.IsFallback || info.Key != "b1" {
		t.Fatalf("B should serve on its pinned b1 as the fallback, routing info %+v", info)
	}
	requireHits(t, u, map[string]int{"sk-caller": 3, "sk-a1": 0, "sk-a2": 0, "sk-a3": 0, "sk-b1": 1, "sk-b2": 0})
	requireSessionState(t, kv, "failing", SessionStateKindRoute, "", "m", "")
}

// The rule's fallback pinned to a disabled key: a1 answers 500 and is retried on itself, B's attempt
// fails key selection without reaching the upstream, no further fallback exists, and the request
// returns A's error, the primary's. The session had followed its binding to A, so the binding is
// dropped (plan row EK-16).
func TestScenarioPinnedFallbackKeyDisabled(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	account := pinnedRuleAccount(u)
	b1 := scenarioKey("b1", 1)
	b1.Enabled = schemas.Ptr(false)
	account.SetKeysForProvider(provB, []schemas.Key{b1, scenarioKey("b2", 1)})
	client := scenarioClient(t, account, &scenarioRouter{route: pinnedRule()}, kv)

	served, err := scenarioChat(client, sessionCtx("s"), "", "m")
	requireServed(t, served, err, provA)
	requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-a/m")

	u.answer("sk-a1", http.StatusInternalServerError)
	u.clearHits()
	ctx := sessionCtx("s")
	info, err := scenarioChatInfo(client, ctx, "", "m")
	requireStatus(t, err, http.StatusInternalServerError, "")
	if info.Provider != provA {
		t.Fatalf("the error should be A's, the primary's, routing info %+v", info)
	}
	requireHits(t, u, map[string]int{"sk-a1": 3, "sk-a2": 0, "sk-a3": 0, "sk-b1": 0, "sk-b2": 0})
	logs := routingLogs(ctx)
	for _, want := range []string{"Trying fallback 1/1: prov-b/m", "Fallback 1/1 pinned to provider key b1", "All 1 fallback(s) exhausted; returning primary error"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("the trail should show B's attempt on its pinned key failing (%q):\n%s", want, logs)
		}
	}
	requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "")
	if !strings.Contains(logs, "The provider this session followed for m failed") {
		t.Fatalf("the trail should report dropping the followed binding:\n%s", logs)
	}
}

// streamTurn sends one streamed chat turn and drains it, returning what the stream carried and the
// routing info of the attempt that answered.
func streamTurn(t *testing.T, client *Bifrost, ctx *schemas.BifrostContext) (content string, errs []string, info schemas.RoutingInfo) {
	t.Helper()
	stream, err := client.ChatCompletionStreamRequest(ctx, scenarioRequest("", "m", nil))
	if err != nil {
		t.Fatalf("the stream did not start: %s", err.GetErrorString())
	}
	var builder strings.Builder
	for chunk := range stream {
		if chunk.BifrostError != nil {
			if chunk.BifrostError.Error != nil {
				errs = append(errs, chunk.BifrostError.Error.Message)
			}
			continue
		}
		if chunk.BifrostChatResponse == nil {
			continue
		}
		info = chunk.BifrostChatResponse.ExtraFields.RoutingInfo
		for _, choice := range chunk.BifrostChatResponse.Choices {
			if choice.ChatStreamResponseChoice != nil && choice.ChatStreamResponseChoice.Delta != nil && choice.ChatStreamResponseChoice.Delta.Content != nil {
				builder.WriteString(*choice.ChatStreamResponseChoice.Delta.Content)
			}
		}
	}
	return builder.String(), errs, info
}

// Streams under the pinned rule. (a) a1 answers 500 before any chunk: it is retried on itself, then
// b1 serves the whole stream, the session binds B/m and b1, and the next streamed turn starts on
// B/b1 with A untouched. (b) a1 fails after its first chunk: nothing falls back, and the error
// reaches the caller after the content already sent (plan row EK-19).
func TestScenarioPinnedRuleOnStreams(t *testing.T) {
	t.Run("(a) a 500 before the first chunk falls back to b1", func(t *testing.T) {
		u := newScenarioUpstream(t)
		kv := newMockKVStore()
		client := scenarioClient(t, pinnedRuleAccount(u), &scenarioRouter{route: pinnedRule()}, kv)
		u.answer("sk-a1", http.StatusInternalServerError)

		content, errs, info := streamTurn(t, client, sessionCtx("s"))
		if len(errs) > 0 || content != "ok" {
			t.Fatalf("the rescued stream should carry the fallback's whole answer, content %q errors %v", content, errs)
		}
		if info.Provider != provB || info.Key != "b1" || !info.IsFallback {
			t.Fatalf("B should serve the stream on b1 as the fallback, routing info %+v", info)
		}
		requireHits(t, u, map[string]int{"sk-a1": 3, "sk-a2": 0, "sk-a3": 0, "sk-b1": 1, "sk-b2": 0})
		requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-b/m")
		requireSessionState(t, kv, "s", SessionStateKindKey, provB, "m", "b1")

		u.clearHits()
		content, errs, info = streamTurn(t, client, sessionCtx("s"))
		if len(errs) > 0 || content != "ok" {
			t.Fatalf("the second streamed turn should complete, content %q errors %v", content, errs)
		}
		if info.Provider != provB || info.Key != "b1" || info.IsFallback {
			t.Fatalf("the second turn should start on B/b1 as the primary, routing info %+v", info)
		}
		requireHits(t, u, map[string]int{"sk-a1": 0, "sk-b1": 1, "sk-b2": 0})
	})
	t.Run("(b) a failure after the first chunk reaches the caller", func(t *testing.T) {
		u := newScenarioUpstream(t)
		kv := newMockKVStore()
		client := scenarioClient(t, pinnedRuleAccount(u), &scenarioRouter{route: pinnedRule()}, kv)
		u.reply("sk-a1", scenarioReply{midStream: true})

		content, errs, _ := streamTurn(t, client, sessionCtx("s"))
		if content != "partial" {
			t.Fatalf("the caller should get A's partial content, got %q", content)
		}
		if len(errs) == 0 {
			t.Fatal("the failure after content never reached the caller")
		}
		requireHits(t, u, map[string]int{"sk-a1": 1, "sk-a2": 0, "sk-a3": 0, "sk-b1": 0, "sk-b2": 0})
	})
}

// providerRulePlugin stands in for a routing rule matching provider == A: a request that names A
// keeps A, pinned to a1, with B pinned to b1 as its fallback, as the routing plugin sets them for a
// matched rule.
type providerRulePlugin struct{}

// GetName implements schemas.LLMPlugin.
func (providerRulePlugin) GetName() string { return "provider-rule" }

// Cleanup implements schemas.LLMPlugin.
func (providerRulePlugin) Cleanup() error { return nil }

// PreRequestHook applies the rule to a request that named A.
func (providerRulePlugin) PreRequestHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) error {
	if provider, _, _ := req.GetRequestFields(); provider != provA {
		return nil
	}
	req.SetFallbacks([]schemas.Fallback{{Provider: provB, Model: "m", KeyID: "b1"}})
	ctx.SetValue(schemas.BifrostContextKeyRoutingPinnedAPIKeyID, "a1")
	return nil
}

// PreLLMHook implements schemas.LLMPlugin.
func (providerRulePlugin) PreLLMHook(_ *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	return req, nil, nil
}

// PostLLMHook implements schemas.LLMPlugin.
func (providerRulePlugin) PostLLMHook(_ *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	return resp, bifrostErr, nil
}

// A provider-prefixed request against a rule matching that provider: each turn retries a1 on its
// 500 three times and falls back to b1, the caller named A so no route binding is written, and the
// second turn starts at A again (plan row EK-20).
func TestScenarioProviderPrefixedRequestUnderThePinnedRule(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	account := pinnedRuleAccount(u)
	client, initErr := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewDefaultLogger(schemas.LogLevelError), KVStore: kv, LLMPlugins: []schemas.LLMPlugin{providerRulePlugin{}}})
	if initErr != nil {
		t.Fatalf("Init: %v", initErr)
	}
	t.Cleanup(client.Shutdown)
	u.answer("sk-a1", http.StatusInternalServerError)
	for turn := 1; turn <= 2; turn++ {
		u.clearHits()
		info, err := scenarioChatInfo(client, sessionCtx("s"), provA, "m")
		requireServed(t, info.Provider, err, provB)
		if !info.IsFallback || info.Key != "b1" {
			t.Fatalf("turn %d should be served by B on b1 as the fallback, routing info %+v", turn, info)
		}
		requireHits(t, u, map[string]int{"sk-a1": 3, "sk-a2": 0, "sk-a3": 0, "sk-b1": 1, "sk-b2": 0})
		requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "")
	}
}

// A caller's pin does not rebind the session's key: unpinned turns bind a1, a turn pinned to a2 is
// served on a2 and leaves the binding on a1, and with the weights moved so a free pick would land on
// a3 the next unpinned turn is back on a1 (plan row KH-12).
func TestScenarioCallerPinLeavesTheSessionsKey(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	account := scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{provA: {scenarioKey("a1", 1), scenarioKey("a2", 0), scenarioKey("a3", 0)}})
	client := scenarioClient(t, account, nil, kv)
	for range 2 {
		served, err := scenarioChat(client, sessionCtx("s"), provA, "m")
		requireServed(t, served, err, provA)
	}
	requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "a1")

	u.clearHits()
	info, err := scenarioChatInfo(client, pinCtx("s", "a2"), provA, "m")
	requireServed(t, info.Provider, err, provA)
	if info.Key != "a2" {
		t.Fatalf("the pinned turn should be served on a2, routing info %+v", info)
	}
	requireHits(t, u, map[string]int{"sk-a1": 0, "sk-a2": 1, "sk-a3": 0})
	requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "a1")

	// From here a free pick lands on a3; only the binding keeps the session on a1.
	account.SetKeysForProvider(provA, []schemas.Key{scenarioKey("a1", 0), scenarioKey("a2", 0), scenarioKey("a3", 1)})
	u.clearHits()
	ctx := sessionCtx("s")
	served, err := scenarioChat(client, ctx, provA, "m")
	requireServed(t, served, err, provA)
	requireHits(t, u, map[string]int{"sk-a1": 1, "sk-a2": 0, "sk-a3": 0})
	if !strings.Contains(routingLogs(ctx), "Session reused key a1 for prov-a/m") {
		t.Fatalf("the unpinned turn should reuse the session's a1:\n%s", routingLogs(ctx))
	}
}

// A session bound to B, the rule's primary, and a caller pin on a2, a key of A, the rule's fallback:
// the session keeps B first, the pin fails key selection on B with no upstream call, A serves as the
// fallback on a free pick without the pin, and the session drops B and rebinds to A and the key that
// served (plan row KH-14).
func TestScenarioCallerPinOnTheFallbacksKeyUnderABoundSession(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	// a2 weighs 0, so a free pick on A never lands on it; only a carried pin would.
	client := scenarioClient(t, scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{
		provA: {scenarioKey("a1", 1), scenarioKey("a2", 0), scenarioKey("a3", 1)},
		provB: {scenarioKey("b1", 1), scenarioKey("b2", 1)},
	}), &scenarioRouter{route: chainOf(provB, provA)}, kv)
	served, err := scenarioChat(client, sessionCtx("s"), "", "m")
	requireServed(t, served, err, provB)
	requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-b/m")

	u.clearHits()
	ctx := pinCtx("s", "a2")
	info, err := scenarioChatInfo(client, ctx, "", "m")
	requireServed(t, info.Provider, err, provA)
	if !info.IsFallback || info.PrimaryProvider == nil || *info.PrimaryProvider != provB || info.Key == "a2" {
		t.Fatalf("A should serve as B's fallback on a free pick, not the caller's a2; routing info %+v", info)
	}
	// Fork rule (TXE-5086): an explicit key selector holds the request on the provider routing
	// chose, so B stays first because the caller's selector is honoured there, not because the
	// session's binding is consulted. B holds no a2, so the attempt ends at key selection.
	if !strings.Contains(routingLogs(ctx), "Request carries the caller's explicit key id for prov-b, so the session does not move it") {
		t.Fatalf("the caller's key selector should keep B first:\n%s", routingLogs(ctx))
	}
	requireHits(t, u, map[string]int{"sk-b1": 0, "sk-b2": 0, "sk-a2": 0, "sk-" + info.Key: 1})
	// The session was not consulted for this turn, so its route binding stays on B, which routing
	// also puts first.
	requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-b/m")
	requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", info.Key)
}

// A session bound to A, then sends the caller's key, which A refuses: each turn tries the key on A
// once, B serves on b1 without the caller's key, B is not bound, and the second turn starts on A
// again (plan row DK-09, under the fork's direct-key rule).
func TestScenarioDirectKeyRescuedByTheFallbackDropsTheBinding(t *testing.T) {
	uA, uB := newScenarioUpstream(t), newScenarioUpstream(t)
	kv := newMockKVStore()
	client := scenarioClient(t, directKeyAccount(uA, uB), &scenarioRouter{route: chainOf(provA, provB)}, kv)
	served, err := scenarioChat(client, sessionCtx("s"), "", "m")
	requireServed(t, served, err, provA)
	requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-a/m")

	uA.answer("sk-caller", http.StatusUnauthorized)
	for turn := 1; turn <= 2; turn++ {
		uA.clearHits()
		uB.clearHits()
		ctx := directKeyCtx("s")
		info, err := scenarioChatInfo(client, ctx, "", "m")
		requireServed(t, info.Provider, err, provB)
		if !info.IsFallback || info.Key != "b1" {
			t.Fatalf("turn %d should be served by B on b1 as the fallback, routing info %+v", turn, info)
		}
		requireHits(t, uA, map[string]int{"sk-caller": 1, "sk-a1": 0, "sk-a2": 0})
		requireHits(t, uB, map[string]int{"sk-caller": 0, "sk-b1": 1})
		// Fork rule (TXE-5086): a direct key holds the request on the provider routing chose
		// without consulting the session, so the binding this turn never followed stays; it names
		// the provider routing puts first anyway. The fallback that served is still not bound.
		requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-a/m")
		if !strings.Contains(routingLogs(ctx), "Request carries the caller's direct key for prov-a, so the session does not move it") {
			t.Fatalf("turn %d should say the caller's direct key held the route:\n%s", turn, routingLogs(ctx))
		}
		if !strings.Contains(routingLogs(ctx), "without the caller's own key") {
			t.Fatalf("turn %d should say the fallback served without the caller's key:\n%s", turn, routingLogs(ctx))
		}
	}
}

// failureReplies are OpenAI-shaped answers for the failure classes the upstream's default bodies do
// not produce, keyed by the plan's name for each.
var failureReplies = map[string]scenarioReply{
	"402 quota":        {status: http.StatusPaymentRequired, body: `{"error":{"message":"You exceeded your current quota, please check your plan and billing details.","type":"insufficient_quota","code":"insufficient_quota"}}`},
	"429 quota":        {status: http.StatusTooManyRequests, body: `{"error":{"message":"You exceeded your current quota, please check your plan and billing details.","type":"insufficient_quota","code":"insufficient_quota"}}`},
	"404 model":        {status: http.StatusNotFound, body: "{\"error\":{\"message\":\"The model `m` does not exist or you do not have access to it.\",\"type\":\"invalid_request_error\",\"code\":\"model_not_found\"}}"},
	"410 retired":      {status: http.StatusGone, body: `{"error":{"message":"The model has been deprecated and is no longer available.","type":"invalid_request_error","code":"model_deprecated"}}`},
	"403 region":       {status: http.StatusForbidden, body: `{"error":{"message":"Country, region, or territory not supported","type":"request_forbidden","code":"unsupported_country_region_territory"}}`},
	"400 caller fault": {status: http.StatusBadRequest, body: `{"error":{"message":"Invalid value for 'temperature': must be at most 2.","type":"invalid_request_error","param":"temperature","code":"invalid_value"}}`},
}

// setMaxRetries sets a provider's max_retries in the account, as an operator editing its network
// config would; a running client picks the change up on UpdateProvider.
func setMaxRetries(account *MockAccount, provider schemas.ModelProvider, n int) {
	account.mu.Lock()
	defer account.mu.Unlock()
	account.configs[provider].NetworkConfig.MaxRetries = n
}

// sessionState reads one of a session's bindings: its route for model (provider "") or its key on
// provider for model.
func sessionState(kv schemas.KVStore, session, kind string, provider schemas.ModelProvider, model string) (string, bool) {
	return SessionStateString(kv, SessionStateKey(sessionCtx(session), kind, string(provider), model))
}

// bindSession writes one of a session's bindings directly, as earlier turns would have left it.
func bindSession(t *testing.T, kv schemas.KVStore, session, kind string, provider schemas.ModelProvider, model, value string) {
	t.Helper()
	if err := kv.SetWithTTL(SessionStateKey(sessionCtx(session), kind, string(provider), model), value, time.Hour); err != nil {
		t.Fatalf("binding the session: %v", err)
	}
}

// requireSessionState fails the test unless the binding holds want, or is absent when want is "".
func requireSessionState(t *testing.T, kv schemas.KVStore, session, kind string, provider schemas.ModelProvider, model, want string) {
	t.Helper()
	got, found := sessionState(kv, session, kind, provider, model)
	if want == "" && found {
		t.Fatalf("the session's %s binding for %s/%s should be gone, holds %q", kind, provider, model, got)
	}
	if want != "" && got != want {
		t.Fatalf("the session's %s binding for %s/%s holds %q, want %q", kind, provider, model, got, want)
	}
}

// pinCtx is a context for session (none when empty) whose caller pins keyID with x-bf-api-key-id.
func pinCtx(session, keyID string) *schemas.BifrostContext {
	ctx := sessionCtx(session)
	ctx.SetValue(schemas.BifrostContextKeyAPIKeyID, keyID)
	return ctx
}

// directKeyCtx is a context for session (none when empty) that carries the caller's own key, whose
// value the upstream sees as the token "sk-caller".
func directKeyCtx(session string) *schemas.BifrostContext {
	ctx := sessionCtx(session)
	ctx.SetValue(schemas.BifrostContextKeyDirectKey, schemas.Key{ID: "header-provided", Name: "header-provided", Value: *schemas.NewSecretVar("sk-caller"), Weight: 1})
	return ctx
}

// routingLogs joins the routing engine log messages a request left on ctx, for substring checks.
func routingLogs(ctx *schemas.BifrostContext) string {
	var lines []string
	for _, entry := range ctx.GetRoutingEngineLogs() {
		lines = append(lines, entry.Engine+": "+entry.Message)
	}
	return strings.Join(lines, "\n")
}

// trailKeys lists the key each upstream call of an attempt trail went to.
func trailKeys(trail []schemas.KeyAttemptRecord) []string {
	keys := make([]string, len(trail))
	for i, record := range trail {
		keys[i] = record.KeyID
	}
	return keys
}

// requireClass fails the test unless every record of the trail carries class.
func requireClass(t *testing.T, trail []schemas.KeyAttemptRecord, class schemas.FailureClass) {
	t.Helper()
	for i, record := range trail {
		if record.FailureClass != class {
			t.Fatalf("attempt %d on %s was classed %q, want %q (trail %+v)", i, record.KeyID, record.FailureClass, class, trail)
		}
	}
}

// requireStatus fails the test unless the request failed with status, and, when errType is given,
// with that error type.
func requireStatus(t *testing.T, err *schemas.BifrostError, status int, errType string) {
	t.Helper()
	if err == nil {
		t.Fatalf("the request was served, want a %d", status)
	}
	if err.StatusCode == nil || *err.StatusCode != status {
		t.Fatalf("the request failed with status %v (%s), want %d", err.StatusCode, err.GetErrorString(), status)
	}
	if errType != "" && (err.Error == nil || err.Error.Type == nil || *err.Error.Type != errType) {
		t.Fatalf("the request failed with %q, want type %q", err.GetErrorString(), errType)
	}
}

// A rule target pinned to one key sends every request to that key, with healthy siblings beside it
// (plan row RR-07).
func TestScenarioRulePinnedKeyIsTheOnlyKeyUsed(t *testing.T) {
	u := newScenarioUpstream(t)
	client := scenarioClient(t, pinnedRuleAccount(u), &scenarioRouter{route: fixedRoute(schemas.Fallback{Provider: provA, Model: "m", KeyID: "a2"})}, nil)
	for range 30 {
		served, err := scenarioChat(client, sessionCtx(""), "", "m")
		requireServed(t, served, err, provA)
	}
	requireHits(t, u, map[string]int{"sk-a1": 0, "sk-a2": 30, "sk-a3": 0})
}

// pinBackoff is the initial retry backoff the transient pinned-key cases run with, long enough that
// a retry sent without waiting for it cannot pass for one that did.
const pinBackoff = 40 * time.Millisecond

// requireBackoff fails the test unless each retry in arrivals came after the backoff core owes it:
// retry n waits initial×2^(n-1) less at most 20% jitter.
func requireBackoff(t *testing.T, arrivals []time.Time, initial time.Duration) {
	t.Helper()
	for n := 1; n < len(arrivals); n++ {
		floor := time.Duration(float64(initial*time.Duration(1<<(n-1))) * 0.8)
		if gap := arrivals[n].Sub(arrivals[n-1]); gap < floor {
			t.Fatalf("retry %d came %s after the attempt before it, want at least the %s backoff", n, gap, floor)
		}
	}
}

// A pinned key, whether a rule's target pinned it or the caller sent x-bf-api-key-id, has nothing
// behind it: a transient error and a rate limit are retried on the pin and returned, and a rejected
// key is tried once. Within the retry budget that rejection becomes 502 upstream_credentials_exhausted;
// with no retries it is the provider's own 401. The transient retries wait out the backoff between
// attempts (plan rows RR-08, RR-09, RR-10 for the rule's pin and KH-02, KH-05, KH-04 for the
// caller's; one subtest per row and case, named after the row).
func TestScenarioPinnedKeyFailuresStayOnThePin(t *testing.T) {
	type pinSource struct {
		name  string
		route func() (schemas.Fallback, []schemas.Fallback)
		ctx   func() *schemas.BifrostContext
		named schemas.ModelProvider
		rows  []string // the plan row of each case below, in order
	}
	sources := []pinSource{
		{name: "rule pin", route: fixedRoute(schemas.Fallback{Provider: provA, Model: "m", KeyID: "a2"}), ctx: func() *schemas.BifrostContext { return sessionCtx("") }, rows: []string{"RR-08", "RR-09", "RR-10", "RR-10"}},
		{name: "caller pin", ctx: func() *schemas.BifrostContext { return pinCtx("", "a2") }, named: provA, rows: []string{"KH-02", "KH-05", "KH-04", "KH-04"}},
	}
	for _, source := range sources {
		for i, tc := range []struct {
			name       string
			reply      scenarioReply
			maxRetries int
			hits       int
			status     int
			errType    string
			class      schemas.FailureClass
		}{
			{name: "transient 500", reply: scenarioReply{status: http.StatusInternalServerError, body: `{"error":{"message":"The server had an error","type":"server_error"}}`}, maxRetries: 2, hits: 3, status: 500, class: schemas.FailureClassTransient},
			{name: "rate limit 429", reply: scenarioReply{status: http.StatusTooManyRequests, body: `{"error":{"message":"Rate limit reached for requests","type":"requests","code":"rate_limit_exceeded"}}`, header: map[string]string{"Retry-After": "7"}}, maxRetries: 2, hits: 3, status: 429, class: schemas.FailureClassRateLimit},
			{name: "rejected 401 within the budget", reply: scenarioReply{status: http.StatusUnauthorized, body: `{"error":{"message":"Incorrect API key provided","type":"invalid_request_error","code":"invalid_api_key"}}`}, maxRetries: 2, hits: 1, status: 502, errType: "upstream_credentials_exhausted", class: schemas.FailureClassCredential},
			{name: "rejected 401 with no retries", reply: scenarioReply{status: http.StatusUnauthorized, body: `{"error":{"message":"Incorrect API key provided","type":"invalid_request_error","code":"invalid_api_key"}}`}, maxRetries: 0, hits: 1, status: 401, class: schemas.FailureClassCredential},
		} {
			t.Run(source.rows[i]+" "+source.name+"/"+tc.name, func(t *testing.T) {
				u := newScenarioUpstream(t)
				account := pinnedRuleAccount(u)
				setMaxRetries(account, provA, tc.maxRetries)
				if tc.class == schemas.FailureClassTransient {
					// A backoff long enough to measure: retry n waits initial×2^(n-1), give or take 20%.
					account.configs[provA].NetworkConfig.RetryBackoffInitial = pinBackoff
					account.configs[provA].NetworkConfig.RetryBackoffMax = time.Second
				}
				router := &scenarioRouter{route: source.route}
				client := scenarioClient(t, account, router, nil)
				u.reply("sk-a2", tc.reply)

				_, err := scenarioChat(client, source.ctx(), source.named, "m")
				requireStatus(t, err, tc.status, tc.errType)
				requireHits(t, u, map[string]int{"sk-a1": 0, "sk-a2": tc.hits, "sk-a3": 0, "sk-b1": 0, "sk-b2": 0})
				if tc.class == schemas.FailureClassTransient {
					requireBackoff(t, u.arrivalsOf("sk-a2"), pinBackoff)
				}
				attempts := router.takeAttempts()
				if len(attempts) != 1 {
					t.Fatalf("recorded %d provider attempts, want 1", len(attempts))
				}
				if keys := trailKeys(attempts[0].trail); len(keys) != tc.hits || strings.Count(strings.Join(keys, ","), "a2") != tc.hits {
					t.Fatalf("attempt trail %v, want a2 ×%d", keys, tc.hits)
				}
				requireClass(t, attempts[0].trail, tc.class)
				if tc.reply.header != nil {
					if err.ExtraFields.RetryAfter != 7000 {
						t.Fatalf("the 429 came back with retry hint %dms, want the provider's 7000ms", err.ExtraFields.RetryAfter)
					}
				}
			})
		}
	}
}

// A rule's key pin takes the primary attempt over from the caller's x-bf-api-key-id, and with a rule
// pin present the caller's pin does not hold the chain still: a session the rule's fallback served
// starts there, whatever key the caller pins (plan row EK-09).
func TestScenarioRulePinBeatsTheCallersKeyPin(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	client := scenarioClient(t, pinnedRuleAccount(u), &scenarioRouter{route: pinnedRule()}, kv)
	for range 5 {
		served, err := scenarioChat(client, pinCtx("s", "a2"), "", "m")
		requireServed(t, served, err, provA)
	}
	requireHits(t, u, map[string]int{"sk-a1": 5, "sk-a2": 0, "sk-a3": 0})

	// a1 fails once: the rule's fallback serves on its own pin, and the session moves to it.
	u.answer("sk-a1", http.StatusInternalServerError)
	u.clearHits()
	served, err := scenarioChat(client, pinCtx("s", "a2"), "", "m")
	requireServed(t, served, err, provB)
	requireHits(t, u, map[string]int{"sk-a1": 3, "sk-a2": 0, "sk-b1": 1})
	requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-b/m")

	// a1 is healthy again, and the caller still pins a2, a key of the rule's target. The session
	// still starts on B: only a caller pin with no rule pin beside it keeps the target first.
	u.heal("sk-a1")
	u.clearHits()
	served, err = scenarioChat(client, pinCtx("s", "a2"), "", "m")
	requireServed(t, served, err, provB)
	requireHits(t, u, map[string]int{"sk-a1": 0, "sk-a2": 0, "sk-b1": 1})
}

// A request on the caller's own key stays on that key whatever it answers: a transient error and a
// rate limit are retried on it and returned, and the pool is never touched. Sent with
// x-bf-api-key-id as well, the direct key still wins (plan rows DK-03, DK-04, DK-13).
func TestScenarioDirectKeyFailuresStayOnTheCallersKey(t *testing.T) {
	keys := map[schemas.ModelProvider][]schemas.Key{provA: {scenarioKey("a1", 1), scenarioKey("a2", 1)}}
	t.Run("transient 500", func(t *testing.T) {
		u := newScenarioUpstream(t)
		client := scenarioClient(t, scenarioAccount(u, keys), nil, nil)
		u.answer("sk-caller", http.StatusInternalServerError)
		_, err := scenarioChat(client, directKeyCtx(""), provA, "m")
		requireStatus(t, err, 500, "")
		requireHits(t, u, map[string]int{"sk-caller": 3, "sk-a1": 0, "sk-a2": 0})
	})
	t.Run("rate limit 429", func(t *testing.T) {
		u := newScenarioUpstream(t)
		client := scenarioClient(t, scenarioAccount(u, keys), nil, nil)
		u.answer("sk-caller", http.StatusTooManyRequests)
		_, err := scenarioChat(client, directKeyCtx(""), provA, "m")
		requireStatus(t, err, 429, "")
		requireHits(t, u, map[string]int{"sk-caller": 3, "sk-a1": 0, "sk-a2": 0})
	})
	t.Run("with x-bf-api-key-id", func(t *testing.T) {
		u := newScenarioUpstream(t)
		client := scenarioClient(t, scenarioAccount(u, keys), nil, nil)
		ctx := directKeyCtx("")
		ctx.SetValue(schemas.BifrostContextKeyAPIKeyID, "a2")
		served, err := scenarioChat(client, ctx, provA, "m")
		requireServed(t, served, err, provA)
		requireHits(t, u, map[string]int{"sk-caller": 1, "sk-a1": 0, "sk-a2": 0})
	})
}

// A direct-key turn neither reads nor writes the session's key binding on its provider: the turn
// after it is back on the bound key, though a free pick would now land elsewhere (plan row DK-10).
func TestScenarioDirectKeyLeavesTheSessionsKeyBinding(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	account := scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{provA: {scenarioKey("a1", 0), scenarioKey("a2", 1)}})
	client := scenarioClient(t, account, nil, kv)
	served, err := scenarioChat(client, sessionCtx("s"), provA, "m")
	requireServed(t, served, err, provA)
	requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "a2")

	// From here a free pick lands on a1; only the binding keeps the session on a2.
	account.SetKeysForProvider(provA, []schemas.Key{scenarioKey("a1", 1), scenarioKey("a2", 0)})
	u.clearHits()
	ctx := directKeyCtx("s")
	served, err = scenarioChat(client, ctx, provA, "m")
	requireServed(t, served, err, provA)
	requireHits(t, u, map[string]int{"sk-caller": 1, "sk-a1": 0, "sk-a2": 0})
	if logs := routingLogs(ctx); strings.Contains(logs, "Session reused key") || strings.Contains(logs, "no longer eligible") {
		t.Fatalf("the direct-key turn consulted the session's key binding:\n%s", logs)
	}
	requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "a2")

	served, err = scenarioChat(client, sessionCtx("s"), provA, "m")
	requireServed(t, served, err, provA)
	requireHits(t, u, map[string]int{"sk-a1": 0, "sk-a2": 1})
}

// A bare turn served on the caller's key by the primary binds the session's route but no key, so the
// next turn without a direct key starts on the same provider and picks a pool key normally, with no
// stale key binding to drop (plan row DK-08).
func TestScenarioDirectKeyServedTurnBindsTheRouteOnly(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	client := scenarioClient(t, scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{
		provA: {scenarioKey("a1", 1), scenarioKey("a2", 1)},
		provB: {scenarioKey("b1", 1), scenarioKey("b2", 1)},
	}), &scenarioRouter{route: func() (schemas.Fallback, []schemas.Fallback) {
		a, b := schemas.Fallback{Provider: provA, Model: "m"}, schemas.Fallback{Provider: provB, Model: "m"}
		if rand.IntN(2) == 0 {
			a, b = b, a
		}
		return a, []schemas.Fallback{b}
	}}, kv)
	for i := range 10 {
		session := fmt.Sprintf("s-%d", i)
		first, err := scenarioChat(client, directKeyCtx(session), "", "m")
		if err != nil {
			t.Fatalf("direct-key turn failed: %s", err.GetErrorString())
		}
		requireSessionState(t, kv, session, SessionStateKindRoute, "", "m", string(first)+"/m")
		requireSessionState(t, kv, session, SessionStateKindKey, first, "m", "")

		ctx := sessionCtx(session)
		served, err := scenarioChat(client, ctx, "", "m")
		requireServed(t, served, err, first)
		if logs := routingLogs(ctx); strings.Contains(logs, "no longer eligible") {
			t.Fatalf("the turn after the direct-key turn found a stale key binding:\n%s", logs)
		}
		if bound, found := sessionState(kv, session, SessionStateKindKey, first, "m"); !found || bound == "header-provided" {
			t.Fatalf("the pool turn should bind a pool key, got %q", bound)
		}
	}
}

// A session's key refused for good, by any permanent per-key class, is tried once; the attempt is
// granted back, a sibling serves, and the session rebinds to it. At max_retries 0 the sibling's
// attempt can only be the granted one, so the grant is shown there as well as within a retry budget
// (plan row KS-06).
func TestScenarioSessionKeyRefusedForGoodRebinds(t *testing.T) {
	for _, name := range []string{"404 model", "429 quota", "410 retired", "403 region"} {
		for _, maxRetries := range []int{0, 2} {
			t.Run(fmt.Sprintf("%s at max_retries %d", name, maxRetries), func(t *testing.T) {
				u := newScenarioUpstream(t)
				kv := newMockKVStore()
				router := &scenarioRouter{}
				account := pinnedRuleAccount(u)
				setMaxRetries(account, provA, maxRetries)
				client := scenarioClient(t, account, router, kv)
				bindSession(t, kv, "s", SessionStateKindKey, provA, "m", "a1")
				u.reply("sk-a1", failureReplies[name])

				served, err := scenarioChat(client, sessionCtx("s"), provA, "m")
				requireServed(t, served, err, provA)
				keys := trailKeys(router.takeAttempts()[0].trail)
				if len(keys) != 2 || keys[0] != "a1" || keys[1] == "a1" {
					t.Fatalf("attempt trail %v, want a1 once and then a sibling", keys)
				}
				requireHits(t, u, map[string]int{"sk-a1": 1, "sk-" + keys[1]: 1})
				requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", keys[1])
			})
		}
	}
}

// With max_retries 0 and a fresh session, a rate limit on the first pick is not retried, so a
// multi-key pool returns the 429 with no sibling tried and nothing bound; a refused key is walked
// past by the one granted attempt, a sibling serves, and the session binds the sibling. a2 and a3
// weigh 0 so the first pick is a1 (plan row KS-07; one subtest per case).
func TestScenarioZeroRetriesStillWalksDeadKeys(t *testing.T) {
	keys := map[schemas.ModelProvider][]schemas.Key{provA: {scenarioKey("a1", 1), scenarioKey("a2", 0), scenarioKey("a3", 0)}}
	setup := func(t *testing.T) (*scenarioUpstream, *mockKVStore, *scenarioRouter, *Bifrost) {
		u := newScenarioUpstream(t)
		kv := newMockKVStore()
		router := &scenarioRouter{}
		account := scenarioAccount(u, keys)
		setMaxRetries(account, provA, 0)
		return u, kv, router, scenarioClient(t, account, router, kv)
	}
	t.Run("(a) a1 answers 429", func(t *testing.T) {
		u, kv, router, client := setup(t)
		u.answer("sk-a1", http.StatusTooManyRequests)
		_, err := scenarioChat(client, sessionCtx("s"), provA, "m")
		requireStatus(t, err, http.StatusTooManyRequests, "")
		requireHits(t, u, map[string]int{"sk-a1": 1, "sk-a2": 0, "sk-a3": 0})
		if keys := trailKeys(router.takeAttempts()[0].trail); len(keys) != 1 || keys[0] != "a1" {
			t.Fatalf("attempt trail %v, want a1 alone", keys)
		}
		requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "")
	})
	t.Run("(b) a1 answers 401", func(t *testing.T) {
		u, kv, router, client := setup(t)
		u.answer("sk-a1", http.StatusUnauthorized)
		served, err := scenarioChat(client, sessionCtx("s"), provA, "m")
		requireServed(t, served, err, provA)
		keys := trailKeys(router.takeAttempts()[0].trail)
		if len(keys) != 2 || keys[0] != "a1" || keys[1] == "a1" {
			t.Fatalf("attempt trail %v, want a1 once and then a sibling", keys)
		}
		requireHits(t, u, map[string]int{"sk-a1": 1, "sk-" + keys[1]: 1})
		requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", keys[1])
	})
}

// Every key of A refuses the credential: each is tried exactly once, none twice, and nothing is
// bound. At max_retries 2 the three keys walked exceed the budget, so the provider's own 401 comes
// back; at max_retries 5 they fit within it, so the request ends as 502
// upstream_credentials_exhausted (plan row KS-08; one subtest per budget).
func TestScenarioEveryKeyRefusedIsTriedOnce(t *testing.T) {
	for _, tc := range []struct {
		maxRetries int
		status     int
		errType    string
	}{
		{maxRetries: 2, status: http.StatusUnauthorized},
		{maxRetries: 5, status: http.StatusBadGateway, errType: "upstream_credentials_exhausted"},
	} {
		t.Run(fmt.Sprintf("max_retries %d", tc.maxRetries), func(t *testing.T) {
			u := newScenarioUpstream(t)
			kv := newMockKVStore()
			router := &scenarioRouter{}
			account := pinnedRuleAccount(u)
			setMaxRetries(account, provA, tc.maxRetries)
			client := scenarioClient(t, account, router, kv)
			for _, token := range []string{"sk-a1", "sk-a2", "sk-a3"} {
				u.answer(token, http.StatusUnauthorized)
			}
			_, err := scenarioChat(client, sessionCtx("s"), provA, "m")
			requireStatus(t, err, tc.status, tc.errType)
			requireHits(t, u, map[string]int{"sk-a1": 1, "sk-a2": 1, "sk-a3": 1})
			if keys := trailKeys(router.takeAttempts()[0].trail); len(keys) != 3 {
				t.Fatalf("attempt trail %v, want each of the three keys once", keys)
			}
			requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "")
			if n := len(kv.data); n != 0 {
				t.Fatalf("a request every key refused wrote %d session entries", n)
			}
		})
	}
}

// Before a session has a key, a rate limit on the first pick rotates to another key within the same
// request, and the session binds to the key that served, never the one that refused (plan row KS-02).
func TestScenarioRateLimitBeforeABindingRotates(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	router := &scenarioRouter{}
	client := scenarioClient(t, pinnedRuleAccount(u), router, kv)
	u.answer("sk-a1", http.StatusTooManyRequests)
	rotated := false
	for i := 0; i < 200 && !rotated; i++ {
		session := fmt.Sprintf("s-%d", i)
		served, err := scenarioChat(client, sessionCtx(session), provA, "m")
		requireServed(t, served, err, provA)
		trail := router.takeAttempts()[0].trail
		bound, _ := sessionState(kv, session, SessionStateKindKey, provA, "m")
		if bound == "a1" || bound != trail[len(trail)-1].KeyID {
			t.Fatalf("the session bound %q; the key that served was %s", bound, trail[len(trail)-1].KeyID)
		}
		if trail[0].KeyID != "a1" {
			continue
		}
		rotated = true
		if len(trail) != 2 || trail[0].FailureClass != schemas.FailureClassRateLimit || !trail[0].TriggeredRotation || trail[1].KeyID == "a1" {
			t.Fatalf("a rate limit on the first pick should rotate once, trail %+v", trail)
		}
	}
	if !rotated {
		t.Fatal("no request's first pick landed on a1 in 200 tries")
	}
}

// A session's key that stops serving the model is dropped, and the sibling that serves becomes the
// binding (plan row KS-11).
func TestScenarioBoundKeyThatLeavesTheModelIsReplaced(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	account := pinnedRuleAccount(u)
	client := scenarioClient(t, account, nil, kv)
	bindSession(t, kv, "s", SessionStateKindKey, provA, "m", "a1")
	a1 := scenarioKey("a1", 1)
	a1.Models = schemas.WhiteList{"m2"}
	account.SetKeysForProvider(provA, []schemas.Key{a1, scenarioKey("a2", 1), scenarioKey("a3", 1)})

	ctx := sessionCtx("s")
	served, err := scenarioChat(client, ctx, provA, "m")
	requireServed(t, served, err, provA)
	if !strings.Contains(routingLogs(ctx), "is no longer eligible") {
		t.Fatalf("the stale key binding should be reported:\n%s", routingLogs(ctx))
	}
	bound, _ := sessionState(kv, "s", SessionStateKindKey, provA, "m")
	if bound != "a2" && bound != "a3" {
		t.Fatalf("the session should rebind to the sibling that served, holds %q", bound)
	}
	requireHits(t, u, map[string]int{"sk-a1": 0, "sk-" + bound: 1})
}

// Keys a4 and a5 added to a provider after a session bound a1 leave the session on a1 for ten turns,
// while new sessions pick among all of them (plan row KS-12).
func TestScenarioKeysAddedDuringASession(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	account := pinnedRuleAccount(u)
	client := scenarioClient(t, account, nil, kv)
	bindSession(t, kv, "s", SessionStateKindKey, provA, "m", "a1")
	bound := "a1"

	account.SetKeysForProvider(provA, []schemas.Key{scenarioKey("a1", 1), scenarioKey("a2", 1), scenarioKey("a3", 1), scenarioKey("a4", 1), scenarioKey("a5", 1)})
	u.clearHits()
	for range 10 {
		served, err := scenarioChat(client, sessionCtx("s"), provA, "m")
		requireServed(t, served, err, provA)
	}
	requireHits(t, u, map[string]int{"sk-" + bound: 10})
	requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", bound)

	// Thirty new sessions all missing the two new keys happens once in about five million runs.
	u.clearHits()
	for i := range 30 {
		served, err := scenarioChat(client, sessionCtx(fmt.Sprintf("new-%d", i)), provA, "m")
		requireServed(t, served, err, provA)
	}
	if u.count("sk-a4")+u.count("sk-a5") == 0 {
		t.Fatal("no new session used a key added during the first session")
	}
}

// A provider with one key has nothing to choose, so the session's key level is not consulted on its
// turns. Those turns still write a key binding to the one key, once (set if absent), and a later turn
// on the single key does not consult it, so it is never refreshed. Once a second key is added, the
// session stays on that first key, as KS-12 has a session stay on its key when keys are added (plan
// row KS-13).
func TestScenarioSingleKeyProviderSkipsTheKeyLevel(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	account := scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{provC: {scenarioKey("c1", 1)}})
	client := scenarioClient(t, account, nil, kv)
	for range 3 {
		ctx := sessionCtx("s")
		served, err := scenarioChat(client, ctx, provC, "m")
		requireServed(t, served, err, provC)
		if logs := routingLogs(ctx); strings.Contains(logs, "Session reused key") || strings.Contains(logs, "no longer eligible") {
			t.Fatalf("a single-key provider consulted the session's key binding:\n%s", logs)
		}
	}

	if bound, found := sessionState(kv, "s", SessionStateKindKey, provC, "m"); !found || bound != "c1" {
		t.Fatalf("the single-key turns should bind the session to c1, got %q (found %v)", bound, found)
	}

	account.SetKeysForProvider(provC, []schemas.Key{scenarioKey("c1", 1), scenarioKey("c2", 1)})
	u.clearHits()
	for range 5 {
		served, err := scenarioChat(client, sessionCtx("s"), provC, "m")
		requireServed(t, served, err, provC)
	}
	if bound, found := sessionState(kv, "s", SessionStateKindKey, provC, "m"); !found || bound != "c1" {
		t.Fatalf("after c2 is added the session should still hold c1, got %q (found %v)", bound, found)
	}
	// A free pick would leave c1 for c2 at least once in five turns 31 times in 32.
	requireHits(t, u, map[string]int{"sk-c1": 5, "sk-c2": 0})
}

// A session's key removed from its provider is dropped on the next turn, and the session rebinds to
// the key that served, whether one key or several are left. Added back, the removed key does not
// take the session back: it stays on the key it rebound to, though a free pick would land on the
// returning key (plan row KS-22; one subtest per pool size).
func TestScenarioSessionKeyRemovedThenAddedBack(t *testing.T) {
	for _, tc := range []struct {
		name string
		left []string // the keys left once a2 is removed
	}{
		{"one key left", []string{"a1"}},
		{"two keys left", []string{"a1", "a3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newScenarioUpstream(t)
			kv := newMockKVStore()
			all := append([]string{"a2"}, tc.left...)
			keysOf := func(names []string, weightOf func(string) float64) []schemas.Key {
				keys := make([]schemas.Key, 0, len(names))
				for _, name := range names {
					keys = append(keys, scenarioKey(name, weightOf(name)))
				}
				return keys
			}
			even := func(string) float64 { return 1 }
			account := scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{provA: keysOf(all, even)})
			client := scenarioClient(t, account, nil, kv)
			bindSession(t, kv, "s", SessionStateKindKey, provA, "m", "a2")

			account.SetKeysForProvider(provA, keysOf(tc.left, even))
			ctx := sessionCtx("s")
			served, err := scenarioChat(client, ctx, provA, "m")
			requireServed(t, served, err, provA)
			if !strings.Contains(routingLogs(ctx), "no longer eligible") {
				t.Fatalf("the removed key's binding should be reported as dropped:\n%s", routingLogs(ctx))
			}
			rebound, _ := sessionState(kv, "s", SessionStateKindKey, provA, "m")
			if !slices.Contains(tc.left, rebound) {
				t.Fatalf("the session should rebind to a key left on the provider, holds %q", rebound)
			}

			// a2 returns as the only key with weight, so only the binding keeps a turn off it.
			account.SetKeysForProvider(provA, keysOf(all, func(name string) float64 {
				if name == "a2" {
					return 1
				}
				return 0
			}))
			u.clearHits()
			for range 5 {
				served, err := scenarioChat(client, sessionCtx("s"), provA, "m")
				requireServed(t, served, err, provA)
			}
			requireHits(t, u, map[string]int{"sk-" + rebound: 5, "sk-a2": 0})
			requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", rebound)
		})
	}
}

// batchOnlyA2 is a provider whose keys both serve chat, but only a2 is enabled for the batch and file
// APIs, so a batch or file pool holds a2 alone.
func batchOnlyA2() []schemas.Key {
	a2 := scenarioKey("a2", 1)
	a2.UseForBatchAPI = schemas.Ptr(true)
	return []schemas.Key{scenarioKey("a1", 1), a2}
}

// A one-key pool that does not hold the session's key leaves the binding alone when the pool says
// nothing about the session's own requests, each case on its own guard: a pool a second model
// narrowed, or a batch or file pool cut to its batch-enabled keys, where the bound key still serves
// the session's HTTP turns, and a realtime or WebSocket Responses pick, which never writes the
// session's bindings, though there the bound key is gone (plan rows KS-20 and KS-22).
func TestScenarioOneKeyPoolKeepsTheSessionKeyWhenItSaysNothing(t *testing.T) {
	for _, tc := range []struct {
		name        string
		requestType schemas.RequestType
		keys        func() []schemas.Key
		extraModels []string
	}{
		{
			name:        "a chat pool a second model narrowed",
			requestType: schemas.ChatCompletionRequest,
			keys: func() []schemas.Key {
				a1 := scenarioKey("a1", 1)
				a1.Models = schemas.WhiteList{"m"}
				return []schemas.Key{a1, scenarioKey("a2", 1)}
			},
			extraModels: []string{"m2"},
		},
		{
			name:        "a realtime pick",
			requestType: schemas.RealtimeRequest,
			keys:        func() []schemas.Key { return []schemas.Key{scenarioKey("a2", 1)} },
		},
		{
			name:        "a WebSocket Responses pick",
			requestType: schemas.WebSocketResponsesRequest,
			keys:        func() []schemas.Key { return []schemas.Key{scenarioKey("a2", 1)} },
		},
		{
			name:        "a batch pool of the one batch-enabled key",
			requestType: schemas.BatchCreateRequest,
			keys:        batchOnlyA2,
		},
		{
			name:        "a file pool of the one batch-enabled key",
			requestType: schemas.FileUploadRequest,
			keys:        batchOnlyA2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newScenarioUpstream(t)
			kv := newMockKVStore()
			client := scenarioClient(t, scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{provA: tc.keys()}), nil, kv)
			bindSession(t, kv, "s", SessionStateKindKey, provA, "m", "a1")

			ctx := sessionCtx("s")
			key, err := client.SelectKeyForProviderRequestType(ctx, tc.requestType, provA, "m", tc.extraModels...)
			if err != nil || key.ID != "a2" {
				t.Fatalf("the pick got %q (err %v), want a2, the one key in the pool", key.ID, err)
			}
			requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "a1")
			if logs := routingLogs(ctx); strings.Contains(logs, "no longer eligible") {
				t.Fatalf("the pool should not judge the session's key:\n%s", logs)
			}
		})
	}
}

// A fallback picks its key without the session, so the key binding the session already held on the
// fallback's provider is replaced by the key that served there, and the binding the request followed
// on the failed primary is dropped (plan row KS-15).
func TestScenarioFallbackReplacesTheSessionsKeyOnItsProvider(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	// b2 has weight 0, so a free pick on B lands on b1.
	client := scenarioClient(t, scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{
		provA: {scenarioKey("a1", 1), scenarioKey("a2", 1)},
		provB: {scenarioKey("b1", 1), scenarioKey("b2", 0)},
	}), &scenarioRouter{route: fixedRoute(schemas.Fallback{Provider: provA, Model: "m"}, schemas.Fallback{Provider: provB, Model: "m"})}, kv)
	bindSession(t, kv, "s", SessionStateKindRoute, "", "m", "prov-a/m")
	bindSession(t, kv, "s", SessionStateKindKey, provA, "m", "a1")
	bindSession(t, kv, "s", SessionStateKindKey, provB, "m", "b2")
	u.answer("sk-a1", http.StatusInternalServerError)

	served, err := scenarioChat(client, sessionCtx("s"), "", "m")
	requireServed(t, served, err, provB)
	requireHits(t, u, map[string]int{"sk-a1": 3, "sk-a2": 0, "sk-b1": 1, "sk-b2": 0})
	requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-b/m")
	requireSessionState(t, kv, "s", SessionStateKindKey, provB, "m", "b1")
	requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "")
}

// Both levels of stickiness through a failover and back: the session follows the fallback that
// served, keeps the key it served on, and returns to the first provider on a fresh key when the
// fallback fails in turn (plan row KS-16).
func TestScenarioStickinessThroughAFailoverAndBack(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	weighted := func() (schemas.Fallback, []schemas.Fallback) {
		a, b := schemas.Fallback{Provider: provA, Model: "m"}, schemas.Fallback{Provider: provB, Model: "m"}
		if rand.Float64() >= 1/1.5 {
			a, b = b, a
		}
		return a, []schemas.Fallback{b}
	}
	client := scenarioClient(t, pinnedRuleAccount(u), &scenarioRouter{route: weighted}, kv)
	bindSession(t, kv, "s", SessionStateKindRoute, "", "m", "prov-a/m")
	bindSession(t, kv, "s", SessionStateKindKey, provA, "m", "a2")
	turn := func() (schemas.ModelProvider, *schemas.BifrostError) {
		u.clearHits()
		return scenarioChat(client, sessionCtx("s"), "", "m")
	}

	served, err := turn()
	requireServed(t, served, err, provA)
	requireHits(t, u, map[string]int{"sk-a2": 1})

	// A=500: every key of A fails; the session's a2 is retried and never rotated.
	for _, token := range []string{"sk-a1", "sk-a2", "sk-a3"} {
		u.answer(token, http.StatusInternalServerError)
	}
	served, err = turn()
	requireServed(t, served, err, provB)
	requireHits(t, u, map[string]int{"sk-a2": 3, "sk-a1": 0, "sk-a3": 0})
	requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-b/m")
	requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "")
	bKey, _ := sessionState(kv, "s", SessionStateKindKey, provB, "m")
	if bKey == "" || u.count("sk-"+bKey) != 1 {
		t.Fatalf("B's key binding %q should be the key that served", bKey)
	}

	served, err = turn()
	requireServed(t, served, err, provB)
	requireHits(t, u, map[string]int{"sk-" + bKey: 1, "sk-a2": 0})

	// Heal A and set B=500: every key of B fails; the session's B key is retried, then A serves.
	for _, token := range []string{"sk-a1", "sk-a2", "sk-a3"} {
		u.heal(token)
	}
	for _, token := range []string{"sk-b1", "sk-b2"} {
		u.answer(token, http.StatusInternalServerError)
	}
	served, err = turn()
	requireServed(t, served, err, provA)
	otherB := "b1"
	if bKey == "b1" {
		otherB = "b2"
	}
	requireHits(t, u, map[string]int{"sk-" + bKey: 3, "sk-" + otherB: 0})
	requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-a/m")
	aKey, _ := sessionState(kv, "s", SessionStateKindKey, provA, "m")
	if aKey == "" || u.count("sk-"+aKey) != 1 {
		t.Fatalf("A's key binding %q should be the key that served", aKey)
	}
}

// A rule target pinned to a key whose fallback is unpinned: the fallback serves on a key it picks
// freely, and both bindings follow it, so later turns start on the fallback and reuse that key
// (plan row EK-08).
func TestScenarioUnpinnedRuleFallbackKeepsItsKey(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	client := scenarioClient(t, pinnedRuleAccount(u), &scenarioRouter{route: fixedRoute(schemas.Fallback{Provider: provA, Model: "m", KeyID: "a1"}, schemas.Fallback{Provider: provB, Model: "m"})}, kv)
	u.answer("sk-a1", http.StatusInternalServerError)

	served, err := scenarioChat(client, sessionCtx("s"), "", "m")
	requireServed(t, served, err, provB)
	requireHits(t, u, map[string]int{"sk-a1": 3, "sk-a2": 0, "sk-a3": 0})
	requireSessionState(t, kv, "s", SessionStateKindRoute, "", "m", "prov-b/m")
	bKey, _ := sessionState(kv, "s", SessionStateKindKey, provB, "m")
	if u.count("sk-"+bKey) != 1 {
		t.Fatalf("B's key binding %q should be the key that served", bKey)
	}

	for range 2 {
		u.clearHits()
		ctx := sessionCtx("s")
		served, err = scenarioChat(client, ctx, "", "m")
		requireServed(t, served, err, provB)
		requireHits(t, u, map[string]int{"sk-a1": 0, "sk-" + bKey: 1})
		if !strings.Contains(routingLogs(ctx), "Session reused key "+bKey+" for prov-b/m") {
			t.Fatalf("the turn should reuse the session's key on B:\n%s", routingLogs(ctx))
		}
	}
}

// The same rule without a session: A pinned to a2, which answers 500, and an unpinned fallback to B.
// Each of twenty requests retries a2 three times and is served by B, and with nothing to hold a key,
// B's weighted pick lands on both of its keys across the run (plan row RR-12). Twenty requests at
// equal weight all landing on one key happens about twice in a million runs.
func TestScenarioUnpinnedRuleFallbackSpreadsWithoutASession(t *testing.T) {
	u := newScenarioUpstream(t)
	client := scenarioClient(t, pinnedRuleAccount(u), &scenarioRouter{route: fixedRoute(schemas.Fallback{Provider: provA, Model: "m", KeyID: "a2"}, schemas.Fallback{Provider: provB, Model: "m"})}, nil)
	u.answer("sk-a2", http.StatusInternalServerError)
	for i := range 20 {
		info, err := scenarioChatInfo(client, sessionCtx(""), "", "m")
		requireServed(t, info.Provider, err, provB)
		if !info.IsFallback {
			t.Fatalf("request %d should be served by B as the fallback, routing info %+v", i+1, info)
		}
	}
	requireHits(t, u, map[string]int{"sk-a2": 60, "sk-a1": 0, "sk-a3": 0})
	if u.count("sk-b1") == 0 || u.count("sk-b2") == 0 || u.count("sk-b1")+u.count("sk-b2") != 20 {
		t.Fatalf("B should serve every request on a free pick across both keys, b1=%d b2=%d", u.count("sk-b1"), u.count("sk-b2"))
	}
}

// A session's key is read, never written, by the realtime and WebSocket Responses paths: HTTP turns
// bind a2, a realtime or WebSocket Responses key pick for the same session returns a2 though a free
// pick would land on a1, and the binding is unchanged afterwards, as the next HTTP turn's reuse of a2
// shows. A pick for a session with no binding writes nothing. When an HTTP turn moves the binding,
// the next realtime pick follows it (plan row KS-20).
func TestScenarioRealtimeReadsTheSessionKeyButNeverWritesIt(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	account := scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{provA: {scenarioKey("a1", 0), scenarioKey("a2", 1), scenarioKey("a3", 0)}})
	client := scenarioClient(t, account, nil, kv)
	for range 2 {
		served, err := scenarioChat(client, sessionCtx("s"), provA, "m")
		requireServed(t, served, err, provA)
	}
	requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "a2")

	// From here a free pick lands on a1; only the binding sends a pick to a2.
	account.SetKeysForProvider(provA, []schemas.Key{scenarioKey("a1", 1), scenarioKey("a2", 0), scenarioKey("a3", 0)})
	for _, requestType := range []schemas.RequestType{schemas.RealtimeRequest, schemas.WebSocketResponsesRequest} {
		key, err := client.SelectKeyForProviderRequestType(sessionCtx("s"), requestType, provA, "m")
		if err != nil || key.ID != "a2" {
			t.Fatalf("%s picked %q (err %v), want the session's a2", requestType, key.ID, err)
		}
		requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "a2")
		before := len(kv.data)
		if key, err := client.SelectKeyForProviderRequestType(sessionCtx("fresh-"+string(requestType)), requestType, provA, "m"); err != nil || key.ID != "a1" {
			t.Fatalf("%s for a session with no binding picked %q (err %v), want the free pick a1", requestType, key.ID, err)
		}
		if after := len(kv.data); after != before {
			t.Fatalf("%s for a session with no binding wrote %d session entries", requestType, after-before)
		}
	}
	u.clearHits()
	ctx := sessionCtx("s")
	served, err := scenarioChat(client, ctx, provA, "m")
	requireServed(t, served, err, provA)
	requireHits(t, u, map[string]int{"sk-a2": 1, "sk-a1": 0})
	if !strings.Contains(routingLogs(ctx), "Session reused key a2 for prov-a/m") {
		t.Fatalf("the HTTP turn after the realtime picks should reuse a2:\n%s", routingLogs(ctx))
	}

	// An HTTP turn on which a2 is refused for good moves the binding to the sibling that serves; the
	// next realtime pick follows the new binding.
	u.answer("sk-a2", http.StatusUnauthorized)
	served, err = scenarioChat(client, sessionCtx("s"), provA, "m")
	requireServed(t, served, err, provA)
	moved, _ := sessionState(kv, "s", SessionStateKindKey, provA, "m")
	if moved == "" || moved == "a2" {
		t.Fatalf("the HTTP turn should move the binding off a2, holds %q", moved)
	}
	for _, requestType := range []schemas.RequestType{schemas.RealtimeRequest, schemas.WebSocketResponsesRequest} {
		if key, err := client.SelectKeyForProviderRequestType(sessionCtx("s"), requestType, provA, "m"); err != nil || key.ID != moved {
			t.Fatalf("%s after the switch picked %q (err %v), want the new binding %s", requestType, key.ID, err, moved)
		}
	}
	requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", moved)
}

// A direct key the provider refuses is the caller's own failure at every retry budget: with pool
// keys configured beside it, the provider's own 401 comes back from one attempt on the caller's key
// at max_retries 0, 1 and 3, never 502 upstream_credentials_exhausted, and no pool key is used
// (plan row DK-02; one subtest per budget).
func TestScenarioRefusedDirectKeyIsTheCallersOwn401(t *testing.T) {
	for _, maxRetries := range []int{0, 1, 3} {
		t.Run(fmt.Sprintf("max_retries %d", maxRetries), func(t *testing.T) {
			u := newScenarioUpstream(t)
			router := &scenarioRouter{}
			account := scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{provA: {scenarioKey("a1", 1), scenarioKey("a2", 1)}})
			setMaxRetries(account, provA, maxRetries)
			client := scenarioClient(t, account, router, nil)
			u.answer("sk-caller", http.StatusUnauthorized)
			_, err := scenarioChat(client, directKeyCtx(""), provA, "m")
			requireStatus(t, err, http.StatusUnauthorized, "")
			if err.Error == nil || !strings.Contains(err.Error.Message, "Incorrect API key") {
				t.Fatalf("the 401 should be the provider's own refusal, got %s", err.GetErrorString())
			}
			requireHits(t, u, map[string]int{"sk-caller": 1, "sk-a1": 0, "sk-a2": 0})
			if keys := trailKeys(router.takeAttempts()[0].trail); len(keys) != 1 {
				t.Fatalf("attempt trail %v, want the caller's key once", keys)
			}
		})
	}
}

// A session keeps one key binding per provider and model, so alternating two models of one provider
// keeps each on its own key (plan row KS-17). The session starts bound to a1 for m and to a2 for m2,
// so a binding shared across models would send one of them to the other's key.
func TestScenarioKeyBindingsArePerModel(t *testing.T) {
	u := newScenarioUpstream(t)
	kv := newMockKVStore()
	bindSession(t, kv, "s", SessionStateKindKey, provA, "m", "a1")
	bindSession(t, kv, "s", SessionStateKindKey, provA, "m2", "a2")
	client := scenarioClient(t, pinnedRuleAccount(u), nil, kv)
	for range 6 {
		for _, model := range []string{"m", "m2"} {
			served, err := scenarioChat(client, sessionCtx("s"), provA, model)
			requireServed(t, served, err, provA)
		}
	}
	requireHits(t, u, map[string]int{
		"sk-a1|m": 6, "sk-a2|m": 0, "sk-a3|m": 0,
		"sk-a2|m2": 6, "sk-a1|m2": 0, "sk-a3|m2": 0,
	})
	requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m", "a1")
	requireSessionState(t, kv, "s", SessionStateKindKey, provA, "m2", "a2")
}

// A batch names its work once: an input file (or blob) or inline requests. No provider runs inline
// requests beside a file, so the mix is refused at the core entrypoint, which every route reaches
// (the /v1/batches handler, the OpenAI, Azure and GenAI SDK batch routes, and the Go SDK), before
// a provider is looked up. Each input on its own still passes this check.
func TestBatchCreateRequest_RejectsFileAndInlineRequestsTogether(t *testing.T) {
	blob := "eyJjdXN0b21faWQiOiAiYSJ9"
	inline := []schemas.BatchRequestItem{{CustomID: "a", Body: map[string]interface{}{"model": "gpt-4o-mini"}}}
	b := &Bifrost{}
	for name, req := range map[string]*schemas.BifrostBatchCreateRequest{
		"file and requests": {Provider: schemas.OpenAI, InputFileID: "file-abc", Requests: inline},
		"blob and requests": {Provider: schemas.OpenAI, InputBlob: &blob, Requests: inline},
	} {
		t.Run(name, func(t *testing.T) {
			resp, bifrostErr := b.BatchCreateRequest(schemas.NewBifrostContext(context.Background(), schemas.NoDeadline), req)
			if resp != nil || bifrostErr == nil {
				t.Fatalf("a batch naming a file and inline requests must be refused, got resp=%v err=%v", resp, bifrostErr)
			}
			if bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != 400 {
				t.Fatalf("the refusal must carry status 400, got %v (%s)", bifrostErr.StatusCode, bifrostErr.Error.Message)
			}
			if !strings.Contains(bifrostErr.Error.Message, "exclusive") {
				t.Fatalf("the refusal must say the inputs are exclusive, got %q", bifrostErr.Error.Message)
			}
		})
	}
}

// callerFaultBody is an OpenAI-shaped refusal of the request itself, the way Google answers a
// logprobs value outside its range: no key or provider is at fault, the request is.
const callerFaultBody = `{"error":{"message":"logprobs must be in the range [0, 20]","type":"invalid_request_error","param":"logprobs","code":"invalid_value"}}`

// TestScenarioInferredFallbacksStopOnCallerFault pins which primary failures run a fallback chain
// Bifrost inferred (the model-catalog resolver promoting every other provider that serves a bare
// model) rather than one the caller or a routing config named. A refusal of the request itself
// (a 400 with a provider error body) comes back to the caller instead of being answered by a
// provider nobody asked for; a failure another provider or key can get past (5xx, 429, a rejected
// key, a model this provider cannot reach) still falls back. A caller-named chain falls back on the
// same 400, as it always has. Both orchestrator loops are covered.
func TestScenarioInferredFallbacksStopOnCallerFault(t *testing.T) {
	notFound := `{"error":{"message":"The model m does not exist or you do not have access to it.","type":"invalid_request_error","code":"model_not_found"}}`
	for _, tc := range []struct {
		name         string
		reply        scenarioReply
		inferred     bool
		wantFallback bool
	}{
		{name: "inferred chain, caller fault 400 returns the primary error", reply: scenarioReply{status: http.StatusBadRequest, body: callerFaultBody}, inferred: true},
		{name: "inferred chain, caller fault 422 returns the primary error", reply: scenarioReply{status: http.StatusUnprocessableEntity, body: callerFaultBody}, inferred: true},
		{name: "inferred chain, 503 falls back", reply: scenarioReply{status: http.StatusServiceUnavailable, body: `{"error":{"message":"overloaded","type":"server_error"}}`}, inferred: true, wantFallback: true},
		{name: "inferred chain, 429 falls back", reply: scenarioReply{status: http.StatusTooManyRequests, body: `{"error":{"message":"Rate limit reached for requests","type":"requests","code":"rate_limit_exceeded"}}`}, inferred: true, wantFallback: true},
		{name: "inferred chain, rejected key 401 falls back", reply: scenarioReply{status: http.StatusUnauthorized, body: `{"error":{"message":"Incorrect API key provided","type":"invalid_request_error","code":"invalid_api_key"}}`}, inferred: true, wantFallback: true},
		{name: "inferred chain, model not found 404 falls back", reply: scenarioReply{status: http.StatusNotFound, body: notFound}, inferred: true, wantFallback: true},
		{name: "caller-named chain, caller fault 400 still falls back", reply: scenarioReply{status: http.StatusBadRequest, body: callerFaultBody}, wantFallback: true},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%v", tc.name, stream), func(t *testing.T) {
				u := newScenarioUpstream(t)
				account := scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{
					provA: {scenarioKey("a1", 1)},
					provB: {scenarioKey("b1", 1)},
				})
				route := fixedRoute(schemas.Fallback{Provider: provA, Model: "m"}, schemas.Fallback{Provider: provB, Model: "m", Inferred: tc.inferred})
				client := scenarioClient(t, account, &scenarioRouter{route: route}, nil)
				u.reply("sk-a1", tc.reply)

				ctx := schemas.NewBifrostContext(context.Background(), time.Now().Add(30*time.Second))
				var bifrostErr *schemas.BifrostError
				if stream {
					var ch chan *schemas.BifrostStreamChunk
					ch, bifrostErr = client.ChatCompletionStreamRequest(ctx, scenarioRequest("", "m", nil))
					if bifrostErr == nil {
						if _, errs := drainChatStream(ch); len(errs) > 0 {
							t.Fatalf("stream emitted error chunks: %v", errs)
						}
					}
				} else {
					_, bifrostErr = client.ChatCompletionRequest(ctx, scenarioRequest("", "m", nil))
				}

				if tc.wantFallback {
					if bifrostErr != nil {
						t.Fatalf("want the fallback to serve, got error: %s", bifrostErr.GetErrorString())
					}
					if got := u.count("sk-b1"); got != 1 {
						t.Fatalf("fallback reached the upstream %d times, want 1", got)
					}
					return
				}
				if bifrostErr == nil {
					t.Fatalf("an inferred fallback answered a request the primary refused as malformed (fallback hits %d)", u.count("sk-b1"))
				}
				if bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != tc.reply.status {
					t.Fatalf("status %v, want the primary's %d: %s", bifrostErr.StatusCode, tc.reply.status, bifrostErr.GetErrorString())
				}
				if got := u.count("sk-b1"); got != 0 {
					t.Fatalf("fallback reached the upstream %d times, want 0", got)
				}
			})
		}
	}
}

// TestScenarioInferredFallbacksPassNoKeySupportsModel pins that a primary whose key pool has no
// key for the model (400 no_key_supports_model, built before any upstream call) does not stop an
// inferred chain: that 400 says this provider cannot serve the model, not that the request is
// malformed. A caller-named chain falls back as before, and a caller-named provider with no
// fallbacks still gets the 400.
func TestScenarioInferredFallbacksPassNoKeySupportsModel(t *testing.T) {
	restricted := scenarioKey("a1", 1)
	restricted.Models = schemas.WhiteList{"other-model"}
	for _, tc := range []struct {
		name         string
		fallbacks    []schemas.Fallback
		wantFallback bool
	}{
		{name: "inferred chain falls back", fallbacks: []schemas.Fallback{{Provider: provB, Model: "m", Inferred: true}}, wantFallback: true},
		{name: "caller-named chain falls back", fallbacks: []schemas.Fallback{{Provider: provB, Model: "m"}}, wantFallback: true},
		{name: "caller-named provider without fallbacks returns the 400"},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%v", tc.name, stream), func(t *testing.T) {
				u := newScenarioUpstream(t)
				account := scenarioAccount(u, map[schemas.ModelProvider][]schemas.Key{
					provA: {restricted},
					provB: {scenarioKey("b1", 1)},
				})
				route := fixedRoute(schemas.Fallback{Provider: provA, Model: "m"}, tc.fallbacks...)
				client := scenarioClient(t, account, &scenarioRouter{route: route}, nil)

				ctx := schemas.NewBifrostContext(context.Background(), time.Now().Add(30*time.Second))
				var bifrostErr *schemas.BifrostError
				if stream {
					var ch chan *schemas.BifrostStreamChunk
					ch, bifrostErr = client.ChatCompletionStreamRequest(ctx, scenarioRequest("", "m", nil))
					if bifrostErr == nil {
						if _, errs := drainChatStream(ch); len(errs) > 0 {
							t.Fatalf("stream emitted error chunks: %v", errs)
						}
					}
				} else {
					_, bifrostErr = client.ChatCompletionRequest(ctx, scenarioRequest("", "m", nil))
				}

				if got := u.count("sk-a1"); got != 0 {
					t.Fatalf("primary with no key for the model reached the upstream %d times, want 0", got)
				}
				if tc.wantFallback {
					if bifrostErr != nil {
						t.Fatalf("want the fallback to serve, got error: %s", bifrostErr.GetErrorString())
					}
					if got := u.count("sk-b1"); got != 1 {
						t.Fatalf("fallback reached the upstream %d times, want 1", got)
					}
					return
				}
				if bifrostErr == nil || bifrostErr.Type == nil || *bifrostErr.Type != schemas.NoKeySupportsModel {
					t.Fatalf("want the primary's %s error, got %+v", schemas.NoKeySupportsModel, bifrostErr)
				}
				if bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != http.StatusBadRequest {
					t.Fatalf("status %v, want 400", bifrostErr.StatusCode)
				}
			})
		}
	}
}

// TXE-7044 (contract C3): every request type is chat or write-once, and write-once is the
// default, so a type added later cannot escape the rule: it has to be added to the chat list
// in schemas.RequestType.KeepsStaleConnectionRetry and to the list here to be resent. The
// request types are read from the source, not from a list someone has to remember to extend.
func TestEveryRequestTypeIsChatOrWriteOnce(t *testing.T) {
	chat := []schemas.RequestType{
		schemas.TextCompletionRequest, schemas.TextCompletionStreamRequest,
		schemas.ChatCompletionRequest, schemas.ChatCompletionStreamRequest,
		schemas.ResponsesRequest, schemas.ResponsesStreamRequest,
	}
	passthrough := []schemas.RequestType{schemas.PassthroughRequest, schemas.PassthroughStreamRequest}

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "schemas/bifrost.go", nil, 0)
	if err != nil {
		t.Fatalf("parse schemas/bifrost.go: %v", err)
	}
	var declared []schemas.RequestType
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		if ident, ok := spec.Type.(*ast.Ident); !ok || ident.Name != "RequestType" {
			return true
		}
		for _, value := range spec.Values {
			if lit, ok := value.(*ast.BasicLit); ok {
				name, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("unquote %s: %v", lit.Value, err)
				}
				declared = append(declared, schemas.RequestType(name))
			}
		}
		return true
	})
	// The scan must have found the types this test names, or it is reading the wrong thing.
	for _, known := range append(append([]schemas.RequestType{schemas.EmbeddingRequest, schemas.SpeechRequest, schemas.TranscriptionRequest,
		schemas.ImageGenerationRequest, schemas.ImageEditRequest, schemas.VideoGenerationRequest, schemas.BatchCreateRequest,
		schemas.FileUploadRequest, schemas.RerankRequest}, chat...), passthrough...) {
		if !slices.Contains(declared, known) {
			t.Fatalf("the scan of schemas/bifrost.go did not find %s (found %d types)", known, len(declared))
		}
	}
	for _, requestType := range declared {
		isChat := slices.Contains(chat, requestType)
		if got := requestType.KeepsStaleConnectionRetry(); got != isChat {
			t.Errorf("%s: keeps the stale-connection retry = %v, want %v (only the chat family may be resent)", requestType, got, isChat)
		}
		if slices.Contains(passthrough, requestType) {
			continue // decided by its path, below
		}
		if got := requestIsWriteOnce(&schemas.BifrostRequest{RequestType: requestType}); got == isChat {
			t.Errorf("%s: write-once = %v, want %v", requestType, got, !isChat)
		}
	}

	// A passthrough is chat only when it carries the native Messages create call.
	for path, want := range map[string]bool{
		"/v1/messages":             false,
		"/v1/messages?beta=true":   false,
		"/v1/messages/batches":     true,
		"/v1/audio/speech":         true,
		"/v1/text-to-speech/voice": true,
		"/v1/files":                true,
	} {
		for _, requestType := range []schemas.RequestType{schemas.PassthroughRequest, schemas.PassthroughStreamRequest} {
			req := &schemas.BifrostRequest{RequestType: requestType, PassthroughRequest: &schemas.BifrostPassthroughRequest{Method: http.MethodPost, Path: path}}
			if got := requestIsWriteOnce(req); got != want {
				t.Errorf("%s %s: write-once = %v, want %v", requestType, path, got, want)
			}
		}
	}
}

// writeOnceFixture is an upstream and an HTTP forward proxy in one, for the provider sweep
// below. Every provider is pointed at it twice over: as its base URL, and as its proxy, so a
// provider that builds its own host still lands here and nothing leaves the machine (a TLS
// handshake to a real host inside the tunnel fails here, before any request).
//
// On each connection the first request is answered 200 with an empty JSON object and the
// connection is kept; every later request on it is read in full and the connection dropped
// without a response byte. A provider's second call therefore finds a pooled connection,
// reuses it, and has its request read and dropped: the case where a resend is a duplicate.
type writeOnceFixture struct {
	url string
	mu  sync.Mutex
	// seen counts each request read in full, by method, path and body.
	seen    map[string]int
	dropped int
}

func newWriteOnceFixture(t *testing.T) *writeOnceFixture {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	f := &writeOnceFixture{url: "http://" + ln.Addr().String(), seen: map[string]int{}}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(conn)
		}
	}()
	return f
}

func (f *writeOnceFixture) serve(conn net.Conn) {
	defer conn.Close()
	br := bufio.NewReader(conn)
	for served := 0; ; {
		_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		if req.Method == http.MethodConnect {
			// The tunnel ends here whatever host it names.
			if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
				return
			}
			continue
		}
		body, _ := io.ReadAll(req.Body)
		sum := sha256.Sum256(body)
		key := req.Method + " " + req.URL.Path + " " + hex.EncodeToString(sum[:8])
		f.mu.Lock()
		f.seen[key]++
		served++
		drop := served > 1
		if drop {
			f.dropped++
		}
		f.mu.Unlock()
		if drop {
			return
		}
		if _, err := io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 2\r\n\r\n{}"); err != nil {
			return
		}
	}
}

// reset clears the record and returns what it held.
func (f *writeOnceFixture) reset() (seen map[string]int, dropped int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	seen, dropped = f.seen, f.dropped
	f.seen, f.dropped = map[string]int{}, 0
	return seen, dropped
}

// TXE-7044 (contract C3): no provider's non-chat operation is written to the vendor twice.
// Each provider is driven through Bifrost with max_retries 0, so the only thing that could
// repeat a request is the HTTP transport. Each operation is called twice: the first call
// leaves a keep-alive connection in the provider's pool, the second reuses it and the
// fixture reads the request and drops the connection. Before the change the transport wrote
// such a request again on a new connection; now the fixture must never see the same request
// twice within one call.
func TestNonChatRequestsReachTheVendorOnce(t *testing.T) {
	fixture := newWriteOnceFixture(t)
	// Providers whose requests need cloud credentials minted elsewhere (a token exchange or a
	// signature with real secrets) cannot be driven with a test key; they share the same
	// transport, which TestContextTransport_WriteOnceRequestIsNeverResent pins directly.
	skipped := []schemas.ModelProvider{schemas.Bedrock, schemas.BedrockMantle, schemas.Vertex, schemas.Azure, schemas.GithubCopilot, schemas.Databricks, schemas.SGL}

	account := NewMockAccount()
	var providers []schemas.ModelProvider
	for _, provider := range schemas.StandardProviders {
		if slices.Contains(skipped, provider) {
			continue
		}
		providers = append(providers, provider)
		account.AddProviderWithBaseURL(provider, 1, 4, fixture.url)
		account.SetKeysForProvider(provider, []schemas.Key{
			{ID: "k1", Name: "K1", Value: *schemas.NewSecretVar("test-key"), Weight: 1, Models: schemas.WhiteList{"*"}},
		})
		account.mu.Lock()
		cfg := account.configs[provider]
		cfg.NetworkConfig.MaxRetries = 0
		cfg.NetworkConfig.DefaultRequestTimeoutInSeconds = 10
		cfg.NetworkConfig.AllowPrivateNetwork = true
		cfg.ProxyConfig = &schemas.ProxyConfig{Type: schemas.HTTPProxy, URL: schemas.NewSecretVar(fixture.url)}
		account.mu.Unlock()
	}
	client, initErr := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewNoOpLogger()})
	if initErr != nil {
		t.Fatalf("Init failed: %v", initErr)
	}
	t.Cleanup(client.Shutdown)

	model := "sweep-model"
	operations := map[string]func(ctx *schemas.BifrostContext, provider schemas.ModelProvider) *schemas.BifrostError{
		"speech": func(ctx *schemas.BifrostContext, provider schemas.ModelProvider) *schemas.BifrostError {
			_, err := client.SpeechRequest(ctx, &schemas.BifrostSpeechRequest{Provider: provider, Model: model,
				Input: &schemas.SpeechInput{Input: "hello"}, Params: &schemas.SpeechParameters{VoiceConfig: &schemas.SpeechVoiceInput{Voice: schemas.Ptr("voice")}}})
			return err
		},
		"transcription": func(ctx *schemas.BifrostContext, provider schemas.ModelProvider) *schemas.BifrostError {
			_, err := client.TranscriptionRequest(ctx, &schemas.BifrostTranscriptionRequest{Provider: provider, Model: model,
				Input: &schemas.TranscriptionInput{File: []byte("RIFFaudio"), Filename: "a.wav"}, Params: &schemas.TranscriptionParameters{}})
			return err
		},
		"image generation": func(ctx *schemas.BifrostContext, provider schemas.ModelProvider) *schemas.BifrostError {
			_, err := client.ImageGenerationRequest(ctx, &schemas.BifrostImageGenerationRequest{Provider: provider, Model: model,
				Input: &schemas.ImageGenerationInput{Prompt: "a dog"}, Params: &schemas.ImageGenerationParameters{}})
			return err
		},
		"image edit": func(ctx *schemas.BifrostContext, provider schemas.ModelProvider) *schemas.BifrostError {
			_, err := client.ImageEditRequest(ctx, &schemas.BifrostImageEditRequest{Provider: provider, Model: model,
				Input:  &schemas.ImageEditInput{Prompt: "a dog", Images: []schemas.ImageInput{{Image: []byte("\x89PNG")}}},
				Params: &schemas.ImageEditParameters{}})
			return err
		},
		"video generation": func(ctx *schemas.BifrostContext, provider schemas.ModelProvider) *schemas.BifrostError {
			_, err := client.VideoGenerationRequest(ctx, &schemas.BifrostVideoGenerationRequest{Provider: provider, Model: model,
				Input: &schemas.VideoGenerationInput{Prompt: "a dog"}, Params: &schemas.VideoGenerationParameters{}})
			return err
		},
		"rerank": func(ctx *schemas.BifrostContext, provider schemas.ModelProvider) *schemas.BifrostError {
			_, err := client.RerankRequest(ctx, &schemas.BifrostRerankRequest{Provider: provider, Model: model,
				Query: "q", Documents: []schemas.RerankDocument{{Text: "a"}, {Text: "b"}}})
			return err
		},
		"batch create": func(ctx *schemas.BifrostContext, provider schemas.ModelProvider) *schemas.BifrostError {
			_, err := client.BatchCreateRequest(ctx, &schemas.BifrostBatchCreateRequest{Provider: provider, Model: schemas.Ptr(model),
				Requests: []schemas.BatchRequestItem{{CustomID: "line-1", Method: http.MethodPost, URL: "/v1/chat/completions",
					Body: map[string]any{"model": model, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}}}})
			return err
		},
		"file upload": func(ctx *schemas.BifrostContext, provider schemas.ModelProvider) *schemas.BifrostError {
			_, err := client.FileUploadRequest(ctx, &schemas.BifrostFileUploadRequest{Provider: provider, Model: schemas.Ptr(model),
				File: []byte("{}\n"), Filename: "input.jsonl", Purpose: "batch"})
			return err
		},
	}
	names := make([]string, 0, len(operations))
	for name := range operations {
		names = append(names, name)
	}
	slices.Sort(names)

	call := func(run func(*schemas.BifrostContext, schemas.ModelProvider) *schemas.BifrostError, provider schemas.ModelProvider) {
		ctx, cancel := schemas.NewBifrostContextWithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = run(ctx, provider)
	}
	exercised := 0
	var exercisedPairs []string
	for _, provider := range providers {
		for _, name := range names {
			call(operations[name], provider) // leaves a keep-alive connection in the pool
			fixture.reset()
			call(operations[name], provider) // reuses it; the fixture reads and drops
			seen, dropped := fixture.reset()
			for key, count := range seen {
				if count > 1 {
					t.Errorf("%s %s: the vendor read the same request %d times: %s", provider, name, count, key)
				}
			}
			if dropped > 0 {
				exercised++
				exercisedPairs = append(exercisedPairs, string(provider)+"/"+name)
			}
		}
	}
	// The sweep proves nothing if no call reached the drop.
	if exercised < 20 {
		t.Fatalf("only %d provider operations had a request read and dropped (%v); the sweep is not exercising the transport", exercised, exercisedPairs)
	}
	t.Logf("%d provider operations had a request read and dropped, none was written twice: %v", exercised, exercisedPairs)
}

// A caller may reuse one context across requests. The mark is each request's own
// classification: a chat request after an image request on the same context is not
// write-once and keeps its retry.
func TestMarkWriteOnceFollowsTheRequestNotTheContext(t *testing.T) {
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	marked := func() bool {
		v, _ := ctx.Value(schemas.BifrostContextKeyWriteOnce).(bool)
		return v
	}
	chat := &schemas.BifrostRequest{RequestType: schemas.ChatCompletionRequest}
	image := &schemas.BifrostRequest{RequestType: schemas.ImageGenerationRequest}

	markWriteOnce(ctx, chat)
	if marked() {
		t.Fatal("a chat request was marked write-once")
	}
	markWriteOnce(ctx, image)
	if !marked() {
		t.Fatal("an image request was not marked write-once")
	}
	markWriteOnce(ctx, chat)
	if marked() {
		t.Fatal("a chat request inherited the mark of the image request before it on the same context")
	}
	markWriteOnce(ctx, image)
	if !marked() {
		t.Fatal("an image request after a chat request was not marked write-once")
	}
}

// BenchmarkMarkWriteOnce measures what the request worker pays per request to stamp the
// context: a chat request on a fresh context reads once and writes nothing.
func BenchmarkMarkWriteOnce(b *testing.B) {
	for name, req := range map[string]*schemas.BifrostRequest{
		"chat":             {RequestType: schemas.ChatCompletionRequest},
		"image generation": {RequestType: schemas.ImageGenerationRequest},
	} {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				markWriteOnce(ctx, req)
			}
		})
	}
}

// BenchmarkRequestIsWriteOnce measures what the request worker pays per request to decide
// whether to mark it write-once: chat is one switch; a passthrough also checks its path.
func BenchmarkRequestIsWriteOnce(b *testing.B) {
	for name, req := range map[string]*schemas.BifrostRequest{
		"chat":                 {RequestType: schemas.ChatCompletionRequest},
		"image generation":     {RequestType: schemas.ImageGenerationRequest},
		"messages passthrough": {RequestType: schemas.PassthroughRequest, PassthroughRequest: &schemas.BifrostPassthroughRequest{Path: "/v1/messages"}},
	} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = requestIsWriteOnce(req)
			}
		})
	}
}

// TXE-6429 (contract C3, C7 recovery method 5): a request that must reach the vendor at most
// once and got no response is not sent again by core, whatever max_retries says. The vendor may
// have it, and a second copy is a second billed task whose first id is lost.
func TestWriteOnceRequestIsNotRetriedAfterNoResponse(t *testing.T) {
	// Through the real path: the xai provider, three retries configured, an upstream that reads
	// the create and drops the connection without a response byte.
	t.Run("xai video create through Bifrost with max_retries 3", func(t *testing.T) {
		var creates, chats atomic.Int64
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			// A chat request is answered, with an error core retries.
			if r.URL.Path == "/v1/chat/completions" {
				chats.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"error":{"message":"overloaded","type":"server_error"}}`)
				return
			}
			if r.Method == http.MethodPost && r.URL.Path == "/v1/videos/generations" {
				creates.Add(1)
			}
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
		}))
		t.Cleanup(server.Close)

		account := NewMockAccount()
		account.AddProviderWithBaseURL(schemas.XAI, 1, 4, server.URL)
		account.SetKeysForProvider(schemas.XAI, []schemas.Key{
			{ID: "k1", Name: "K1", Value: *schemas.NewSecretVar("xai-test"), Weight: 1, Models: schemas.WhiteList{"*"}},
		})
		cfg, err := account.GetConfigForProvider(schemas.XAI)
		if err != nil {
			t.Fatalf("GetConfigForProvider: %v", err)
		}
		if cfg.NetworkConfig.MaxRetries < 1 {
			t.Fatalf("the test needs retries enabled, got max_retries %d", cfg.NetworkConfig.MaxRetries)
		}
		cfg.NetworkConfig.RetryBackoffInitial = time.Millisecond
		cfg.NetworkConfig.RetryBackoffMax = 5 * time.Millisecond
		client, initErr := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewNoOpLogger()})
		if initErr != nil {
			t.Fatalf("Init failed: %v", initErr)
		}
		t.Cleanup(client.Shutdown)

		ctx, cancel := schemas.NewBifrostContextWithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		resp, bifrostErr := client.VideoGenerationRequest(ctx, &schemas.BifrostVideoGenerationRequest{
			Provider: schemas.XAI, Model: "grok-imagine-video", Input: &schemas.VideoGenerationInput{Prompt: "a dog"},
			// A fallback the caller named: it must not run either, so the count below
			// stays at one create.
			Fallbacks: []schemas.Fallback{{Provider: schemas.XAI, Model: "grok-imagine-video-fallback"}},
		})
		if resp != nil || bifrostErr == nil {
			t.Fatalf("resp/err = %v/%v, want the connection failure", resp, bifrostErr)
		}
		if bifrostErr.IsBifrostError {
			t.Fatalf("the upstream connection failed, not Bifrost: %+v", bifrostErr.Error)
		}
		if got := creates.Load(); got != 1 {
			t.Fatalf("xAI read the create %d times, want exactly 1 (error: %s)", got, bifrostErr.GetErrorString())
		}

		// The mark belongs to that failure. The next request on the same context, a chat
		// request, keeps its retries: the mark is on the error, so nothing is left on the
		// context for a later or a concurrent request to inherit or to clear.
		_, bifrostErr = client.ChatCompletionRequest(ctx, &schemas.BifrostChatRequest{
			Provider: schemas.XAI, Model: "grok-4.5",
			Input: []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("hi")}}},
		})
		if bifrostErr == nil {
			t.Fatal("the chat request was answered 503, want an error")
		}
		if got, want := chats.Load(), int64(cfg.NetworkConfig.MaxRetries+1); got != want {
			t.Fatalf("the chat request after the failed create was sent %d times, want %d (max_retries %d): the earlier request's mark was still on the context", got, want, cfg.NetworkConfig.MaxRetries)
		}
	})

	// The rule itself, on the retry loop: the same transient error is retried without the mark
	// and not retried with it.
	for name, tc := range map[string]struct {
		mark      bool
		wantCalls int
	}{
		"a transient failure is retried":            {mark: false, wantCalls: 3},
		"a write-once send with no response is not": {mark: true, wantCalls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			config := createTestConfig(2, time.Millisecond, 5*time.Millisecond)
			ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
			ctx.SetValue(schemas.BifrostContextKeyTracer, &schemas.NoOpTracer{})
			calls := 0
			handler := func(_ schemas.Key) (string, *schemas.BifrostError) {
				calls++
				bifrostErr := providerUtils.NewBifrostUpstreamConnectionError(schemas.ErrProviderDoRequest, io.ErrUnexpectedEOF)
				if tc.mark {
					providerUtils.MarkUpstreamWriteUnknown(bifrostErr)
				}
				return "", bifrostErr
			}
			_, bifrostErr := executeRequestWithRetries(ctx, config, handler, nil, schemas.VideoGenerationRequest, schemas.XAI, "grok-imagine-video", nil, NewDefaultLogger(schemas.LogLevelError))
			if bifrostErr == nil {
				t.Fatal("expected the connection failure")
			}
			if calls != tc.wantCalls {
				t.Fatalf("the provider was called %d times, want %d", calls, tc.wantCalls)
			}
		})
	}

	// A fallback would submit the task to another provider while the first may be running.
	t.Run("no fallback runs", func(t *testing.T) {
		client := &Bifrost{logger: NewNoOpLogger()}
		req := &schemas.BifrostRequest{
			RequestType: schemas.VideoGenerationRequest,
			VideoGenerationRequest: &schemas.BifrostVideoGenerationRequest{
				Provider: schemas.XAI, Model: "grok-imagine-video", Input: &schemas.VideoGenerationInput{Prompt: "a dog"},
				Fallbacks: []schemas.Fallback{{Provider: schemas.OpenAI, Model: "sora-2"}},
			},
		}
		primaryErr := providerUtils.NewBifrostUpstreamConnectionError(schemas.ErrProviderDoRequest, io.ErrUnexpectedEOF)
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		if !client.shouldTryFallbacks(ctx, req, primaryErr) {
			t.Fatal("a plain connection failure must still try the caller's fallback")
		}
		marked := providerUtils.MarkUpstreamWriteUnknown(providerUtils.NewBifrostUpstreamConnectionError(schemas.ErrProviderDoRequest, io.ErrUnexpectedEOF))
		if client.shouldTryFallbacks(ctx, req, marked) {
			t.Fatal("a write-once request with no response must not be sent to a fallback")
		}
		// The mark is the error's: the same context still lets an unmarked failure fall back.
		if !client.shouldTryFallbacks(ctx, req, primaryErr) {
			t.Fatal("an unmarked failure on the same context must still try the fallback")
		}
	})
}

// BenchmarkUpstreamWriteUnknown measures the check every failed attempt pays before a retry or
// a fallback is considered.
func BenchmarkUpstreamWriteUnknown(b *testing.B) {
	bifrostErr := providerUtils.NewBifrostUpstreamConnectionError(schemas.ErrProviderDoRequest, io.ErrUnexpectedEOF)
	b.ReportAllocs()
	for b.Loop() {
		_ = upstreamWriteUnknown(bifrostErr)
	}
}

// BenchmarkInjectedToolsRan measures the check a failed attempt pays before a fallback.
func BenchmarkInjectedToolsRan(b *testing.B) {
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	b.ReportAllocs()
	for b.Loop() {
		_ = injectedToolsRan(ctx)
	}
}

// BenchmarkShouldTryFallbacks measures the fallback decision on a failed primary, for a
// caller-named chain (the common case, which must stay a field check) and an inferred chain
// refused as a caller fault (which classifies the error).
func BenchmarkShouldTryFallbacks(b *testing.B) {
	bifrost := &Bifrost{logger: NewDefaultLogger(schemas.LogLevelError)}
	status := http.StatusBadRequest
	errType := "invalid_request_error"
	primaryErr := &schemas.BifrostError{StatusCode: &status, Error: &schemas.ErrorField{Type: &errType, Message: "logprobs must be in the range [0, 20]"}}
	for _, bc := range []struct {
		name     string
		inferred bool
	}{{"caller-named", false}, {"inferred", true}} {
		req := &schemas.BifrostRequest{RequestType: schemas.ChatCompletionRequest, ChatRequest: &schemas.BifrostChatRequest{
			Provider: provA, Model: "m", Fallbacks: []schemas.Fallback{{Provider: provB, Model: "m", Inferred: bc.inferred}},
		}}
		b.Run(bc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = bifrost.shouldTryFallbacks(nil, req, primaryErr)
			}
		})
	}
}

// cancelledError is the context.Canceled a provider call returns when the caller leaves mid-request:
// not built by Bifrost, no status, but typed request_cancelled like Bifrost's own 499.
func cancelledError() *schemas.BifrostError {
	return &schemas.BifrostError{
		IsBifrostError: false,
		Error:          &schemas.ErrorField{Type: Ptr(schemas.RequestCancelled), Message: "request cancelled", Error: context.Canceled},
	}
}

// expiredContextError is the 504 newBifrostCtxDoneError builds for a request whose deadline passed.
func expiredContextError(t *testing.T) *schemas.BifrostError {
	t.Helper()
	ctx := schemas.NewBifrostContext(context.Background(), time.Now().Add(-time.Second))
	<-ctx.Done()
	return newBifrostCtxDoneError(ctx, "during the request")
}

// requireEndedAttempt fails the test unless the one record on the trail carries class, status and
// failReason ("" wants none).
func requireEndedAttempt(t *testing.T, ctx *schemas.BifrostContext, class schemas.FailureClass, status int, failReason string) {
	t.Helper()
	got := attemptTrail(t, ctx, 1)[0]
	if got.FailureClass != class || got.StatusCode == nil || *got.StatusCode != status {
		t.Fatalf("attempt class=%q status=%v, want %q %d (%+v)", got.FailureClass, got.StatusCode, class, status, got)
	}
	switch {
	case failReason == "" && got.FailReason != nil:
		t.Fatalf("attempt fail_reason=%q, want none", *got.FailReason)
	case failReason != "" && (got.FailReason == nil || *got.FailReason != failReason):
		t.Fatalf("attempt fail_reason=%v, want %q", got.FailReason, failReason)
	}
}

// An attempt Bifrost ended is labelled on the trail though the retry loop stops on it before it
// classifies: a timeout (the provider's or the request's deadline) is timeout 504 with
// request_timed_out, and a cancellation, Bifrost's 499 or a provider call's context.Canceled, is
// cancelled 499 with no fail_reason, since a fail_reason says the key failed.
func TestExecuteRequestWithRetries_StampsTheAttemptBifrostEnded(t *testing.T) {
	cases := []struct {
		name       string
		err        func(t *testing.T) *schemas.BifrostError
		class      schemas.FailureClass
		status     int
		failReason string
	}{
		{name: "provider timeout", err: func(*testing.T) *schemas.BifrostError {
			return providerUtils.NewBifrostTimeoutError(schemas.ErrProviderRequestTimedOut, context.DeadlineExceeded)
		}, class: schemas.FailureClassTimeout, status: 504, failReason: schemas.RequestTimedOut},
		{name: "request deadline", err: expiredContextError, class: schemas.FailureClassTimeout, status: 504, failReason: schemas.RequestTimedOut},
		{name: "caller cancel", err: func(*testing.T) *schemas.BifrostError {
			return createBifrostError("request cancelled by caller", Ptr(499), Ptr(schemas.RequestCancelled), true)
		}, class: schemas.FailureClassCancelled, status: 499},
		{name: "context.Canceled from the provider call", err: func(*testing.T) *schemas.BifrostError { return cancelledError() }, class: schemas.FailureClassCancelled, status: 499},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := rotationTestContext()
			calls := 0
			handler := func(schemas.Key) (string, *schemas.BifrostError) {
				calls++
				return "", tc.err(t)
			}
			_, err := executeRequestWithRetries(ctx, createTestConfig(2, time.Millisecond, time.Millisecond), handler,
				poolKeyProvider([]schemas.Key{rotationKeyA, rotationKeyB}),
				schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
			if err == nil {
				t.Fatal("the attempt Bifrost ended was served")
			}
			if calls != 1 {
				t.Fatalf("the attempt was tried %d times, want once: Bifrost's endings are not retried", calls)
			}
			requireEndedAttempt(t, ctx, tc.class, tc.status, tc.failReason)
		})
	}
}

// A cancellation during the backoff after a refusal ends the request before another attempt is
// dispatched: the refused attempt keeps its own class and reason, and no record is added for the
// attempt that never ran.
func TestExecuteRequestWithRetries_CancelDuringBackoffKeepsTheRefusal(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := schemas.NewBifrostContext(parent, schemas.NoDeadline)
	ctx.SetValue(schemas.BifrostContextKeyTracer, &schemas.NoOpTracer{})
	handler := func(schemas.Key) (string, *schemas.BifrostError) {
		// The caller leaves while the retry waits out its backoff.
		cancel()
		return "", providerError(429, "requests", "rate_limit_exceeded", "Rate limit reached for requests")
	}
	_, err := executeRequestWithRetries(ctx, createTestConfig(2, time.Second, time.Second), handler,
		poolKeyProvider([]schemas.Key{rotationKeyA, rotationKeyB}),
		schemas.ChatCompletionRequest, schemas.OpenAI, "gpt-4o", nil, NewDefaultLogger(schemas.LogLevelError))
	if err == nil || err.Error == nil || err.Error.Type == nil || *err.Error.Type != schemas.RequestCancelled {
		t.Fatalf("want the request to end as cancelled, got %+v", err)
	}
	got := attemptTrail(t, ctx, 1)[0]
	if got.FailureClass != schemas.FailureClassRateLimit || got.FailReason == nil || *got.FailReason != "rate_limit_error" {
		t.Fatalf("the refused attempt should keep rate_limit / rate_limit_error, got %+v", got)
	}
}

// A TTFT miss keeps the ttft_timeout settleAttemptAbort wrote and gains the timeout class and its
// status. A record already classified is left alone, and an error Bifrost did not end is not stamped.
func TestStampEndedAttempt(t *testing.T) {
	trailWith := func(record schemas.KeyAttemptRecord) *schemas.BifrostContext {
		ctx := rotationTestContext()
		ctx.SetValue(schemas.BifrostContextKeyAttemptTrail, []schemas.KeyAttemptRecord{record})
		return ctx
	}
	t.Run("a TTFT miss keeps its reason", func(t *testing.T) {
		ctx := trailWith(schemas.KeyAttemptRecord{KeyID: rotationKeyA.ID, FailReason: Ptr(schemas.FirstTokenTimeoutErrorCode)})
		stampEndedAttempt(ctx, providerUtils.NewFirstTokenTimeoutError(testtime.Scale(time.Second)))
		requireEndedAttempt(t, ctx, schemas.FailureClassTimeout, 504, schemas.FirstTokenTimeoutErrorCode)
	})
	t.Run("a classified record is left alone", func(t *testing.T) {
		ctx := trailWith(schemas.KeyAttemptRecord{KeyID: rotationKeyA.ID, FailureClass: schemas.FailureClassRateLimit, StatusCode: Ptr(429), FailReason: Ptr("rate_limit_error")})
		stampEndedAttempt(ctx, cancelledError())
		requireEndedAttempt(t, ctx, schemas.FailureClassRateLimit, 429, "rate_limit_error")
	})
	t.Run("another Bifrost error is not stamped", func(t *testing.T) {
		ctx := trailWith(schemas.KeyAttemptRecord{KeyID: rotationKeyA.ID})
		stampEndedAttempt(ctx, createBifrostError("tracer not found in context", nil, nil, true))
		if got := attemptTrail(t, ctx, 1)[0]; got.FailureClass != "" || got.StatusCode != nil || got.FailReason != nil {
			t.Fatalf("an internal error was stamped: %+v", got)
		}
	})
}

// endedAttemptRecorder is an LLM plugin that keeps the last trail record each error post-hook sees,
// which is what logging and telemetry read about the attempt.
type endedAttemptRecorder struct {
	mu      sync.Mutex
	records []schemas.KeyAttemptRecord
}

// GetName names the recorder plugin.
func (r *endedAttemptRecorder) GetName() string { return "ended-attempt-recorder" }

// Cleanup has nothing to release.
func (r *endedAttemptRecorder) Cleanup() error { return nil }

// PreRequestHook leaves the request alone.
func (r *endedAttemptRecorder) PreRequestHook(*schemas.BifrostContext, *schemas.BifrostRequest) error {
	return nil
}

// PreLLMHook leaves the request alone.
func (r *endedAttemptRecorder) PreLLMHook(_ *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	return req, nil, nil
}

// PostLLMHook keeps the trail's last record when the hook carries an error.
func (r *endedAttemptRecorder) PostLLMHook(ctx *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	if trail, _ := ctx.Value(schemas.BifrostContextKeyAttemptTrail).([]schemas.KeyAttemptRecord); bifrostErr != nil && len(trail) > 0 {
		r.mu.Lock()
		r.records = append(r.records, trail[len(trail)-1])
		r.mu.Unlock()
	}
	return resp, bifrostErr, nil
}

// errorHookRecords returns the records kept so far.
func (r *endedAttemptRecorder) errorHookRecords() []schemas.KeyAttemptRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]schemas.KeyAttemptRecord(nil), r.records...)
}

// stallingStreamUpstream is an OpenAI-compatible upstream that streams one content chunk of a chat
// completion and then holds the connection until the client leaves. The hold is bounded, so the
// server can close if the client never leaves.
func stallingStreamUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"o"}}]}`+"\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A stream Bifrost ends after it has produced output is labelled by the time its post-hooks see
// the error, which is when logging and telemetry read the trail: a caller who leaves is cancelled
// with 499 and no fail_reason, and a request deadline is a timeout with 504 and request_timed_out.
// The retry loop has returned by then, so only the stream's post-hook runner can label it. The
// caller leaves once the first chunk has reached it, and the deadline leaves two seconds for that
// chunk, so a slow start cannot end the request before it has produced output.
func TestStreamEndedAfterFirstOutputIsLabelled(t *testing.T) {
	const provider schemas.ModelProvider = "ended-stream"
	cases := []struct {
		name       string
		cancel     bool
		class      schemas.FailureClass
		status     int
		failReason string
	}{
		{name: "the caller leaves after the first chunk", cancel: true, class: schemas.FailureClassCancelled, status: 499},
		{name: "the request deadline passes after the first chunk", class: schemas.FailureClassTimeout, status: 504, failReason: schemas.RequestTimedOut},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			account := NewMockAccount()
			account.AddProviderWithBaseURL(provider, 1, 16, stallingStreamUpstream(t).URL)
			account.configs[provider].NetworkConfig.MaxRetries = 0
			account.SetCustomProviderConfig(provider, &schemas.CustomProviderConfig{BaseProviderType: schemas.OpenAI})
			account.SetKeysForProvider(provider, []schemas.Key{{ID: "k1", Value: *schemas.NewSecretVar("sk-k1"), Models: schemas.WhiteList{"*"}, Weight: 100}})
			recorder := &endedAttemptRecorder{}
			client, err := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewDefaultLogger(schemas.LogLevelError), LLMPlugins: []schemas.LLMPlugin{recorder}})
			if err != nil {
				t.Fatalf("Init: %v", err)
			}
			t.Cleanup(client.Shutdown)

			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			deadline := time.Now().Add(2 * time.Second)
			if tc.cancel {
				deadline = schemas.NoDeadline
			}
			ctx := schemas.NewBifrostContext(parent, deadline)
			stream, bifrostErr := client.ChatCompletionStreamRequest(ctx, &schemas.BifrostChatRequest{
				Provider: provider,
				Model:    "m",
				Input:    []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: Ptr("hi")}}},
			})
			if bifrostErr != nil {
				t.Fatalf("the stream should start, got %s", bifrostErr.GetErrorString())
			}
			chunks := 0
			for chunk := range stream {
				if chunk.BifrostError == nil {
					chunks++
					if tc.cancel && chunks == 1 {
						cancel()
					}
				}
			}
			if chunks == 0 {
				t.Fatal("the stream ended before its first chunk reached the caller")
			}

			var records []schemas.KeyAttemptRecord
			for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				if records = recorder.errorHookRecords(); len(records) > 0 {
					break
				}
			}
			if len(records) == 0 {
				t.Fatal("no post-hook saw the stream's error")
			}
			record := records[len(records)-1]
			failReason, status := "", "nil"
			if record.FailReason != nil {
				failReason = *record.FailReason
			}
			if record.StatusCode != nil {
				status = fmt.Sprint(*record.StatusCode)
			}
			if record.FailureClass != tc.class || status != fmt.Sprint(tc.status) || failReason != tc.failReason {
				t.Fatalf("the error post-hook saw class %q, status %s, fail_reason %q; want %q, %d, %q", record.FailureClass, status, failReason, tc.class, tc.status, tc.failReason)
			}
		})
	}
}

// A stream's post-hook labels an attempt that ended after its first output, and leaves alone one
// whose TTFT abort is still armed: until the first-chunk check settles, the retry loop labels the
// attempt, and a TTFT cut that surfaces in a post-hook as a closed socket's cancellation would
// otherwise be frozen as cancelled before the loop could call it the ttft_timeout it is.
func TestStampEndedStreamAttempt(t *testing.T) {
	trailWith := func(record schemas.KeyAttemptRecord) *schemas.BifrostContext {
		ctx := rotationTestContext()
		ctx.SetValue(schemas.BifrostContextKeyAttemptTrail, []schemas.KeyAttemptRecord{record})
		return ctx
	}
	t.Run("an attempt that ended after its first output is labelled", func(t *testing.T) {
		ctx := trailWith(schemas.KeyAttemptRecord{KeyID: rotationKeyA.ID})
		stampEndedStreamAttempt(ctx, cancelledError())
		requireEndedAttempt(t, ctx, schemas.FailureClassCancelled, 499, "")
	})
	t.Run("an attempt whose TTFT abort is still armed is left to the retry loop", func(t *testing.T) {
		ctx := trailWith(schemas.KeyAttemptRecord{KeyID: rotationKeyA.ID})
		ctx.SetValue(schemas.BifrostContextKeyStreamAttemptAbort, providerUtils.NewAttemptAbort(time.Second))
		stampEndedStreamAttempt(ctx, cancelledError())
		if record := attemptTrail(t, ctx, 1)[0]; record.FailureClass != "" || record.StatusCode != nil || record.FailReason != nil {
			t.Fatalf("the post-hook labelled an attempt the retry loop still owns: %+v", record)
		}
	})
}

// modelDenyPlugin drops every listed model whose bare name is in deny, in
// PostLLMHook, the way the governance plugin narrows a listing to what a
// virtual key may see.
type modelDenyPlugin struct {
	deny map[string]bool
}

func (p *modelDenyPlugin) GetName() string { return "model-deny" }

func (p *modelDenyPlugin) Cleanup() error { return nil }

func (p *modelDenyPlugin) PreRequestHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) error {
	return nil
}

func (p *modelDenyPlugin) PreLLMHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	return req, nil, nil
}

func (p *modelDenyPlugin) PostLLMHook(ctx *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	if resp == nil || resp.ListModelsResponse == nil {
		return resp, bifrostErr, nil
	}
	kept := make([]schemas.Model, 0, len(resp.ListModelsResponse.Data))
	for _, m := range resp.ListModelsResponse.Data {
		if _, name := schemas.ParseModelString(m.ID, ""); !p.deny[name] {
			kept = append(kept, m)
		}
	}
	resp.ListModelsResponse.Data = kept
	return resp, bifrostErr, nil
}

// The last-known models served for a failed poll must pass through the plugin
// post-hooks like a live listing does; otherwise a virtual key's model
// allow/block lists are skipped whenever its provider is unreachable.
func TestListAllModelsLastKnownModelsPassThroughPostHooks(t *testing.T) {
	account := NewMockAccount()
	// Nothing listens here: the poll fails fast with connection refused.
	account.AddProviderWithBaseURL(schemas.Groq, 1, 10, "http://127.0.0.1:1")
	account.SetKeysForProvider(schemas.Groq, wildcardKey(schemas.Groq))
	tuneProviderForTest(t, account, schemas.Groq)

	catalog := &staticListerCatalog{modelsByProvider: map[schemas.ModelProvider][]string{
		schemas.Groq: {"llama-3.3-70b-versatile", "llama-guard-4"},
	}}
	client, initErr := Init(context.Background(), schemas.BifrostConfig{
		Account:      account,
		Logger:       NewNoOpLogger(),
		ModelCatalog: catalog,
		LLMPlugins:   []schemas.LLMPlugin{&modelDenyPlugin{deny: map[string]bool{"llama-guard-4": true}}},
	})
	if initErr != nil {
		t.Fatalf("Init failed: %v", initErr)
	}
	t.Cleanup(client.Shutdown)

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	defer ctx.Cancel()

	resp, bfErr := client.ListAllModels(ctx, &schemas.BifrostListModelsRequest{})
	if bfErr != nil {
		t.Fatalf("ListAllModels returned error: %s", bfErr.GetErrorString())
	}
	if !containsModelID(resp, "groq/llama-3.3-70b-versatile") {
		t.Fatalf("last-known model the plugin allows is missing; got %v", modelIDs(resp))
	}
	if containsModelID(resp, "groq/llama-guard-4") {
		t.Fatalf("last-known model the plugin's PostLLMHook drops leaked into the aggregate; got %v", modelIDs(resp))
	}
}

// A single-provider list call keeps returning the poll error: the last-known
// fallback belongs to the aggregate only.
func TestListModelsRequestDoesNotServeLastKnownModels(t *testing.T) {
	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.Groq, 1, 10, "http://127.0.0.1:1")
	account.SetKeysForProvider(schemas.Groq, wildcardKey(schemas.Groq))
	tuneProviderForTest(t, account, schemas.Groq)

	catalog := &staticListerCatalog{modelsByProvider: map[schemas.ModelProvider][]string{
		schemas.Groq: {"llama-3.3-70b-versatile"},
	}}
	client := newListModelsTestClient(t, account, catalog)

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	defer ctx.Cancel()

	resp, bfErr := client.ListModelsRequest(ctx, &schemas.BifrostListModelsRequest{Provider: schemas.Groq})
	if bfErr == nil {
		t.Fatalf("expected the poll error from a single-provider list call; got %v", modelIDs(resp))
	}
}

// TestSetMCPManager_ReceivesTheRegisteredFactory: an SDK caller may register
// the openapi factory before injecting its own manager; the injected manager
// gets the factory, and the two setters do not race (run with -race).
func TestSetMCPManager_ReceivesTheRegisteredFactory(t *testing.T) {
	factory := func(context.Context, *schemas.MCPClientConfig, schemas.InProcessServerDeps) (*server.MCPServer, error) {
		return server.NewMCPServer("stub-openapi", "1.0.0", server.WithToolCapabilities(false)), nil
	}
	b, err := Init(context.Background(), schemas.BifrostConfig{Account: NewMockAccount(), Logger: NewNoOpLogger()})
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	defer b.Shutdown()
	b.SetMCPInProcessServerFactory(factory)
	injected := mcp.NewMCPManager(context.Background(), schemas.MCPConfig{}, nil, NewNoOpLogger(), nil)
	b.SetMCPManager(injected)
	err = b.AddMCPClient(context.Background(), &schemas.MCPClientConfig{ID: "oa-id", Name: "oa", ConnectionType: schemas.MCPConnectionTypeOpenAPI, ToolsToExecute: schemas.WhiteList{"*"}, OpenAPIConfig: &schemas.MCPOpenAPIConfig{Spec: "x"}})
	if err != nil {
		t.Fatalf("the injected manager did not get the registered factory: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); b.SetMCPInProcessServerFactory(factory) }()
	go func() {
		defer wg.Done()
		b.SetMCPManager(mcp.NewMCPManager(context.Background(), schemas.MCPConfig{}, nil, NewNoOpLogger(), nil))
	}()
	wg.Wait()
}

// TestLazyMCPManager_ConcurrentFirstCallersDoNotRace: the first MCP calls on a
// Bifrost without an mcp block create the manager lazily. Concurrent first
// callers must not read the manager field while another publishes it (run
// with -race), and a manager injected with SetMCPManager is never replaced.
func TestLazyMCPManager_ConcurrentFirstCallersDoNotRace(t *testing.T) {
	client := func(name string) *schemas.MCPClientConfig {
		return &schemas.MCPClientConfig{ID: name + "-id", Name: name, ConnectionType: schemas.MCPConnectionTypeOpenAPI, ToolsToExecute: schemas.WhiteList{"*"}, OpenAPIConfig: &schemas.MCPOpenAPIConfig{Spec: "x"}}
	}
	for i := 0; i < 10; i++ {
		b, err := Init(context.Background(), schemas.BifrostConfig{Account: NewMockAccount(), Logger: NewNoOpLogger()})
		if err != nil {
			t.Fatalf("Init failed: %v", err)
		}
		var wg sync.WaitGroup
		wg.Add(3)
		go func() { defer wg.Done(); _ = b.AddMCPClient(context.Background(), client("a")) }()
		go func() {
			defer wg.Done()
			_, _, _, _ = b.VerifyHeadersConnection(context.Background(), client("b"), map[string]string{"X-Key": "v"})
		}()
		go func() {
			defer wg.Done()
			_, _, _, _ = b.VerifyPerUserOAuthConnection(context.Background(), client("c"), "token")
		}()
		wg.Wait()
		b.Shutdown()
	}

	b, err := Init(context.Background(), schemas.BifrostConfig{Account: NewMockAccount(), Logger: NewNoOpLogger()})
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	defer b.Shutdown()
	injected := mcp.NewMCPManager(context.Background(), schemas.MCPConfig{}, nil, NewNoOpLogger(), nil)
	b.SetMCPManager(injected)
	_ = b.AddMCPClient(context.Background(), client("d"))
	if b.MCPManager != mcp.MCPManagerInterface(injected) {
		t.Fatal("an injected MCP manager was replaced by the lazy one")
	}
}

// TestSetMCPInProcessServerFactory_RacesLazyManagerCreation: the HTTP transport
// registers the openapi factory after Init, while a request may be lazily
// creating the MCP manager. Whichever wins, the manager that ends up serving
// must carry the factory, and the registration must not race the creation.
func TestSetMCPInProcessServerFactory_RacesLazyManagerCreation(t *testing.T) {
	factory := func(context.Context, *schemas.MCPClientConfig, schemas.InProcessServerDeps) (*server.MCPServer, error) {
		return server.NewMCPServer("stub-openapi", "1.0.0", server.WithToolCapabilities(false)), nil
	}
	openAPIClient := func(name string) *schemas.MCPClientConfig {
		return &schemas.MCPClientConfig{
			ID:             name + "-id",
			Name:           name,
			ConnectionType: schemas.MCPConnectionTypeOpenAPI,
			ToolsToExecute: schemas.WhiteList{"*"},
			OpenAPIConfig:  &schemas.MCPOpenAPIConfig{Spec: "unused by the stub"},
		}
	}
	for i := 0; i < 20; i++ {
		// No MCPConfig: the manager is created lazily by the first MCP call.
		b, err := Init(context.Background(), schemas.BifrostConfig{Account: NewMockAccount(), Logger: NewNoOpLogger()})
		if err != nil {
			t.Fatalf("Init failed: %v", err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			b.SetMCPInProcessServerFactory(factory)
		}()
		go func() {
			defer wg.Done()
			_ = b.AddMCPClient(context.Background(), openAPIClient("first"))
		}()
		wg.Wait()
		if err := b.AddMCPClient(context.Background(), openAPIClient("second")); err != nil {
			t.Fatalf("iteration %d: the manager lost the registered factory: %v", i, err)
		}
		b.Shutdown()
	}
}

// A Responses request that defers tools on a model with no tool search of its own
// (gpt-4o) goes through the gateway-run search: the upstream first sees only the
// eager tools plus bifrost_tool_search, the model searches, and the second upstream
// call carries the loaded tool and the search turn. The caller sees one response.
func TestResponsesRequest_GatewayToolSearch(t *testing.T) {
	searchCall := `{"id":"resp_1","object":"response","created_at":1,"status":"completed","model":"gpt-4o","output":[` +
		`{"id":"fc_1","type":"function_call","status":"completed","call_id":"call_s1","name":"bifrost_tool_search","arguments":"{\"query\":\"weather\"}"}],` +
		`"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}`
	weatherCall := `{"id":"resp_2","object":"response","created_at":1,"status":"completed","model":"gpt-4o","output":[` +
		`{"id":"fc_2","type":"function_call","status":"completed","call_id":"call_w1","name":"get_weather","arguments":"{\"city\":\"Tokyo\"}"}],` +
		`"usage":{"input_tokens":20,"output_tokens":3,"total_tokens":23}}`
	upstream := newRecordingServer(func(attempt int, w http.ResponseWriter) {
		if attempt == 1 {
			writeJSON(w, http.StatusOK, searchCall)
			return
		}
		writeJSON(w, http.StatusOK, weatherCall)
	})
	defer upstream.Close()

	account := NewMockAccount()
	configureUpstream(account, schemas.OpenAI, "openai-key", upstream.URL, 0)
	client := newStreamTestClient(t, account)

	tool := func(name string, deferred bool) schemas.ResponsesTool {
		t := schemas.ResponsesTool{
			Type: schemas.ResponsesToolTypeFunction, Name: schemas.Ptr(name), Description: schemas.Ptr(name + " tool"),
			ResponsesToolFunction: &schemas.ResponsesToolFunction{Parameters: &schemas.ToolFunctionParameters{Type: "object"}},
		}
		if deferred {
			t.DeferLoading = schemas.Ptr(true)
		}
		return t
	}
	ctx := schemas.NewBifrostContext(context.Background(), time.Now().Add(10*time.Second))
	resp, bifrostErr := client.ResponsesRequest(ctx, &schemas.BifrostResponsesRequest{
		Provider: schemas.OpenAI,
		Model:    "gpt-4o",
		Input: []schemas.ResponsesMessage{{
			Role:    schemas.Ptr(schemas.ResponsesInputMessageRoleUser),
			Content: &schemas.ResponsesMessageContent{ContentStr: schemas.Ptr("weather in Tokyo?")},
		}},
		Params: &schemas.ResponsesParameters{Tools: []schemas.ResponsesTool{tool("lookup_city", false), tool("get_weather", true)}},
	})
	if bifrostErr != nil {
		t.Fatalf("request failed: %v", bifrostErr.Error)
	}

	bodies := upstream.snapshot()
	if len(bodies) != 2 {
		t.Fatalf("want 2 upstream calls, got %d", len(bodies))
	}
	names := func(body string) []string {
		var out []string
		for _, tool := range gjson.Get(body, "tools").Array() {
			out = append(out, tool.Get("name").String())
		}
		return out
	}
	if got := names(bodies[0]); !slices.Equal(got, []string{"lookup_city", "bifrost_tool_search"}) {
		t.Errorf("first call tools = %v, want the eager tool plus the search", got)
	}
	if strings.Contains(bodies[0], "defer_loading") {
		t.Errorf("defer_loading must not reach a model without tool search: %s", bodies[0])
	}
	if got := names(bodies[1]); !slices.Equal(got, []string{"lookup_city", "get_weather", "bifrost_tool_search"}) {
		t.Errorf("second call tools = %v, want the loaded tool too", got)
	}
	if out := gjson.Get(bodies[1], `input.#(type=="function_call_output").output`).String(); !strings.Contains(out, "get_weather") {
		t.Errorf("second call must carry the search result, got input %s", gjson.Get(bodies[1], "input").Raw)
	}

	if len(resp.Output) != 1 || resp.Output[0].Name == nil || *resp.Output[0].Name != "get_weather" {
		t.Fatalf("want only the get_weather call in the response, got %+v", resp.Output)
	}
	if resp.Usage == nil || resp.Usage.InputTokens != 30 || resp.Usage.OutputTokens != 5 {
		t.Errorf("want usage summed across both calls, got %+v", resp.Usage)
	}
}

// turnLogTracer records attached logs separately for each unit's trace.
type turnLogTracer struct {
	schemas.NoOpTracer
	mu   sync.Mutex
	logs map[string][]schemas.PluginLogEntry
}

// CreateTrace allocates a distinct trace for each unit.
func (t *turnLogTracer) CreateTrace(_ string, _ ...string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	id := fmt.Sprintf("turn-%d", len(t.logs))
	t.logs[id] = nil
	return id
}

// AttachPluginLogs appends each phase's logs to its trace.
func (t *turnLogTracer) AttachPluginLogs(id string, logs []schemas.PluginLogEntry) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.logs[id] = append(t.logs[id], logs...)
}

// turnLogPlugin emits diagnostics from both phases, including refused units.
type turnLogPlugin struct {
	catalogProbePlugin
	refuse bool
}

// PreLLMHook records admission and can refuse the unit before provider work.
func (p *turnLogPlugin) PreLLMHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	ctx.Log(schemas.LogLevelInfo, "pre")
	if p.refuse {
		return req, &schemas.LLMPluginShortCircuit{Error: newBifrostErrorFromMsg(schemas.ErrorTypePolicyAccessDenied, "refused")}, nil
	}
	return req, nil, nil
}

// PostLLMHook records settlement while preserving the response and error.
func (p *turnLogPlugin) PostLLMHook(ctx *schemas.BifrostContext, resp *schemas.BifrostResponse, err *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	ctx.Log(schemas.LogLevelInfo, "post")
	return resp, err, nil
}

// incurredCapturePlugin refuses every realtime unit and records the error its post-hook sees.
type incurredCapturePlugin struct {
	catalogProbePlugin
	seen *schemas.BifrostError
}

func (p *incurredCapturePlugin) PreLLMHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	return req, &schemas.LLMPluginShortCircuit{Error: newBifrostErrorFromMsg(schemas.ErrorTypePolicyBudgetExceeded, "budget exhausted")}, nil
}

func (p *incurredCapturePlugin) PostLLMHook(ctx *schemas.BifrostContext, resp *schemas.BifrostResponse, err *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	p.seen = err
	return resp, err, nil
}

// TestRealtimeAdmissionRejectionBillsIncurredUsage (TXE-7383): a realtime settlement reruns
// admission, and a rejection there (a budget spent elsewhere) must not drop usage the vendor
// already billed. The incurred usage on the context reaches the rejection's BilledUsage, which
// the rejecting plugin's own post-hook sees; the caller's usage is not written through. With
// no incurred usage, the rejection carries none.
func TestRealtimeAdmissionRejectionBillsIncurredUsage(t *testing.T) {
	plugin := &incurredCapturePlugin{}
	client, err := Init(context.Background(), schemas.BifrostConfig{
		Account: NewMockAccount(), Logger: NewNoOpLogger(), LLMPlugins: []schemas.LLMPlugin{plugin},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Shutdown)
	req := func() *schemas.BifrostRequest {
		return &schemas.BifrostRequest{
			RequestType:      schemas.RealtimeRequest,
			ResponsesRequest: &schemas.BifrostResponsesRequest{Provider: schemas.XAI, Model: "grok-voice-3.0"},
		}
	}

	incurred := &schemas.BifrostLLMUsage{TextMessages: Ptr(2)}
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	ctx.SetValue(schemas.BifrostContextKeyRealtimeIncurredUsage, incurred)
	if _, preErr := client.RunRealtimeTurnPreHooks(ctx, req()); preErr == nil {
		t.Fatal("expected the refusal")
	}
	if plugin.seen == nil || plugin.seen.ExtraFields.BilledUsage == nil || plugin.seen.ExtraFields.BilledUsage.TextMessages == nil {
		t.Fatalf("the rejection's post-hook saw no incurred usage: %#v", plugin.seen)
	}
	if got := *plugin.seen.ExtraFields.BilledUsage.TextMessages; got != 2 {
		t.Fatalf("billed text messages = %d, want 2", got)
	}
	if final, _ := ctx.Value(schemas.BifrostContextKeyStreamEndIndicator).(bool); !final {
		t.Fatal("the refusal that ends the unit is not marked its final chunk, so governance would not charge it")
	}
	*plugin.seen.ExtraFields.BilledUsage.TextMessages = 99
	if *incurred.TextMessages != 2 {
		t.Fatal("the rejection's BilledUsage aliases the caller's incurred usage")
	}

	plugin.seen = nil
	if _, preErr := client.RunRealtimeTurnPreHooks(schemas.NewBifrostContext(context.Background(), schemas.NoDeadline), req()); preErr == nil {
		t.Fatal("expected the refusal")
	}
	if plugin.seen == nil || plugin.seen.ExtraFields.BilledUsage != nil {
		t.Fatalf("a rejection with nothing incurred carries billed usage: %#v", plugin.seen)
	}
}

// TestRealtimeTurnPluginLogsSurviveContextHandoff checks ordered logs and isolation across units.
func TestRealtimeTurnPluginLogsSurviveContextHandoff(t *testing.T) {
	for _, requestType := range []schemas.RequestType{schemas.RealtimeRequest, schemas.LiveRequest} {
		for _, refuse := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/refuse=%t", requestType, refuse), func(t *testing.T) {
				tracer := &turnLogTracer{logs: make(map[string][]schemas.PluginLogEntry)}
				plugin := &turnLogPlugin{refuse: refuse}
				client, err := Init(context.Background(), schemas.BifrostConfig{
					Account: NewMockAccount(), Logger: NewNoOpLogger(), Tracer: tracer,
					LLMPlugins: []schemas.LLMPlugin{plugin},
				})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(client.Shutdown)
				for unit := 0; unit < 2; unit++ {
					preCtx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
					hooks, preErr := client.RunRealtimeTurnPreHooks(preCtx, &schemas.BifrostRequest{
						RequestType:      requestType,
						ResponsesRequest: &schemas.BifrostResponsesRequest{Provider: schemas.OpenAI, Model: "test-model"},
					})
					if refuse {
						if preErr == nil || hooks != nil {
							t.Fatal("expected refusal")
						}
					} else {
						if preErr != nil || hooks == nil {
							t.Fatalf("admission failed: %v", preErr)
						}
						// Both transports copy values into a fresh context for settlement.
						postCtx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
						for key, value := range preCtx.GetUserValues() {
							postCtx.SetValue(key, value)
						}
						_, postErr := hooks.PostHookRunner(postCtx, &schemas.BifrostResponse{
							ResponsesResponse: &schemas.BifrostResponsesResponse{Model: "test-model"},
						}, nil)
						hooks.Cleanup()
						if postErr != nil {
							t.Fatal(postErr)
						}
					}
					traceID := preCtx.Value(schemas.BifrostContextKeyTraceID).(string)
					logs := tracer.logs[traceID]
					if len(logs) != 2 || logs[0].Message != "pre" || logs[1].Message != "post" {
						t.Fatalf("unit %d logs = %+v, want pre then post exactly once", unit, logs)
					}
					if preCtx.HasPluginLogs() {
						t.Fatal("pre-hook context retained undrained logs")
					}
				}
			})
		}
	}
}

// A primary attempt that already ran a provider-injected tool is not handed to
// fallbacks: a fallback restarts from the original request without the tool
// results and would repeat the tool's side effects, the same reason
// executeRequestWithRetries stops retrying such an attempt.
func TestShouldTryFallbacks_StopsAfterInjectedToolRan(t *testing.T) {
	bifrost := &Bifrost{logger: NewDefaultLogger(schemas.LogLevelError)}
	status := http.StatusServiceUnavailable
	primaryErr := &schemas.BifrostError{StatusCode: &status, Error: &schemas.ErrorField{Message: "service unavailable"}}
	req := &schemas.BifrostRequest{
		RequestType: schemas.ChatCompletionRequest,
		ChatRequest: &schemas.BifrostChatRequest{
			Provider: schemas.OpenAI, Model: "gpt-4o",
			Fallbacks: []schemas.Fallback{{Provider: schemas.Anthropic, Model: "claude-sonnet-4-5"}},
		},
	}

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	if !bifrost.shouldTryFallbacks(ctx, req, primaryErr) {
		t.Fatal("a 503 with configured fallbacks should fall back")
	}
	ctx.SetValue(schemas.BifrostContextKeyInjectedToolsExecuted, true)
	if bifrost.shouldTryFallbacks(ctx, req, primaryErr) {
		t.Fatal("an attempt that ran an injected tool must not fall back")
	}
}

// BenchmarkIsKeySkippingAllowed measures the SkipKeySelection gate every key selection runs
// (upstream 43e55b2a6 added the request-type test for OpenAI passthrough).
func BenchmarkIsKeySkippingAllowed(b *testing.B) {
	cases := []struct {
		name        string
		provider    schemas.ModelProvider
		requestType schemas.RequestType
	}{
		{"anthropic", schemas.Anthropic, schemas.ResponsesRequest},
		{"openai_chat", schemas.OpenAI, schemas.ChatCompletionRequest},
		{"openai_passthrough_stream", schemas.OpenAI, schemas.PassthroughStreamRequest},
		{"gemini", schemas.Gemini, schemas.ChatCompletionRequest},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = isKeySkippingAllowed(c.provider, c.requestType)
			}
		})
	}
}

// TestVideoGenerationKeepsProviderNormalizedSeconds runs MiniMax video creates through the core
// request path. A Hailuo create without seconds is ordered at MiniMax's 6s default, and
// BackfillParams must not overwrite the 6s the provider reports with the caller's empty seconds.
// A duration the model does not take is refused with no upstream call, never clamped (TXE-6428,
// contract C4): H3-Max takes 5 to 15 seconds.
func TestVideoGenerationKeepsProviderNormalizedSeconds(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		calls.Add(1)
		if r.Method != http.MethodPost || (r.URL.Path != "/v1/video_generation" && r.URL.Path != "/v2/video_generation") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"task_id":"424010985738629","base_resp":{"status_code":0,"status_msg":"success"}}`)
	}))
	t.Cleanup(server.Close)

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.MiniMax, 1, 10, server.URL)
	account.SetKeysForProvider(schemas.MiniMax, []schemas.Key{{ID: "k1", Name: "K1", Value: *schemas.NewSecretVar("sk-test-minimax"), Weight: 1, Models: []string{"*"}}})
	client, initErr := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewNoOpLogger()})
	if initErr != nil {
		t.Fatalf("Init failed: %v", initErr)
	}
	t.Cleanup(client.Shutdown)

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	defer ctx.Cancel()
	resp, bifrostErr := client.VideoGenerationRequest(ctx, &schemas.BifrostVideoGenerationRequest{
		Provider: schemas.MiniMax,
		Model:    "MiniMax-Hailuo-02",
		Input:    &schemas.VideoGenerationInput{Prompt: "a dog"},
		Params:   &schemas.VideoGenerationParameters{},
	})
	if bifrostErr != nil {
		t.Fatalf("VideoGenerationRequest: %+v", bifrostErr.Error)
	}
	if resp.Seconds == nil || *resp.Seconds != "6" {
		t.Errorf("response seconds = %v, want the 6s MiniMax orders by default", resp.Seconds)
	}
	if resp.Status != schemas.VideoStatusQueued {
		t.Errorf("status = %s, want queued", resp.Status)
	}

	before := calls.Load()
	refuseCtx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	defer refuseCtx.Cancel()
	_, bifrostErr = client.VideoGenerationRequest(refuseCtx, &schemas.BifrostVideoGenerationRequest{
		Provider: schemas.MiniMax,
		Model:    "MiniMax-H3-Max",
		Input:    &schemas.VideoGenerationInput{Prompt: "a dog"},
		Params:   &schemas.VideoGenerationParameters{Seconds: schemas.Ptr("2")},
	})
	if bifrostErr == nil || bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerUnsupportedParameter {
		t.Fatalf("seconds 2 on H3-Max: err = %+v, want caller_unsupported_parameter", bifrostErr)
	}
	if got := calls.Load() - before; got != 0 {
		t.Errorf("seconds 2 on H3-Max made %d upstream calls, want 0", got)
	}
}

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
	inputImages := func(resp *schemas.BifrostImageGenerationResponse) int {
		if resp.Usage == nil {
			return 0
		}
		return resp.Usage.NumInputImages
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
						t.Fatalf("byteplus answered %s (input images %d), want Ark's image, size and usage", got, inputImages(resp))
					}
					wantBody, wantAnswer, wantInputImages = body, got, inputImages(resp)
					continue
				}
				if body != wantBody {
					t.Errorf("%s sent Ark\n%s\nbyteplus sent\n%s", provider, body, wantBody)
				}
				if got != wantAnswer || inputImages(resp) != wantInputImages {
					t.Errorf("%s answered\n%s (input images %d)\nbyteplus answered\n%s (input images %d)", provider, got, inputImages(resp), wantAnswer, wantInputImages)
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

// A video create with no prompt reaches the provider when it carries another input (Seedance
// takes reference images, reference audio or a draft task with no text), and is refused before
// any provider when it carries nothing to generate from.
func TestVideoGenerationWithoutPromptReachesTheProviderWhenItHasAnInput(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"cgt-1"}`)
	}))
	t.Cleanup(server.Close)

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.BytePlus, 1, 10, server.URL)
	account.SetKeysForProvider(schemas.BytePlus, []schemas.Key{{ID: "k1", Name: "K1", Value: *schemas.NewSecretVar("ark-test"), Weight: 1, Models: []string{"*"}}})
	client, initErr := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewNoOpLogger()})
	if initErr != nil {
		t.Fatalf("Init failed: %v", initErr)
	}
	t.Cleanup(client.Shutdown)

	for _, params := range []*schemas.VideoGenerationParameters{
		{ReferenceImages: schemas.VideoReferenceImages{"https://example.test/a.png"}},
		{LastFrame: "https://example.test/last.png"},
		{ExtraParams: map[string]any{"reference_audios": []string{"https://example.test/a.mp3"}}},
		{ExtraParams: map[string]any{"draft_task_id": "cgt-draft-1"}},
	} {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		before := calls.Load()
		_, bifrostErr := client.VideoGenerationRequest(ctx, &schemas.BifrostVideoGenerationRequest{
			Provider: schemas.BytePlus, Model: "dreamina-seedance-2-5-260628", Input: &schemas.VideoGenerationInput{}, Params: params,
		})
		ctx.Cancel()
		if bifrostErr != nil {
			t.Errorf("%+v: refused: %+v", params, bifrostErr.Error)
		}
		if got := calls.Load() - before; got != 1 {
			t.Errorf("%+v: %d upstream calls, want 1", params, got)
		}
	}

	before := calls.Load()
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	defer ctx.Cancel()
	_, bifrostErr := client.VideoGenerationRequest(ctx, &schemas.BifrostVideoGenerationRequest{
		Provider: schemas.BytePlus, Model: "dreamina-seedance-2-5-260628", Input: &schemas.VideoGenerationInput{},
		Params: &schemas.VideoGenerationParameters{Resolution: "720p", ExtraParams: map[string]any{"reference_audios": []string{}, "draft_task_id": ""}},
	})
	if bifrostErr == nil || bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerInvalidRequest {
		t.Fatalf("a create with nothing to generate from: err = %+v, want caller_invalid_request", bifrostErr)
	}
	if got := calls.Load() - before; got != 0 {
		t.Errorf("a create with nothing to generate from made %d upstream calls, want 0", got)
	}
}

// A provider that does not declare it takes a video create with no prompt (every one but
// Seedance's) gets 400 caller_invalid_request naming prompt for one, before any upstream call:
// its converter requires the prompt, and would otherwise fail the request as an internal error.
func TestVideoGenerationWithoutPromptIsRefusedForAProviderThatNeedsOne(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"video_1","status":"queued"}`)
	}))
	t.Cleanup(server.Close)

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 10, server.URL)
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{{ID: "k1", Name: "K1", Value: *schemas.NewSecretVar("sk-test-openai"), Weight: 1, Models: []string{"*"}}})
	client, initErr := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewNoOpLogger()})
	if initErr != nil {
		t.Fatalf("Init failed: %v", initErr)
	}
	t.Cleanup(client.Shutdown)

	for _, params := range []*schemas.VideoGenerationParameters{
		{ReferenceImages: schemas.VideoReferenceImages{"https://example.test/a.png"}},
		{LastFrame: "https://example.test/last.png"},
	} {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		_, bifrostErr := client.VideoGenerationRequest(ctx, &schemas.BifrostVideoGenerationRequest{
			Provider: schemas.OpenAI, Model: "sora-2", Input: &schemas.VideoGenerationInput{}, Params: params,
		})
		ctx.Cancel()
		if bifrostErr == nil || bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerInvalidRequest ||
			bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != 400 || bifrostErr.Error == nil || bifrostErr.Error.Param != "prompt" {
			t.Errorf("%+v: err = %+v, want 400 caller_invalid_request naming prompt", params, bifrostErr)
		}
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("%d upstream calls, want 0", got)
	}
}

// declaringImageProvider declares that it takes only size for image generation, and
// counts the image generation calls that reach it.
type declaringImageProvider struct {
	schemas.Provider
	calls atomic.Int32
}

func (p *declaringImageProvider) SupportedUnifiedFields(rt schemas.RequestType) ([]string, bool) {
	if rt == schemas.ImageGenerationRequest {
		return []string{"size"}, true
	}
	return nil, false
}

func (p *declaringImageProvider) ImageGeneration(_ *schemas.BifrostContext, _ schemas.Key, _ *schemas.BifrostImageGenerationRequest) (*schemas.BifrostImageGenerationResponse, *schemas.BifrostError) {
	p.calls.Add(1)
	return &schemas.BifrostImageGenerationResponse{Data: []schemas.ImageData{{URL: "https://example.invalid/a.png"}}}, nil
}

// Deepgram through the real request worker (contract C3, C4, C5, C6): with a key named, one
// request is exactly one upstream call, whether Deepgram answers a transcript or an error.
// The named key's value goes in "Authorization: Token", the extra params go in the query, a
// URL-only request goes as the JSON url body, usage is duration × channels, and a vendor 401
// comes back as 401 without a second key being tried. A unified field Deepgram does not take
// is refused before any call.
func TestDeepgramTranscriptionIsOneUpstreamCallWithNamedKey(t *testing.T) {
	type upstreamCall struct {
		auth, path, query, contentType, body string
	}
	var mu sync.Mutex
	var calls []upstreamCall
	status := http.StatusOK
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, upstreamCall{auth: r.Header.Get("Authorization"), path: r.URL.Path, query: r.URL.RawQuery, contentType: r.Header.Get("Content-Type"), body: string(body)})
		answer := status
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answer)
		if answer != http.StatusOK {
			_, _ = w.Write([]byte(`{"err_code":"INVALID_AUTH","err_msg":"Invalid credentials.","request_id":"req_err"}`))
			return
		}
		_, _ = w.Write([]byte(`{"metadata":{"request_id":"req_ok","duration":30.5,"channels":2},"results":{"channels":[{"alternatives":[{"transcript":"thank you for calling"}]},{"alternatives":[{"transcript":"hello"}]}]}}`))
	}))
	defer upstream.Close()
	taken := func() []upstreamCall {
		mu.Lock()
		defer mu.Unlock()
		out := calls
		calls = nil
		return out
	}

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.Deepgram, 4, 256, upstream.URL)
	account.SetKeysForProvider(schemas.Deepgram, []schemas.Key{scenarioKey("deepgram-a", 1), scenarioKey("deepgram-b", 1)})
	// A provider that serves a non-chat operation is configured with no retries (contract C3).
	// With a retry budget, a named key's 401 would come back as 502 upstream_credentials_exhausted.
	account.mu.Lock()
	account.configs[schemas.Deepgram].NetworkConfig.MaxRetries = 0
	account.mu.Unlock()
	client := scenarioClient(t, account, nil, nil)

	namedKeyCtx := func() *schemas.BifrostContext {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		ctx.SetValue(schemas.BifrostContextKeyAPIKeyName, "deepgram-b")
		return ctx
	}
	fileRequest := func() *schemas.BifrostTranscriptionRequest {
		return &schemas.BifrostTranscriptionRequest{
			Provider: schemas.Deepgram,
			Model:    "nova-3",
			Input:    &schemas.TranscriptionInput{File: []byte("ID3fake-mp3"), Filename: "call.mp3"},
			Params: &schemas.TranscriptionParameters{ExtraParams: map[string]interface{}{
				"multichannel": "true",
				"redact":       []string{"pci", "ssn"},
			}},
		}
	}

	resp, bifrostErr := client.TranscriptionRequest(namedKeyCtx(), fileRequest())
	if bifrostErr != nil {
		t.Fatalf("deepgram transcription failed: %s", bifrostErr.GetErrorString())
	}
	got := taken()
	if len(got) != 1 {
		t.Fatalf("upstream calls = %d, want exactly one", len(got))
	}
	if got[0].auth != "Token sk-deepgram-b" || got[0].path != "/v1/listen" || got[0].query != "model=nova-3&multichannel=true&redact=pci&redact=ssn" || got[0].contentType != "audio/mpeg" || got[0].body != "ID3fake-mp3" {
		t.Fatalf("upstream call = %+v, want the named key, the options as query parameters and the audio as the body", got[0])
	}
	if resp.Text != "thank you for calling\nhello" || resp.Usage == nil || resp.Usage.Type != "duration" || resp.Usage.Seconds == nil || *resp.Usage.Seconds != 61 {
		t.Fatalf("text = %q, usage = %+v; want both channels and {type: duration, seconds: 61}", resp.Text, resp.Usage)
	}
	if resp.ExtraFields.Provider != schemas.Deepgram || resp.ExtraFields.RoutingInfo.Key != "deepgram-b" {
		t.Fatalf("extra fields = %+v, want provider deepgram served by the named key", resp.ExtraFields)
	}

	// URL-only: Deepgram declares it takes one, so the request reaches it as the JSON url body.
	urlRequest := fileRequest()
	urlRequest.Input = &schemas.TranscriptionInput{}
	urlRequest.Params.ExtraParams = map[string]interface{}{schemas.TranscriptionURLParam: "https://example.com/audio/clip.m4a"}
	if _, bifrostErr = client.TranscriptionRequest(namedKeyCtx(), urlRequest); bifrostErr != nil {
		t.Fatalf("deepgram URL-only transcription failed: %s", bifrostErr.GetErrorString())
	}
	got = taken()
	if len(got) != 1 || got[0].contentType != "application/json" || got[0].body != `{"url":"https://example.com/audio/clip.m4a"}` || got[0].query != "model=nova-3" {
		t.Fatalf("upstream calls = %+v, want one call with the JSON url body and no url in the query", got)
	}

	// A vendor error with the key named: the vendor's status, error_type, and no second key.
	mu.Lock()
	status = http.StatusUnauthorized
	mu.Unlock()
	_, bifrostErr = client.TranscriptionRequest(namedKeyCtx(), fileRequest())
	if bifrostErr == nil {
		t.Fatal("a vendor 401 must come back as an error")
	}
	if got = taken(); len(got) != 1 || got[0].auth != "Token sk-deepgram-b" {
		t.Fatalf("upstream calls = %+v, want exactly one, with the named key", got)
	}
	if bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != http.StatusUnauthorized || bifrostErr.Error == nil || bifrostErr.Error.Message != "Invalid credentials." {
		t.Fatalf("error = %v / %+v, want the vendor's 401 and text", bifrostErr.StatusCode, bifrostErr.Error)
	}
	if errorType := bifrostErr.ResolveErrorType(); errorType != schemas.ErrorTypeProviderAuthFailed {
		t.Fatalf("error_type = %q, want provider_auth_failed", errorType)
	}

	// A unified field Deepgram does not take: refused before a key is chosen, no upstream call.
	undeliverable := fileRequest()
	undeliverable.Params.TimestampGranularities = []string{"word"}
	_, bifrostErr = client.TranscriptionRequest(namedKeyCtx(), undeliverable)
	if bifrostErr == nil || bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerUnsupportedParameter || bifrostErr.Error.Param != "timestamp_granularities" {
		t.Fatalf("error = %+v, want caller_unsupported_parameter naming timestamp_granularities", bifrostErr)
	}
	if got = taken(); len(got) != 0 {
		t.Fatalf("upstream calls = %d for a refused request, want none", len(got))
	}
}

// BF4 through the real request worker: a unified field the provider did not declare is a
// 400 caller_unsupported_parameter naming the field, and the provider is never called.
// The declared-only request is the control: it reaches the provider.
func TestRequestWorkerRejectsUndeclaredUnifiedFieldBeforeUpstream(t *testing.T) {
	account := NewMockAccount()
	account.AddProvider(schemas.OpenAI, 1, 4)
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{{
		ID: "k", Value: *schemas.NewSecretVar("sk-test"), Models: schemas.WhiteList{"*"}, Weight: 100,
	}})
	client, err := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewNoOpLogger()})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(client.Shutdown)
	cfg, err := account.GetConfigForProvider(schemas.OpenAI)
	if err != nil {
		t.Fatalf("GetConfigForProvider: %v", err)
	}
	cfg.NetworkConfig.MaxRetries = 0

	upstream := &declaringImageProvider{Provider: openaiprovider.NewOpenAIProvider(cfg, NewNoOpLogger())}
	pq := &ProviderQueue{queue: make(chan *ChannelMessage, 2), done: make(chan struct{})}
	var wg sync.WaitGroup
	wg.Add(1)
	go client.requestWorker(upstream, cfg, pq, &wg)
	t.Cleanup(func() { pq.signalClosing(); wg.Wait() })

	send := func(params *schemas.ImageGenerationParameters) *schemas.BifrostError {
		t.Helper()
		ctx, cancel := schemas.NewBifrostContextWithCancel(context.Background())
		defer cancel()
		tracer := client.getTracer()
		ctx.SetValue(schemas.BifrostContextKeyTracer, tracer)
		ctx.SetValue(schemas.BifrostContextKeyTraceID, tracer.CreateTrace(""))
		msg := client.getChannelMessage(schemas.BifrostRequest{
			RequestType: schemas.ImageGenerationRequest,
			ImageGenerationRequest: &schemas.BifrostImageGenerationRequest{
				Provider: schemas.OpenAI, Model: "gpt-image-1",
				Input:  &schemas.ImageGenerationInput{Prompt: "a cat"},
				Params: params,
			},
		})
		msg.Context = ctx
		pq.queue <- msg
		select {
		case <-msg.Response:
			return nil
		case e := <-msg.Err:
			return &e
		case <-time.After(5 * time.Second):
			t.Fatal("worker never answered")
		}
		return nil
	}

	bErr := send(&schemas.ImageGenerationParameters{N: schemas.Ptr(2), Size: schemas.Ptr("1024x1024")})
	if bErr == nil {
		t.Fatal("a request carrying the undeclared field n was served")
	}
	if bErr.StatusCode == nil || *bErr.StatusCode != 400 {
		t.Fatalf("status = %v, want 400", bErr.StatusCode)
	}
	if bErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerUnsupportedParameter {
		t.Fatalf("error_type = %q, want %q", bErr.ExtraFields.ErrorType, schemas.ErrorTypeCallerUnsupportedParameter)
	}
	if bErr.Error == nil || bErr.Error.Param != "n" {
		t.Fatalf("error.param = %+v, want n", bErr.Error)
	}
	if got := upstream.calls.Load(); got != 0 {
		t.Fatalf("the provider was called %d times for a rejected request, want 0", got)
	}

	if bErr := send(&schemas.ImageGenerationParameters{Size: schemas.Ptr("1024x1024")}); bErr != nil {
		t.Fatalf("a declared-only request was refused: %+v", bErr.Error)
	}
	if got := upstream.calls.Load(); got != 1 {
		t.Fatalf("the declared-only request reached the provider %d times, want 1", got)
	}
}

// TestBatchFollowUpsHonourNamedKey pins contract C3 for batch follow-up operations: once the
// caller names a key (x-bf-api-key, x-bf-api-key-id), retrieve, cancel and results send
// upstream with that key only, and the response reports it. The batch belongs to key B, so
// walking the provider's keys in id order would call key A first.
func TestBatchFollowUpsHonourNamedKey(t *testing.T) {
	var mu sync.Mutex
	callsByAuth := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		callsByAuth[auth]++
		mu.Unlock()
		if auth != "Bearer sk-b" {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"message":"No batch found","type":"invalid_request_error","code":"not_found"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/content"):
			fmt.Fprint(w, `{"id":"batch_req_1","custom_id":"line-1","response":{"status_code":200,"request_id":"req_1","body":{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4o-mini","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}},"error":null}`+"\n")
		case strings.HasSuffix(r.URL.Path, "/cancel"):
			fmt.Fprint(w, `{"id":"batch_1","object":"batch","status":"cancelling"}`)
		default:
			fmt.Fprint(w, `{"id":"batch_1","object":"batch","endpoint":"/v1/chat/completions","status":"completed","output_file_id":"file-out"}`)
		}
	}))
	defer server.Close()

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 10, server.URL)
	batchKey := func(id, name, value string, batch bool) schemas.Key {
		return schemas.Key{ID: id, Name: name, Value: *schemas.NewSecretVar(value), Models: schemas.WhiteList{"*"}, Weight: 1, UseForBatchAPI: schemas.Ptr(batch)}
	}
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
		batchKey("key-a", "tk-key-a", "sk-a", true),
		batchKey("key-b", "tk-key-b", "sk-b", true),
		batchKey("key-c", "tk-key-c", "sk-c", false),
	})
	bifrost, err := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewDefaultLogger(schemas.LogLevelError)})
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	defer bifrost.Shutdown()

	reset := func() {
		mu.Lock()
		defer mu.Unlock()
		callsByAuth = map[string]int{}
	}
	snapshot := func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		out := map[string]int{}
		for k, v := range callsByAuth {
			out[k] = v
		}
		return out
	}
	named := func(contextKey schemas.BifrostContextKey, value string) *schemas.BifrostContext {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		ctx.SetValue(contextKey, value)
		return ctx
	}

	for _, pin := range []struct {
		name       string
		contextKey schemas.BifrostContextKey
		value      string
	}{
		{"by name", schemas.BifrostContextKeyAPIKeyName, "tk-key-b"},
		{"by id", schemas.BifrostContextKeyAPIKeyID, "key-b"},
	} {
		t.Run("retrieve "+pin.name, func(t *testing.T) {
			reset()
			resp, bErr := bifrost.BatchRetrieveRequest(named(pin.contextKey, pin.value), &schemas.BifrostBatchRetrieveRequest{Provider: schemas.OpenAI, BatchID: "batch_1"})
			if bErr != nil {
				t.Fatalf("BatchRetrieveRequest: %v", bErr.Error.Message)
			}
			if got := snapshot(); len(got) != 1 || got["Bearer sk-b"] != 1 {
				t.Fatalf("upstream calls by key = %v, want exactly one call with key B", got)
			}
			if resp.ExtraFields.RoutingInfo.Key != "tk-key-b" {
				t.Fatalf("routing_info.key = %q, want tk-key-b", resp.ExtraFields.RoutingInfo.Key)
			}
		})
		t.Run("cancel "+pin.name, func(t *testing.T) {
			reset()
			resp, bErr := bifrost.BatchCancelRequest(named(pin.contextKey, pin.value), &schemas.BifrostBatchCancelRequest{Provider: schemas.OpenAI, BatchID: "batch_1"})
			if bErr != nil {
				t.Fatalf("BatchCancelRequest: %v", bErr.Error.Message)
			}
			if got := snapshot(); len(got) != 1 || got["Bearer sk-b"] != 1 {
				t.Fatalf("upstream calls by key = %v, want exactly one call with key B", got)
			}
			if resp.ExtraFields.RoutingInfo.Key != "tk-key-b" {
				t.Fatalf("routing_info.key = %q, want tk-key-b", resp.ExtraFields.RoutingInfo.Key)
			}
		})
		t.Run("results "+pin.name, func(t *testing.T) {
			reset()
			resp, bErr := bifrost.BatchResultsRequest(named(pin.contextKey, pin.value), &schemas.BifrostBatchResultsRequest{Provider: schemas.OpenAI, BatchID: "batch_1"})
			if bErr != nil {
				t.Fatalf("BatchResultsRequest: %v", bErr.Error.Message)
			}
			// Results are a retrieve plus the output file download: two calls, both with key B.
			if got := snapshot(); len(got) != 1 || got["Bearer sk-b"] != 2 {
				t.Fatalf("upstream calls by key = %v, want two calls, both with key B", got)
			}
			if resp.ExtraFields.RoutingInfo.Key != "tk-key-b" {
				t.Fatalf("routing_info.key = %q, want tk-key-b", resp.ExtraFields.RoutingInfo.Key)
			}
			if len(resp.Results) != 1 || resp.Results[0].CustomID != "line-1" {
				t.Fatalf("results = %+v, want the one line of the output file", resp.Results)
			}
			if resp.Partial {
				t.Fatal("the whole result set was marked partial")
			}
			paged, bErr := bifrost.BatchResultsRequest(named(pin.contextKey, pin.value), &schemas.BifrostBatchResultsRequest{Provider: schemas.OpenAI, BatchID: "batch_1", Limit: 50})
			if bErr != nil {
				t.Fatalf("paged BatchResultsRequest: %v", bErr.Error.Message)
			}
			if !paged.Partial {
				t.Fatal("a paged read was not marked partial, so batch accounting would settle the batch from one page")
			}
		})
	}

	t.Run("a named key's vendor error comes back without trying another key", func(t *testing.T) {
		reset()
		_, bErr := bifrost.BatchRetrieveRequest(named(schemas.BifrostContextKeyAPIKeyName, "tk-key-a"), &schemas.BifrostBatchRetrieveRequest{Provider: schemas.OpenAI, BatchID: "batch_1"})
		if bErr == nil || bErr.StatusCode == nil || *bErr.StatusCode != http.StatusNotFound {
			t.Fatalf("error = %+v, want the vendor's 404", bErr)
		}
		if got := snapshot(); len(got) != 1 || got["Bearer sk-a"] != 1 {
			t.Fatalf("upstream calls by key = %v, want exactly one call with key A", got)
		}
		if bErr.ExtraFields.RoutingInfo.Key != "tk-key-a" {
			t.Fatalf("error routing_info.key = %q, want tk-key-a", bErr.ExtraFields.RoutingInfo.Key)
		}
	})

	for _, tc := range []struct {
		name       string
		contextKey schemas.BifrostContextKey
		value      string
	}{
		{"unknown name", schemas.BifrostContextKeyAPIKeyName, "tk-key-missing"},
		{"unknown id", schemas.BifrostContextKeyAPIKeyID, "key-missing"},
		{"key not enabled for batch", schemas.BifrostContextKeyAPIKeyName, "tk-key-c"},
	} {
		t.Run("a named key that is not eligible is a 400 with no upstream call: "+tc.name, func(t *testing.T) {
			reset()
			_, bErr := bifrost.BatchRetrieveRequest(named(tc.contextKey, tc.value), &schemas.BifrostBatchRetrieveRequest{Provider: schemas.OpenAI, BatchID: "batch_1"})
			if bErr == nil || bErr.StatusCode == nil || *bErr.StatusCode != http.StatusBadRequest {
				t.Fatalf("error = %+v, want a 400", bErr)
			}
			if !strings.Contains(bErr.Error.Message, tc.value) {
				t.Fatalf("error message %q does not name the key %q", bErr.Error.Message, tc.value)
			}
			if got := snapshot(); len(got) != 0 {
				t.Fatalf("upstream calls by key = %v, want none", got)
			}
		})
	}

	t.Run("no named key keeps walking the batch-enabled keys", func(t *testing.T) {
		reset()
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		resp, bErr := bifrost.BatchRetrieveRequest(ctx, &schemas.BifrostBatchRetrieveRequest{Provider: schemas.OpenAI, BatchID: "batch_1"})
		if bErr != nil {
			t.Fatalf("BatchRetrieveRequest: %v", bErr.Error.Message)
		}
		if got := snapshot(); got["Bearer sk-a"] != 1 || got["Bearer sk-b"] != 1 || got["Bearer sk-c"] != 0 {
			t.Fatalf("upstream calls by key = %v, want key A then key B", got)
		}
		if resp.ExtraFields.RoutingInfo.Key != "" {
			t.Fatalf("routing_info.key = %q, want empty: core does not know which of several keys served", resp.ExtraFields.RoutingInfo.Key)
		}
	})
}

// BenchmarkGetKeysForBatchAndFileOps measures the key pool a batch or file follow-up
// operation (retrieve, cancel, results) is given: every eligible key when the caller names
// none, and the one key the caller named by name or by id. The named-key lookup runs after
// the existing filter over the provider's keys, so the unnamed case pays two context reads
// and no allocation beyond what it paid before.
func BenchmarkGetKeysForBatchAndFileOps(b *testing.B) {
	account := NewMockAccount()
	account.AddProvider(schemas.OpenAI, 1, 10)
	keys := make([]schemas.Key, 0, 8)
	for i := range 8 {
		keys = append(keys, schemas.Key{
			ID:             fmt.Sprintf("key-%d", i),
			Name:           fmt.Sprintf("tk-key-%d", i),
			Value:          *schemas.NewSecretVar(fmt.Sprintf("sk-%d", i)),
			Models:         schemas.WhiteList{"*"},
			Weight:         1,
			UseForBatchAPI: schemas.Ptr(true),
		})
	}
	account.SetKeysForProvider(schemas.OpenAI, keys)
	bifrost := &Bifrost{account: account, logger: NewDefaultLogger(schemas.LogLevelError), keySelector: keyselectors.WeightedRandom}

	for _, bc := range []struct {
		name       string
		contextKey schemas.BifrostContextKey
		value      string
		wantKeys   int
	}{
		{"no named key", "", "", 8},
		{"named by name", schemas.BifrostContextKeyAPIKeyName, "tk-key-7", 1},
		{"named by id", schemas.BifrostContextKeyAPIKeyID, "key-7", 1},
	} {
		b.Run(bc.name, func(b *testing.B) {
			ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
			if bc.contextKey != "" {
				ctx.SetValue(bc.contextKey, bc.value)
			}
			b.ReportAllocs()
			for b.Loop() {
				pool, err := bifrost.getKeysForBatchAndFileOps(ctx, schemas.OpenAI, schemas.OpenAI, nil, true)
				if err != nil || len(pool) != bc.wantKeys {
					b.Fatalf("pool = %d keys, err %v, want %d", len(pool), err, bc.wantKeys)
				}
			}
		})
	}
}

// A results response is partial when the caller asked for a page or more lines follow; the
// last page of a paged read is partial too, though nothing follows it.
func TestIsPartialBatchResults(t *testing.T) {
	cursor := "djE6MDoxMDI0"
	blank := "  "
	cases := []struct {
		name     string
		request  *schemas.BifrostBatchResultsRequest
		response *schemas.BifrostBatchResultsResponse
		want     bool
	}{
		{"whole result set", &schemas.BifrostBatchResultsRequest{}, &schemas.BifrostBatchResultsResponse{}, false},
		{"a blank cursor is no cursor", &schemas.BifrostBatchResultsRequest{After: &blank}, &schemas.BifrostBatchResultsResponse{}, false},
		{"first page", &schemas.BifrostBatchResultsRequest{Limit: 100}, &schemas.BifrostBatchResultsResponse{HasMore: true}, true},
		{"a limit larger than the batch", &schemas.BifrostBatchResultsRequest{Limit: 100}, &schemas.BifrostBatchResultsResponse{}, true},
		{"last page", &schemas.BifrostBatchResultsRequest{After: &cursor}, &schemas.BifrostBatchResultsResponse{}, true},
		{"a provider that pages on its own", &schemas.BifrostBatchResultsRequest{}, &schemas.BifrostBatchResultsResponse{HasMore: true}, true},
		{"no request", nil, &schemas.BifrostBatchResultsResponse{}, false},
	}
	for _, tc := range cases {
		if got := isPartialBatchResults(tc.request, tc.response); got != tc.want {
			t.Errorf("%s: partial = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A transcription that carries only an audio URL (contract C4) is input the provider decides on.
// Groq takes it: one upstream call with the named key, the URL as the "url" form field and no file
// part, and the verbose_json duration reported as usage (C5). OpenAI does not: 400
// caller_unsupported_parameter naming "url", refused before a key is chosen, with no upstream call.
func TestTranscriptionURLOnlyReachesOnlyProvidersThatTakeAURL(t *testing.T) {
	const audioURL = "https://example.com/audio/clip.m4a"
	type upstreamCall struct {
		auth, url, model string
		hasFile          bool
	}
	var mu sync.Mutex
	var calls []upstreamCall
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := upstreamCall{auth: r.Header.Get("Authorization")}
		if err := r.ParseMultipartForm(1 << 20); err == nil {
			call.url = r.FormValue("url")
			call.model = r.FormValue("model")
			_, call.hasFile = r.MultipartForm.File["file"]
		}
		mu.Lock()
		calls = append(calls, call)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"task":"transcribe","language":"English","duration":12.4,"text":"hello","x_groq":{"id":"req_1"}}`))
	}))
	defer upstream.Close()

	account := NewMockAccount()
	for _, provider := range []schemas.ModelProvider{schemas.Groq, schemas.OpenAI} {
		account.AddProviderWithBaseURL(provider, 4, 256, upstream.URL)
		account.SetKeysForProvider(provider, []schemas.Key{scenarioKey(string(provider)+"-a", 1), scenarioKey(string(provider)+"-b", 1)})
	}
	client := scenarioClient(t, account, nil, nil)

	responseFormat := "verbose_json"
	urlOnly := func(provider schemas.ModelProvider) *schemas.BifrostTranscriptionRequest {
		return &schemas.BifrostTranscriptionRequest{
			Provider: provider,
			Model:    "whisper-large-v3-turbo",
			Input:    &schemas.TranscriptionInput{},
			Params: &schemas.TranscriptionParameters{
				ResponseFormat: &responseFormat,
				ExtraParams:    map[string]interface{}{schemas.TranscriptionURLParam: audioURL},
			},
		}
	}

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	ctx.SetValue(schemas.BifrostContextKeyAPIKeyName, "groq-b")
	resp, bifrostErr := client.TranscriptionRequest(ctx, urlOnly(schemas.Groq))
	if bifrostErr != nil {
		t.Fatalf("groq URL-only transcription failed: %s", bifrostErr.GetErrorString())
	}
	if resp.Usage == nil || resp.Usage.Type != "duration" || resp.Usage.Seconds == nil || *resp.Usage.Seconds != 12.4 {
		t.Fatalf("usage = %+v, want {type: duration, seconds: 12.4}", resp.Usage)
	}
	mu.Lock()
	got := append([]upstreamCall(nil), calls...)
	mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("upstream calls = %d, want exactly one", len(got))
	}
	if got[0].auth != "Bearer sk-groq-b" || got[0].url != audioURL || got[0].model != "whisper-large-v3-turbo" || got[0].hasFile {
		t.Fatalf("upstream call = %+v, want the named key, the url field and no file part", got[0])
	}

	ctx = schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	_, bifrostErr = client.TranscriptionRequest(ctx, urlOnly(schemas.OpenAI))
	if bifrostErr == nil {
		t.Fatal("openai takes no audio url; the request must be refused")
	}
	if bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %v, want 400", bifrostErr.StatusCode)
	}
	if bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerUnsupportedParameter || bifrostErr.Error == nil || bifrostErr.Error.Param != "url" {
		t.Fatalf("error = %+v / %+v, want caller_unsupported_parameter with param url", bifrostErr.ExtraFields, bifrostErr.Error)
	}
	if bifrostErr.ExtraFields.Provider != schemas.OpenAI {
		t.Fatalf("error provider = %q, want openai", bifrostErr.ExtraFields.Provider)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 {
		t.Fatalf("upstream calls = %d after the refused request, want still one", len(calls))
	}

	// With neither a file nor a URL there is still no input.
	ctx = schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	noInput := urlOnly(schemas.Groq)
	noInput.Params.ExtraParams = nil
	if _, bifrostErr = client.TranscriptionRequest(ctx, noInput); bifrostErr == nil || !strings.Contains(bifrostErr.Error.Message, "transcription input not provided") {
		t.Fatalf("a request with no file and no url must be refused as missing input, got %v", bifrostErr)
	}
}

// imageTaskStubProvider answers every image task call with a queued task and nothing else.
type imageTaskStubProvider struct {
	stubProvider
}

func (imageTaskStubProvider) ImageGenerationTask(*schemas.BifrostContext, schemas.Key, *schemas.BifrostImageGenerationRequest) (*schemas.BifrostImageTaskResponse, *schemas.BifrostError) {
	return &schemas.BifrostImageTaskResponse{ID: "t1:dashscope", Status: schemas.VideoStatusQueued, Data: []schemas.TaskArtifact{}}, nil
}

func (imageTaskStubProvider) ImageEditTask(*schemas.BifrostContext, schemas.Key, *schemas.BifrostImageEditRequest) (*schemas.BifrostImageTaskResponse, *schemas.BifrostError) {
	return &schemas.BifrostImageTaskResponse{ID: "t2:dashscope", Status: schemas.VideoStatusQueued, Data: []schemas.TaskArtifact{}}, nil
}

func (imageTaskStubProvider) ImageTaskRetrieve(*schemas.BifrostContext, schemas.Key, *schemas.BifrostImageTaskRetrieveRequest) (*schemas.BifrostImageTaskResponse, *schemas.BifrostError) {
	return &schemas.BifrostImageTaskResponse{ID: "t1:dashscope", Status: schemas.VideoStatusCompleted, Data: []schemas.TaskArtifact{}}, nil
}

// TXE-7050: an image task create, the one billed image task response, carries the size and tier
// it asked for (BilledParameters), filled by core for every image task provider, so the cost path
// prices it at that tier. The query is not billed and is not filled. Nothing filled is serialised.
func TestHandleProviderRequest_ImageTaskCreateCarriesItsPricingDimensions(t *testing.T) {
	provider := imageTaskStubProvider{stubProvider{key: schemas.DashScope}}
	dispatch := func(req schemas.BifrostRequest) *schemas.BifrostImageTaskResponse {
		t.Helper()
		msg := &ChannelMessage{Context: schemas.NewBifrostContext(context.Background(), schemas.NoDeadline), BifrostRequest: req}
		response, bifrostErr := (&Bifrost{}).handleProviderRequest(provider, &schemas.ProviderConfig{}, msg, schemas.Key{}, nil)
		if bifrostErr != nil {
			t.Fatalf("%s: %v", req.RequestType, bifrostErr.Error)
		}
		return response.ImageTaskResponse
	}

	generation := dispatch(schemas.BifrostRequest{RequestType: schemas.ImageGenerationTaskRequest, ImageGenerationRequest: &schemas.BifrostImageGenerationRequest{
		Provider: schemas.DashScope, Model: "wan2.6-image", Input: &schemas.ImageGenerationInput{Prompt: "x"},
		Params: &schemas.ImageGenerationParameters{Resolution: "2K", Quality: schemas.Ptr("high")},
	}})
	if p := generation.BilledParameters; p == nil || p.Resolution != "2K" || p.Quality != "high" {
		t.Fatalf("generation task billed parameters = %+v, want resolution 2K and quality high", p)
	}
	edit := dispatch(schemas.BifrostRequest{RequestType: schemas.ImageEditTaskRequest, ImageEditRequest: &schemas.BifrostImageEditRequest{
		Provider: schemas.DashScope, Model: "wan2.6-image",
		Input:  &schemas.ImageEditInput{Prompt: "x", Images: []schemas.ImageInput{{URL: "https://example.test/a.png"}}},
		Params: &schemas.ImageEditParameters{Size: schemas.Ptr("1280x1280")},
	}})
	if p := edit.BilledParameters; p == nil || p.Size != "1280x1280" {
		t.Fatalf("edit task billed parameters = %+v, want size 1280x1280", p)
	}
	// A size the provider accepted as 2048*2048 or 2048X2048 is kept the way pricing reads it.
	for _, spelled := range []string{"2048*2048", "2048X2048", "+2048*02048", " 2048x2048 "} {
		normalized := &schemas.BifrostImageTaskResponse{}
		normalized.BackfillCreateParams(&schemas.BifrostRequest{RequestType: schemas.ImageGenerationTaskRequest, ImageGenerationRequest: &schemas.BifrostImageGenerationRequest{
			Params: &schemas.ImageGenerationParameters{Size: schemas.Ptr(spelled)},
		}})
		if p := normalized.BilledParameters; p == nil || p.Size != "2048x2048" {
			t.Fatalf("size %s: billed parameters %+v, want size 2048x2048", spelled, p)
		}
	}
	// A provider that read the dimensions from a raw body core never parsed keeps them.
	preset := &schemas.BifrostImageTaskResponse{BilledParameters: &schemas.ImageGenerationResponseParameters{Resolution: "4K"}}
	preset.BackfillCreateParams(&schemas.BifrostRequest{RequestType: schemas.ImageGenerationTaskRequest, ImageGenerationRequest: &schemas.BifrostImageGenerationRequest{
		Params: &schemas.ImageGenerationParameters{Resolution: "1K"},
	}})
	if preset.BilledParameters.Resolution != "4K" {
		t.Fatalf("a provider-set tier was replaced: %+v", preset.BilledParameters)
	}
	query := dispatch(schemas.BifrostRequest{RequestType: schemas.ImageTaskRetrieveRequest, ImageTaskRetrieveRequest: &schemas.BifrostImageTaskRetrieveRequest{Provider: schemas.DashScope, ID: "t1"}})
	if query.BilledParameters != nil {
		t.Fatalf("query billed parameters = %+v, want none", query.BilledParameters)
	}
	encoded, err := json.Marshal(generation)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "2K") || strings.Contains(string(encoded), "usage") {
		t.Fatalf("the task object serialises Bifrost's own pricing dimensions: %s", encoded)
	}
}

// videoTaskProvider is a provider whose video create takes the unified fields it declares
// (schemas.UnifiedFieldDeclarer). Everything else comes from the embedded real OpenAI provider.
type videoTaskProvider struct {
	schemas.Provider
	supported []string // nil = declares nothing for video create

	creates   atomic.Int64
	gotParams atomic.Pointer[schemas.VideoGenerationParameters]
}

func (p *videoTaskProvider) SupportedUnifiedFields(requestType schemas.RequestType) ([]string, bool) {
	if requestType != schemas.VideoGenerationRequest || p.supported == nil {
		return nil, false
	}
	return p.supported, true
}

func (p *videoTaskProvider) VideoGeneration(_ *schemas.BifrostContext, _ schemas.Key, req *schemas.BifrostVideoGenerationRequest) (*schemas.BifrostVideoGenerationResponse, *schemas.BifrostError) {
	p.creates.Add(1)
	p.gotParams.Store(req.Params)
	return &schemas.BifrostVideoGenerationResponse{ID: "task_1:openai", Status: schemas.VideoStatusQueued, ProviderStatus: "queued"}, nil
}

// cancellableVideoTaskProvider adds a vendor cancel API (schemas.VideoCanceller) and records the
// key every cancel call was made with.
type cancellableVideoTaskProvider struct {
	*videoTaskProvider
	mu         sync.Mutex
	cancelKeys []string
	cancelIDs  []string
}

func (p *cancellableVideoTaskProvider) VideoCancel(_ *schemas.BifrostContext, key schemas.Key, req *schemas.BifrostVideoCancelRequest) (*schemas.BifrostVideoGenerationResponse, *schemas.BifrostError) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cancelKeys = append(p.cancelKeys, key.Name)
	p.cancelIDs = append(p.cancelIDs, req.ID)
	return &schemas.BifrostVideoGenerationResponse{ID: req.ID + ":openai", Status: schemas.VideoStatusCancelled, ProviderStatus: "cancelled"}, nil
}

// referenceVideoTaskProvider adds a vendor query by the caller's own task id
// (schemas.VideoClientReferenceRetriever) and records which query each retrieve used.
type referenceVideoTaskProvider struct {
	*videoTaskProvider
	mu          sync.Mutex
	byTaskID    []string
	byReference []string
	keys        []string
}

func (p *referenceVideoTaskProvider) VideoRetrieve(_ *schemas.BifrostContext, key schemas.Key, req *schemas.BifrostVideoRetrieveRequest) (*schemas.BifrostVideoGenerationResponse, *schemas.BifrostError) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.byTaskID = append(p.byTaskID, req.ID)
	p.keys = append(p.keys, key.Name)
	return &schemas.BifrostVideoGenerationResponse{ID: "vendor_1:openai", Status: schemas.VideoStatusInProgress, ProviderStatus: "processing"}, nil
}

func (p *referenceVideoTaskProvider) VideoRetrieveByClientReferenceID(_ *schemas.BifrostContext, key schemas.Key, req *schemas.BifrostVideoRetrieveRequest) (*schemas.BifrostVideoGenerationResponse, *schemas.BifrostError) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.byReference = append(p.byReference, req.ID)
	p.keys = append(p.keys, key.Name)
	return &schemas.BifrostVideoGenerationResponse{ID: "vendor_1:openai", Status: schemas.VideoStatusInProgress, ProviderStatus: "processing"}, nil
}

// runVideoTaskRequest sends one request through a request worker bound to provider, the way
// tryRequest hands it over, and returns what the worker answers. upstreamCalls counts every HTTP
// request that reached the provider's base URL. keyName, when set, names the key as x-bf-api-key
// does.
func runVideoTaskRequest(t *testing.T, wrap func(schemas.Provider) schemas.Provider, req schemas.BifrostRequest, keyName string) (resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError, upstreamCalls int64) {
	t.Helper()
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(server.Close)

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 4, server.URL)
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
		{ID: "k1", Name: "K1", Value: *schemas.NewSecretVar("sk-test-1"), Weight: 1, Models: schemas.WhiteList{"*"}},
		{ID: "k2", Name: "K2", Value: *schemas.NewSecretVar("sk-test-2"), Weight: 1, Models: schemas.WhiteList{"*"}},
	})
	client, initErr := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewNoOpLogger()})
	if initErr != nil {
		t.Fatalf("Init failed: %v", initErr)
	}
	t.Cleanup(client.Shutdown)
	cfg, err := account.GetConfigForProvider(schemas.OpenAI)
	if err != nil {
		t.Fatalf("GetConfigForProvider: %v", err)
	}

	pq := &ProviderQueue{queue: make(chan *ChannelMessage, 1), done: make(chan struct{})}
	var wg sync.WaitGroup
	wg.Add(1)
	go client.requestWorker(wrap(openaiprovider.NewOpenAIProvider(cfg, NewNoOpLogger())), cfg, pq, &wg)
	defer func() {
		pq.signalClosing()
		wg.Wait()
	}()

	ctx, cancel := schemas.NewBifrostContextWithCancel(context.Background())
	defer cancel()
	tracer := client.getTracer()
	ctx.SetValue(schemas.BifrostContextKeyTracer, tracer)
	ctx.SetValue(schemas.BifrostContextKeyTraceID, tracer.CreateTrace(""))
	if keyName != "" {
		ctx.SetValue(schemas.BifrostContextKeyAPIKeyName, keyName)
	}
	msg := client.getChannelMessage(req)
	msg.Context = ctx
	pq.queue <- msg

	select {
	case resp = <-msg.Response:
	case e := <-msg.Err:
		bifrostErr = &e
	case <-time.After(10 * time.Second):
		t.Fatal("the worker never answered")
	}
	return resp, bifrostErr, calls.Load()
}

func videoCreateWithControl(control schemas.TaskControlParameters) schemas.BifrostRequest {
	return schemas.BifrostRequest{
		RequestType: schemas.VideoGenerationRequest,
		VideoGenerationRequest: &schemas.BifrostVideoGenerationRequest{
			Provider: schemas.OpenAI,
			Model:    "sora-2",
			Input:    &schemas.VideoGenerationInput{Prompt: "a dog"},
			Params:   &schemas.VideoGenerationParameters{TaskControlParameters: control},
		},
	}
}

// TXE-6521 (contract C7 BF12): a task control field reaches a provider that declares it, typed
// and unchanged; a provider that does not take it never sees the request, and no call is made
// upstream: 400 caller_unsupported_parameter naming the field.
func TestVideoCreateTaskControlFields(t *testing.T) {
	control := schemas.TaskControlParameters{
		CallbackURL:         schemas.Ptr("https://hooks.tokun.sh/v/task_1"),
		ClientReferenceID:   schemas.Ptr("task_1"),
		ExpiresAfterSeconds: schemas.Ptr(7200),
		OutputStorageURI:    schemas.Ptr("gs://bucket/task_1/"),
	}

	t.Run("declared fields reach the provider", func(t *testing.T) {
		provider := &videoTaskProvider{supported: schemas.TaskControlFields}
		resp, bifrostErr, _ := runVideoTaskRequest(t, func(base schemas.Provider) schemas.Provider {
			provider.Provider = base
			return provider
		}, videoCreateWithControl(control), "")
		if bifrostErr != nil {
			t.Fatalf("create refused: %+v", bifrostErr.Error)
		}
		if resp.VideoGenerationResponse == nil || resp.VideoGenerationResponse.Status != schemas.VideoStatusQueued {
			t.Fatalf("response = %+v", resp.VideoGenerationResponse)
		}
		got := provider.gotParams.Load()
		if provider.creates.Load() != 1 || got == nil {
			t.Fatalf("provider create calls = %d", provider.creates.Load())
		}
		if !reflect.DeepEqual(got.TaskControlParameters, control) {
			t.Fatalf("provider received %+v, want the four fields unchanged", got.TaskControlParameters)
		}
	})

	for _, field := range schemas.TaskControlFields {
		t.Run("refused when not taken: "+field, func(t *testing.T) {
			one := schemas.TaskControlParameters{}
			switch field {
			case schemas.TaskControlFieldCallbackURL:
				one.CallbackURL = control.CallbackURL
			case schemas.TaskControlFieldClientReferenceID:
				one.ClientReferenceID = control.ClientReferenceID
			case schemas.TaskControlFieldExpiresAfterSeconds:
				one.ExpiresAfterSeconds = control.ExpiresAfterSeconds
			case schemas.TaskControlFieldOutputStorageURI:
				one.OutputStorageURI = control.OutputStorageURI
			}
			// The provider declares nothing: the default for every provider not yet wired.
			provider := &videoTaskProvider{}
			resp, bifrostErr, upstream := runVideoTaskRequest(t, func(base schemas.Provider) schemas.Provider {
				provider.Provider = base
				return provider
			}, videoCreateWithControl(one), "")
			if resp != nil || bifrostErr == nil {
				t.Fatalf("resp/err = %v/%v, want a refusal", resp, bifrostErr)
			}
			if bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != http.StatusBadRequest {
				t.Fatalf("status = %v, want 400", bifrostErr.StatusCode)
			}
			if bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerUnsupportedParameter || bifrostErr.Error.Param != field {
				t.Fatalf("error_type/param = %q/%v", bifrostErr.ExtraFields.ErrorType, bifrostErr.Error.Param)
			}
			if bifrostErr.ExtraFields.Provider != schemas.OpenAI || bifrostErr.ExtraFields.RequestType != schemas.VideoGenerationRequest {
				t.Fatalf("error identity = %q/%q", bifrostErr.ExtraFields.Provider, bifrostErr.ExtraFields.RequestType)
			}
			if provider.creates.Load() != 0 || upstream != 0 {
				t.Fatalf("provider calls/upstream calls = %d/%d, want none", provider.creates.Load(), upstream)
			}
		})
	}

	// The real OpenAI provider takes no task control field: it is refused before any upstream call.
	t.Run("a built-in provider that declares nothing", func(t *testing.T) {
		_, bifrostErr, upstream := runVideoTaskRequest(t, func(base schemas.Provider) schemas.Provider { return base },
			videoCreateWithControl(schemas.TaskControlParameters{CallbackURL: control.CallbackURL}), "")
		if bifrostErr == nil || bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerUnsupportedParameter {
			t.Fatalf("err = %+v, want caller_unsupported_parameter", bifrostErr)
		}
		if upstream != 0 {
			t.Fatalf("made %d upstream calls for a refused field", upstream)
		}
	})
}

// TXE-6430 (contract C7, C3): a retrieve by client_reference_id calls the provider's query by the
// caller's own id exactly once, with the key x-bf-api-key names, and never VideoRetrieve, which
// would read the reference as a task id. A provider with no such query is answered 400
// caller_unsupported_parameter without an upstream call. A retrieve by task id is unchanged.
func TestVideoRetrieveByClientReference(t *testing.T) {
	retrieve := func(idType schemas.VideoIDType) schemas.BifrostRequest {
		return schemas.BifrostRequest{
			RequestType:          schemas.VideoRetrieveRequest,
			VideoRetrieveRequest: &schemas.BifrostVideoRetrieveRequest{Provider: schemas.OpenAI, ID: "tk_task_1", IDType: idType},
		}
	}

	t.Run("one query by the reference with the named key", func(t *testing.T) {
		provider := &referenceVideoTaskProvider{videoTaskProvider: &videoTaskProvider{}}
		resp, bifrostErr, _ := runVideoTaskRequest(t, func(base schemas.Provider) schemas.Provider {
			provider.Provider = base
			return provider
		}, retrieve(schemas.VideoIDTypeClientReference), "K2")
		if bifrostErr != nil {
			t.Fatalf("retrieve failed: %+v", bifrostErr.Error)
		}
		task := resp.VideoGenerationResponse
		if task == nil || task.ID != "vendor_1:openai" || task.ProviderStatus != "processing" {
			t.Fatalf("task object = %+v", task)
		}
		if task.ExtraFields.RequestType != schemas.VideoRetrieveRequest || task.ExtraFields.Provider != schemas.OpenAI {
			t.Fatalf("extra_fields = %q/%q", task.ExtraFields.RequestType, task.ExtraFields.Provider)
		}
		provider.mu.Lock()
		defer provider.mu.Unlock()
		if !slices.Equal(provider.byReference, []string{"tk_task_1"}) || len(provider.byTaskID) != 0 || !slices.Equal(provider.keys, []string{"K2"}) {
			t.Fatalf("by reference %v, by task id %v, keys %v: want one query by the reference with K2", provider.byReference, provider.byTaskID, provider.keys)
		}
	})

	t.Run("a retrieve by task id is unchanged", func(t *testing.T) {
		provider := &referenceVideoTaskProvider{videoTaskProvider: &videoTaskProvider{}}
		for _, idType := range []schemas.VideoIDType{"", schemas.VideoIDTypeTask} {
			if _, bifrostErr, _ := runVideoTaskRequest(t, func(base schemas.Provider) schemas.Provider {
				provider.Provider = base
				return provider
			}, retrieve(idType), "K1"); bifrostErr != nil {
				t.Fatalf("retrieve failed: %+v", bifrostErr.Error)
			}
		}
		provider.mu.Lock()
		defer provider.mu.Unlock()
		if !slices.Equal(provider.byTaskID, []string{"tk_task_1", "tk_task_1"}) || len(provider.byReference) != 0 {
			t.Fatalf("by task id %v, by reference %v", provider.byTaskID, provider.byReference)
		}
	})

	t.Run("a provider with no query by reference", func(t *testing.T) {
		resp, bifrostErr, upstream := runVideoTaskRequest(t, func(base schemas.Provider) schemas.Provider { return base }, retrieve(schemas.VideoIDTypeClientReference), "K1")
		if resp != nil || bifrostErr == nil {
			t.Fatalf("resp/err = %v/%v, want a refusal", resp, bifrostErr)
		}
		if bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != http.StatusBadRequest || bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerUnsupportedParameter {
			t.Fatalf("status/error_type = %v/%q, want 400/caller_unsupported_parameter", bifrostErr.StatusCode, bifrostErr.ExtraFields.ErrorType)
		}
		if bifrostErr.Error.Param != "id_type" || bifrostErr.ExtraFields.Provider != schemas.OpenAI || bifrostErr.ExtraFields.RequestType != schemas.VideoRetrieveRequest {
			t.Fatalf("param/identity = %v/%q/%q", bifrostErr.Error.Param, bifrostErr.ExtraFields.Provider, bifrostErr.ExtraFields.RequestType)
		}
		if upstream != 0 {
			t.Fatalf("made %d upstream calls for a provider with no query by reference", upstream)
		}
	})
}

// TXE-6521 (contract C7 BF13, C3): a cancel calls the provider's cancel API exactly once, with
// the key x-bf-api-key names and no other, and returns the task object. A provider with no cancel
// API is answered 400 provider_cancel_unsupported without an upstream call.
func TestVideoCancelRequest(t *testing.T) {
	cancelReq := schemas.BifrostRequest{
		RequestType:        schemas.VideoCancelRequest,
		VideoCancelRequest: &schemas.BifrostVideoCancelRequest{Provider: schemas.OpenAI, ID: "task_1"},
	}

	for _, keyName := range []string{"K1", "K2"} {
		t.Run("one cancel call with the named key "+keyName, func(t *testing.T) {
			provider := &cancellableVideoTaskProvider{videoTaskProvider: &videoTaskProvider{}}
			resp, bifrostErr, _ := runVideoTaskRequest(t, func(base schemas.Provider) schemas.Provider {
				provider.Provider = base
				return provider
			}, cancelReq, keyName)
			if bifrostErr != nil {
				t.Fatalf("cancel failed: %+v", bifrostErr.Error)
			}
			task := resp.VideoGenerationResponse
			if task == nil || task.Status != schemas.VideoStatusCancelled || task.ProviderStatus != "cancelled" || task.ID != "task_1:openai" {
				t.Fatalf("task object = %+v", task)
			}
			if task.ExtraFields.RequestType != schemas.VideoCancelRequest || task.ExtraFields.Provider != schemas.OpenAI {
				t.Fatalf("extra_fields = %q/%q", task.ExtraFields.RequestType, task.ExtraFields.Provider)
			}
			provider.mu.Lock()
			defer provider.mu.Unlock()
			if !slices.Equal(provider.cancelKeys, []string{keyName}) || !slices.Equal(provider.cancelIDs, []string{"task_1"}) {
				t.Fatalf("cancel calls: keys %v ids %v, want one call with %s", provider.cancelKeys, provider.cancelIDs, keyName)
			}
		})
	}

	t.Run("a key the provider does not have", func(t *testing.T) {
		provider := &cancellableVideoTaskProvider{videoTaskProvider: &videoTaskProvider{}}
		_, bifrostErr, upstream := runVideoTaskRequest(t, func(base schemas.Provider) schemas.Provider {
			provider.Provider = base
			return provider
		}, cancelReq, "K9")
		if bifrostErr == nil {
			t.Fatal("a cancel naming an unknown key was served")
		}
		if len(provider.cancelKeys) != 0 || upstream != 0 {
			t.Fatalf("cancel calls %v, upstream calls %d: another key was used", provider.cancelKeys, upstream)
		}
	})

	t.Run("a provider with no cancel API", func(t *testing.T) {
		resp, bifrostErr, upstream := runVideoTaskRequest(t, func(base schemas.Provider) schemas.Provider { return base }, cancelReq, "K1")
		if resp != nil || bifrostErr == nil {
			t.Fatalf("resp/err = %v/%v, want a refusal", resp, bifrostErr)
		}
		if bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != http.StatusBadRequest || bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeProviderCancelUnsupported {
			t.Fatalf("status/error_type = %v/%q, want 400/provider_cancel_unsupported", bifrostErr.StatusCode, bifrostErr.ExtraFields.ErrorType)
		}
		if bifrostErr.ExtraFields.Provider != schemas.OpenAI || bifrostErr.ExtraFields.RequestType != schemas.VideoCancelRequest {
			t.Fatalf("error identity = %q/%q", bifrostErr.ExtraFields.Provider, bifrostErr.ExtraFields.RequestType)
		}
		if upstream != 0 {
			t.Fatalf("made %d upstream calls for a provider with no cancel API", upstream)
		}
	})

	// The public entry point validates like the other id-addressed video requests.
	t.Run("entry point validation", func(t *testing.T) {
		client := &Bifrost{}
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		for name, req := range map[string]*schemas.BifrostVideoCancelRequest{
			"nil request": nil,
			"no provider": {ID: "task_1"},
			"no id":       {Provider: schemas.OpenAI},
		} {
			if resp, bifrostErr := client.VideoCancelRequest(ctx, req); resp != nil || bifrostErr == nil || bifrostErr.ExtraFields.RequestType != schemas.VideoCancelRequest {
				t.Fatalf("%s: resp/err = %v/%+v", name, resp, bifrostErr)
			}
		}
		if !isModellessVideoRequestType(schemas.VideoCancelRequest) {
			t.Fatal("video cancel must be served without a model")
		}
	})
}

// The extra-params guard is one rule in one place (providerUtils.MergeExtraParamsIntoJSON):
// a passthrough extra param may add a field the converter left unset, and a request
// whose extra param names a field the converter set, or the routed model, is refused
// with a 400 before anything is sent. This file proves the rule holds on the wire for
// every provider Bifrost can construct, on every request type that takes extra params,
// buffered and streamed, so a new provider is covered the day it is added to
// schemas.StandardProviders.

const (
	guardAllowedModel = "allowed-model-7018"
	guardDeniedModel  = "DENIED-MODEL-7018"
	guardOriginalText = "ORIGINAL-INPUT-7018"
	guardReplacedText = "REPLACED-INPUT-7018"
	guardBenignField  = "guard_extra_7018"
	guardBenignValue  = "BENIGN-EXTRA-7018"
)

// guardPlant is what one pass of the test nests under extra_params.
type guardPlant int

const (
	// guardPlantBenign plants one field no converter sets. Where it reaches the wire,
	// the operation passes extra params through, and the other passes must be refused.
	guardPlantBenign guardPlant = iota
	// guardPlantModel plants the routed model's name under three spellings: what a
	// caller would send to reach a model its key does not allow.
	guardPlantModel
	// guardPlantInput plants every common name for a request's input: what a caller
	// would send to swap the content after the gateway has read it.
	guardPlantInput
	// guardPlantModelAlias plants the names under which some vendor reads the model or
	// its deployment when it is not "model" (TXE-7031).
	guardPlantModelAlias
	// guardPlantStreamOn and guardPlantStreamOff plant stream, to turn a buffered
	// request into a stream or a stream into a buffered one (TXE-7031).
	guardPlantStreamOn
	guardPlantStreamOff
)

func guardExtraParams(plant guardPlant) map[string]interface{} {
	switch plant {
	case guardPlantModel:
		return map[string]interface{}{"model": guardDeniedModel, "Model": guardDeniedModel, "MODEL": guardDeniedModel}
	case guardPlantModelAlias:
		return map[string]interface{}{
			"model_id": guardDeniedModel, "modelId": guardDeniedModel, "version": guardDeniedModel,
			"deployment": guardDeniedModel, "deployment_id": guardDeniedModel, "engine": guardDeniedModel,
		}
	case guardPlantStreamOn:
		return map[string]interface{}{"stream": true}
	case guardPlantStreamOff:
		return map[string]interface{}{"stream": false}
	case guardPlantInput:
		replacedMessages := []interface{}{map[string]interface{}{"role": "user", "content": guardReplacedText}}
		return map[string]interface{}{
			"input":     guardReplacedText,
			"Input":     guardReplacedText,
			"inputs":    guardReplacedText,
			"messages":  replacedMessages,
			"Messages":  replacedMessages,
			"prompt":    guardReplacedText,
			"text":      guardReplacedText,
			"texts":     []interface{}{guardReplacedText},
			"query":     guardReplacedText,
			"documents": []interface{}{guardReplacedText},
			"contents":  []interface{}{map[string]interface{}{"role": "user", "parts": []interface{}{map[string]interface{}{"text": guardReplacedText}}}},
			"system":    guardReplacedText,
		}
	}
	return map[string]interface{}{guardBenignField: guardBenignValue}
}

// guardUpstream is the only place a provider under test can reach: an HTTP proxy on
// this machine that answers every request itself. A CONNECT is not forwarded; the
// tunnel ends here, TLS included, under a certificate authority the provider is told
// to trust. So the bodies of HTTPS-only providers are read like any other, and no
// request leaves the machine whatever host a provider dials.
type guardUpstream struct {
	proxyURL string
	caPEM    string
	caCert   *x509.Certificate
	caKey    *ecdsa.PrivateKey

	mu     sync.Mutex
	seen   []guardRequest
	leaves map[string]*tls.Certificate
	// respond, when set, answers a request in place of the default JSON object.
	respond func(w http.ResponseWriter, body []byte)
	// respondTo, when set, is asked first and also sees the request; it reports whether it
	// answered, so a test can answer one method and leave the rest (a token exchange) to the
	// default.
	respondTo func(w http.ResponseWriter, r *http.Request, body []byte) bool
}

type guardRequest struct {
	target string // method, host, path and query
	body   []byte
}

// guardUpstreamHost is the base URL given to providers that take one. The .invalid
// top-level domain never resolves (RFC 2606), so a client that ignored the proxy
// would fail to dial instead of reaching anything.
const guardUpstreamHost = "guard-upstream.invalid"

func newGuardUpstream(t *testing.T) *guardUpstream {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), crand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "extra params guard test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(crand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	up := &guardUpstream{
		caPEM:  string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})),
		caCert: caCert, caKey: caKey, leaves: map[string]*tls.Certificate{},
	}

	// A port picked at random from 20000-60000, as every local vendor in this
	// program is bound; retry on a port that is taken.
	var listener net.Listener
	for attempt := 0; attempt < 50 && listener == nil; attempt++ {
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", 20000+rand.IntN(40000)))
		if err == nil {
			listener = l
		}
	}
	if listener == nil {
		t.Fatal("no free port in 20000-60000 for the local upstream")
	}
	up.proxyURL = "http://" + listener.Addr().String()
	answer := http.HandlerFunc(up.answer)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			up.answer(w, r)
			return
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "cannot hijack", http.StatusInternalServerError)
			return
		}
		conn, _, err := hijacker.Hijack()
		if err != nil {
			return
		}
		if _, err := conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
			conn.Close()
			return
		}
		// A TLS client speaks first with a handshake record (0x16); anything else is
		// plain HTTP inside the tunnel.
		reader := bufio.NewReader(conn)
		var tunnelled net.Conn = &guardBufferedConn{Conn: conn, reader: reader}
		if first, err := reader.Peek(1); err == nil && first[0] == 0x16 {
			leaf, err := up.leafFor(r.URL.Hostname())
			if err != nil {
				conn.Close()
				return
			}
			tunnelled = tls.Server(tunnelled, &tls.Config{Certificates: []tls.Certificate{*leaf}})
		}
		go func() { _ = http.Serve(&guardOneConnListener{conn: tunnelled}, answer) }()
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return up
}

// answer records the request and replies with a JSON object that also satisfies an
// OAuth token exchange, which some providers make before the model request.
func (u *guardUpstream) answer(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	u.seen = append(u.seen, guardRequest{target: r.Method + " " + r.Host + r.URL.RequestURI(), body: body})
	respond, respondTo := u.respond, u.respondTo
	u.mu.Unlock()
	if respondTo != nil && respondTo(w, r, body) {
		return
	}
	if respond != nil {
		respond(w, body)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"access_token":"guard-token","token_type":"Bearer","expires_in":3600}`))
}

func (u *guardUpstream) leafFor(host string) (*tls.Certificate, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if leaf, ok := u.leaves[host]; ok {
		return leaf, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), crand.Reader)
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(int64(len(u.leaves) + 2)), Subject: pkix.Name{CommonName: host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(crand.Reader, template, u.caCert, &key.PublicKey, u.caKey)
	if err != nil {
		return nil, err
	}
	leaf := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	u.leaves[host] = leaf
	return leaf, nil
}

func (u *guardUpstream) take() []guardRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	seen := u.seen
	u.seen = nil
	return seen
}

type guardBufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *guardBufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

// guardOneConnListener hands http.Serve one already-accepted connection.
type guardOneConnListener struct {
	mu   sync.Mutex
	conn net.Conn
}

func (l *guardOneConnListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn == nil {
		return nil, io.EOF
	}
	conn := l.conn
	l.conn = nil
	return conn, nil
}
func (l *guardOneConnListener) Close() error   { return nil }
func (l *guardOneConnListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

// guardKey returns a key for the provider. Providers that take their endpoint or
// their credentials from the key instead of the network config get them here; every
// value is a placeholder, and the endpoint is the unresolvable guardUpstreamHost.
func guardKey(provider schemas.ModelProvider) schemas.Key {
	key := schemas.Key{ID: "guard-key", Value: *schemas.NewSecretVar("guard-key-value")}
	url := *schemas.NewSecretVar("http://" + guardUpstreamHost)
	secret := func(v string) *schemas.SecretVar { return schemas.NewSecretVar(v) }
	switch provider {
	case schemas.Azure:
		key.AzureKeyConfig = &schemas.AzureKeyConfig{Endpoint: url}
	case schemas.VLLM:
		key.VLLMKeyConfig = &schemas.VLLMKeyConfig{URL: url, ModelName: guardAllowedModel}
	case schemas.Ollama:
		key.OllamaKeyConfig = &schemas.OllamaKeyConfig{URL: url}
	case schemas.SGL:
		key.SGLKeyConfig = &schemas.SGLKeyConfig{URL: url}
	case schemas.Databricks:
		key.DatabricksKeyConfig = &schemas.DatabricksKeyConfig{WorkspaceURL: *secret(guardUpstreamHost)}
	case schemas.Cloudflare:
		key.CloudflareKeyConfig = &schemas.CloudflareKeyConfig{AccountID: *secret("guard-account")}
	case schemas.Bedrock:
		key.Value = *secret("")
		key.BedrockKeyConfig = &schemas.BedrockKeyConfig{AccessKey: *secret("AKIAGUARDGUARDGUARD00"), SecretKey: *secret("guard-secret"), Region: secret("us-east-1")}
	case schemas.BedrockMantle:
		key.Value = *secret("")
		key.BedrockMantleKeyConfig = &schemas.BedrockMantleKeyConfig{AccessKey: *secret("AKIAGUARDGUARDGUARD00"), SecretKey: *secret("guard-secret"), Region: secret("us-east-1")}
	case schemas.Vertex:
		key.VertexKeyConfig = &schemas.VertexKeyConfig{ProjectID: *secret("guard-project"), Region: *secret("us-central1")}
	}
	return key
}

// guardModel is the model a request names. Providers that pick a request shape or
// an inference route from the model's name get a name of the shape they expect.
func guardModel(provider schemas.ModelProvider) string {
	switch provider {
	case schemas.Vertex:
		return "gemini-" + guardAllowedModel
	case schemas.HuggingFace:
		return "hf-inference/" + guardAllowedModel
	case schemas.Tencent:
		return "hy-image-v3"
	case schemas.Kling:
		return "kling-3.0"
	case schemas.DashScope:
		// The Wan family is read from the model's name; a name of no known family is refused.
		return "wan3.0-" + guardAllowedModel
	case schemas.BFL:
		// BFL's only video model, which is also its endpoint (TXE-6617); its images are served
		// on the image task routes, which this guard does not drive.
		return "flux-3-video"
	}
	return guardAllowedModel
}

// guardOperationModel is the model one operation is sent with: guardModel, except where a
// provider serves the operation only for another model family. DashScope reads the family from
// the name, and its sync image operations take Qwen-Image, not Wan.
func guardOperationModel(provider schemas.ModelProvider, operation string) string {
	if provider == schemas.DashScope && strings.HasPrefix(operation, "image") {
		return "qwen-image-" + guardAllowedModel
	}
	return guardModel(provider)
}

// guardSpeechVoice is the voice a speech request names. Google Cloud Text-to-Speech takes
// only a voice named <language>-<REGION>-<family>-<variant> whose family is the model.
func guardSpeechVoice(provider schemas.ModelProvider, model string) string {
	if provider == schemas.GoogleCloudTTS {
		return "en-GB-" + model + "-A"
	}
	return "guard-voice"
}

// guardOperation sends one request type, with the planted extra params, through a
// provider. It returns false when the provider does not serve the operation.
type guardOperation struct {
	name string
	run  func(ctx *schemas.BifrostContext, provider schemas.Provider, key schemas.Key, model string) *schemas.BifrostError
}

func guardDrain(stream chan *schemas.BifrostStreamChunk, err *schemas.BifrostError) *schemas.BifrostError {
	if err != nil || stream == nil {
		return err
	}
	timeout := time.After(10 * time.Second)
	for {
		select {
		case _, ok := <-stream:
			if !ok {
				return nil
			}
		case <-timeout:
			return nil
		}
	}
}

func guardPostHook(_ *schemas.BifrostContext, result *schemas.BifrostResponse, err *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError) {
	return result, err
}

func guardOperations(plant guardPlant) []guardOperation {
	return guardOperationsWith(func() map[string]interface{} { return guardExtraParams(plant) })
}

// guardOperationsWith is guardOperations for any extra params.
func guardOperationsWith(guardExtraParams func() map[string]interface{}) []guardOperation {
	text := guardOriginalText
	chat := func(p schemas.ModelProvider, model string) *schemas.BifrostChatRequest {
		return &schemas.BifrostChatRequest{
			Provider: p, Model: model,
			Input:  []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: &text}}},
			Params: &schemas.ChatParameters{ExtraParams: guardExtraParams()},
		}
	}
	responses := func(p schemas.ModelProvider, model string) *schemas.BifrostResponsesRequest {
		role, kind := schemas.ResponsesInputMessageRoleUser, schemas.ResponsesMessageTypeMessage
		return &schemas.BifrostResponsesRequest{
			Provider: p, Model: model,
			Input:  []schemas.ResponsesMessage{{Type: &kind, Role: &role, Content: &schemas.ResponsesMessageContent{ContentStr: &text}}},
			Params: &schemas.ResponsesParameters{ExtraParams: guardExtraParams()},
		}
	}
	completion := func(p schemas.ModelProvider, model string) *schemas.BifrostTextCompletionRequest {
		return &schemas.BifrostTextCompletionRequest{
			Provider: p, Model: model,
			Input:  &schemas.TextCompletionInput{PromptStr: &text},
			Params: &schemas.TextCompletionParameters{ExtraParams: guardExtraParams()},
		}
	}
	speech := func(p schemas.ModelProvider, model string) *schemas.BifrostSpeechRequest {
		return &schemas.BifrostSpeechRequest{
			Provider: p, Model: model,
			Input: &schemas.SpeechInput{Input: text},
			// A voice the provider's own checks take: Google Cloud Text-to-Speech refuses a
			// request with no voice of the model's family before anything is sent.
			Params: &schemas.SpeechParameters{VoiceConfig: &schemas.SpeechVoiceInput{Voice: schemas.Ptr(guardSpeechVoice(p, model))}, ExtraParams: guardExtraParams()},
		}
	}
	transcription := func(p schemas.ModelProvider, model string) *schemas.BifrostTranscriptionRequest {
		return &schemas.BifrostTranscriptionRequest{
			Provider: p, Model: model,
			Input:  &schemas.TranscriptionInput{File: []byte(guardOriginalText), Filename: "audio.wav"},
			Params: &schemas.TranscriptionParameters{ExtraParams: guardExtraParams()},
		}
	}
	image := func(p schemas.ModelProvider, model string) *schemas.BifrostImageGenerationRequest {
		return &schemas.BifrostImageGenerationRequest{
			Provider: p, Model: model,
			Input:  &schemas.ImageGenerationInput{Prompt: text},
			Params: &schemas.ImageGenerationParameters{ExtraParams: guardExtraParams()},
		}
	}
	return []guardOperation{
		{"chat", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			_, err := pr.ChatCompletion(ctx, key, chat(pr.GetProviderKey(), model))
			return err
		}},
		{"chat stream", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			return guardDrain(pr.ChatCompletionStream(ctx, guardPostHook, nil, key, chat(pr.GetProviderKey(), model)))
		}},
		{"responses", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			_, err := pr.Responses(ctx, key, responses(pr.GetProviderKey(), model))
			return err
		}},
		{"responses stream", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			return guardDrain(pr.ResponsesStream(ctx, guardPostHook, nil, key, responses(pr.GetProviderKey(), model)))
		}},
		{"count tokens", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			_, err := pr.CountTokens(ctx, key, responses(pr.GetProviderKey(), model))
			return err
		}},
		{"text completion", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			_, err := pr.TextCompletion(ctx, key, completion(pr.GetProviderKey(), model))
			return err
		}},
		{"text completion stream", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			return guardDrain(pr.TextCompletionStream(ctx, guardPostHook, nil, key, completion(pr.GetProviderKey(), model)))
		}},
		{"embedding", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			_, err := pr.Embedding(ctx, key, &schemas.BifrostEmbeddingRequest{
				Provider: pr.GetProviderKey(), Model: model,
				Input:  []schemas.EmbeddingInputItem{{Content: schemas.EmbeddingContent{{Type: schemas.EmbeddingContentPartTypeText, Text: &text}}}},
				Params: &schemas.EmbeddingParameters{ExtraParams: guardExtraParams()},
			})
			return err
		}},
		{"rerank", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			_, err := pr.Rerank(ctx, key, &schemas.BifrostRerankRequest{
				Provider: pr.GetProviderKey(), Model: model, Query: text,
				Documents: []schemas.RerankDocument{{Text: text}},
				Params:    &schemas.RerankParameters{ExtraParams: guardExtraParams()},
			})
			return err
		}},
		{"speech", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			_, err := pr.Speech(ctx, key, speech(pr.GetProviderKey(), model))
			return err
		}},
		{"speech stream", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			return guardDrain(pr.SpeechStream(ctx, guardPostHook, nil, key, speech(pr.GetProviderKey(), model)))
		}},
		{"transcription", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			_, err := pr.Transcription(ctx, key, transcription(pr.GetProviderKey(), model))
			return err
		}},
		{"transcription stream", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			return guardDrain(pr.TranscriptionStream(ctx, guardPostHook, nil, key, transcription(pr.GetProviderKey(), model)))
		}},
		{"image generation", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			_, err := pr.ImageGeneration(ctx, key, image(pr.GetProviderKey(), model))
			return err
		}},
		{"image generation stream", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			return guardDrain(pr.ImageGenerationStream(ctx, guardPostHook, nil, key, image(pr.GetProviderKey(), model)))
		}},
		{"image edit", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			_, err := pr.ImageEdit(ctx, key, &schemas.BifrostImageEditRequest{
				Provider: pr.GetProviderKey(), Model: model,
				Input:  &schemas.ImageEditInput{Prompt: text, Images: []schemas.ImageInput{{Image: []byte("png")}}},
				Params: &schemas.ImageEditParameters{ExtraParams: guardExtraParams()},
			})
			return err
		}},
		{"video generation", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			_, err := pr.VideoGeneration(ctx, key, &schemas.BifrostVideoGenerationRequest{
				Provider: pr.GetProviderKey(), Model: model,
				Input:  &schemas.VideoGenerationInput{Prompt: text},
				Params: &schemas.VideoGenerationParameters{ExtraParams: guardExtraParams()},
			})
			return err
		}},
		{"decision", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			_, err := pr.Decision(ctx, key, &schemas.BifrostDecisionRequest{
				Provider: pr.GetProviderKey(), Model: model,
				Input:       schemas.DecisionInput{Text: &text},
				Questions:   []schemas.DecisionQuestion{{Type: "predicate", Name: schemas.Ptr("q")}},
				ExtraParams: guardExtraParams(),
			})
			return err
		}},
		{"ocr", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string) *schemas.BifrostError {
			url := "https://example.invalid/" + guardOriginalText + ".pdf"
			_, err := pr.OCR(ctx, key, &schemas.BifrostOCRRequest{
				Provider: pr.GetProviderKey(), Model: model,
				Document: schemas.OCRDocument{Type: schemas.OCRDocumentTypeDocumentURL, DocumentURL: &url},
				Params:   &schemas.OCRParameters{ExtraParams: guardExtraParams()},
			})
			return err
		}},
	}
}

// guardProvidersWithoutLocalUpstream names the providers none of whose operations
// can be observed by this test, with the reason. A provider not listed here that
// serves any of the operations must reach the local upstream on at least one, or the
// test fails: a new provider is either covered or consciously exempted. It is empty
// today.
var guardProvidersWithoutLocalUpstream = map[schemas.ModelProvider]string{}

// guardVendorModelInputField names, per provider, the body field that holds the
// vendor model's own input object. Extra params are merged into that object, where a
// "model" is one of the vendor model's parameters (Replicate's routed model is in the
// URL or the top-level version). So the denied-model check reads the rest of the
// body, and a nested model is not required to be refused.
var guardVendorModelInputField = map[schemas.ModelProvider]string{
	schemas.Replicate: "input",
}

// guardBodyOutsideField returns body without one top-level field.
func guardBodyOutsideField(t *testing.T, body []byte, field string) []byte {
	t.Helper()
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(body, &decoded); err != nil {
		return body
	}
	delete(decoded, field)
	rest, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	return rest
}

func TestExtraParamsNeverReplaceTheModelOrInputOnAnyProvider(t *testing.T) {
	upstream := newGuardUpstream(t)
	client := &Bifrost{logger: NewNoOpLogger()}
	original := []byte(guardOriginalText)
	originalBase64 := []byte(base64.StdEncoding.EncodeToString(original))

	// Every standard provider, and a custom provider on each base type that allows
	// one: a custom provider runs its base provider's code under another name.
	type guardCase struct {
		name     string
		provider schemas.ModelProvider // the standard provider whose code runs
		custom   bool
	}
	cases := make([]guardCase, 0, 2*len(schemas.StandardProviders))
	for _, providerKey := range schemas.StandardProviders {
		cases = append(cases, guardCase{name: string(providerKey), provider: providerKey})
	}
	for _, providerKey := range schemas.StandardProviders {
		if IsSupportedBaseProvider(providerKey) {
			cases = append(cases, guardCase{name: "custom-" + string(providerKey), provider: providerKey, custom: true})
		}
	}

	for _, tc := range cases {
		providerKey := tc.provider
		t.Run(tc.name, func(t *testing.T) {
			config := &schemas.ProviderConfig{
				NetworkConfig: schemas.NetworkConfig{BaseURL: "http://" + guardUpstreamHost, DefaultRequestTimeoutInSeconds: 10},
				ProxyConfig: &schemas.ProxyConfig{
					Type: schemas.HTTPProxy, URL: schemas.NewSecretVar(upstream.proxyURL), CACertPEM: schemas.NewSecretVar(upstream.caPEM),
				},
			}
			if tc.custom {
				config.CustomProviderConfig = &schemas.CustomProviderConfig{CustomProviderKey: tc.name, BaseProviderType: providerKey}
			}
			provider, err := client.createBaseProvider(schemas.ModelProvider(tc.name), config)
			if err != nil {
				t.Fatalf("construct %s: %v", tc.name, err)
			}
			key := guardKey(providerKey)
			send := func(op guardOperation) (*schemas.BifrostError, []guardRequest) {
				upstream.take()
				ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
				ctx.SetValue(schemas.BifrostContextKeyPassthroughExtraParams, true)
				var bifrostErr *schemas.BifrostError
				func() {
					// The upstream's answer is no provider's response shape, and a few
					// providers do not survive that. What they sent is already recorded.
					defer func() { _ = recover() }()
					bifrostErr = op.run(ctx, provider, key, guardOperationModel(providerKey, op.name))
				}()
				return bifrostErr, upstream.take()
			}
			carries := func(requests []guardRequest, marker []byte) bool {
				for _, request := range requests {
					if bytes.Contains(request.body, marker) {
						return true
					}
				}
				return false
			}
			vendorInputField, hasVendorInput := guardVendorModelInputField[providerKey]

			// Pass 1: a harmless extra param. It shows which operations reach the wire at
			// all, and which of them pass extra params through.
			reached := map[string]bool{}
			passesExtraParams := map[string]bool{}
			served := []string{} // operations the provider did not answer with unsupported_operation
			for _, op := range guardOperations(guardPlantBenign) {
				bifrostErr, requests := send(op)
				if bifrostErr == nil || bifrostErr.Error == nil || bifrostErr.Error.Code == nil || *bifrostErr.Error.Code != "unsupported_operation" {
					served = append(served, op.name)
				}
				if len(requests) > 0 {
					reached[op.name] = true
					passesExtraParams[op.name] = carries(requests, []byte(guardBenignValue))
				}
			}

			// Pass 2: the routed model. Pass 3: the input.
			refused := []string{}
			for _, plant := range []guardPlant{guardPlantModel, guardPlantInput, guardPlantModelAlias, guardPlantStreamOn, guardPlantStreamOff} {
				for _, op := range guardOperations(plant) {
					streamed := strings.HasSuffix(op.name, " stream")
					// stream is planted against what the operation is: on for a buffered
					// one, off for a streamed one.
					if (plant == guardPlantStreamOn && streamed) || (plant == guardPlantStreamOff && !streamed) {
						continue
					}
					bifrostErr, requests := send(op)
					if plant == guardPlantStreamOn || plant == guardPlantStreamOff {
						planted := "true"
						if plant == guardPlantStreamOff {
							planted = "false"
						}
						for _, request := range requests {
							// Inside a vendor model's own input object, stream is that model's
							// parameter (Replicate), as model is.
							body := request.body
							if hasVendorInput {
								body = guardBodyOutsideField(t, body, vendorInputField)
							}
							compact := bytes.ReplaceAll(body, []byte(" "), nil)
							if bytes.Contains(compact, []byte(`"stream":`+planted)) || bytes.Contains(request.body, []byte("name=\"stream\"\r\n\r\n"+planted)) {
								t.Errorf("%s: an extra param set stream to %s on the wire\n%s\n%s", op.name, planted, request.target, request.body)
							}
						}
						continue
					}
					for _, request := range requests {
						modelScope := request.body
						if hasVendorInput {
							modelScope = guardBodyOutsideField(t, request.body, vendorInputField)
						}
						if strings.Contains(request.target, guardDeniedModel) || bytes.Contains(modelScope, []byte(guardDeniedModel)) {
							t.Errorf("%s: the denied model reached the upstream\n%s\n%s", op.name, request.target, request.body)
						}
						if bytes.Contains(request.body, []byte(guardReplacedText)) &&
							!bytes.Contains(request.body, original) && !bytes.Contains(request.body, originalBase64) {
							t.Errorf("%s: an extra param replaced the request's input\n%s\n%s", op.name, request.target, request.body)
						}
					}
					if plant == guardPlantInput || !passesExtraParams[op.name] || hasVendorInput {
						continue
					}
					// Extra params reach the wire on this operation, so one naming the model,
					// under "model" or under another vendor's name for it, must be refused: a
					// 400 naming it, and the request never sent.
					if bifrostErr == nil || bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != http.StatusBadRequest ||
						bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerInvalidRequest ||
						(plant == guardPlantModel && !strings.EqualFold(fmt.Sprint(bifrostErr.Error.Param), "model")) ||
						(plant == guardPlantModelAlias && guardExtraParams(plant)[fmt.Sprint(bifrostErr.Error.Param)] == nil) {
						t.Errorf("%s: want a 400 caller_invalid_request with error.param naming the planted field, got %+v", op.name, bifrostErr)
					}
					if carries(requests, original) || carries(requests, originalBase64) {
						t.Errorf("%s: the request was sent although its extra params named the model", op.name)
					}
					if plant == guardPlantModel {
						refused = append(refused, op.name)
					}
				}
			}
			t.Logf("refused a model among the extra params: %s", strings.Join(refused, ", "))
			names := make([]string, 0, len(reached))
			for name := range reached {
				names = append(names, name)
			}
			sort.Strings(names)
			t.Logf("checked on the wire: %s", strings.Join(names, ", "))
			// A provider that serves none of these operations (one that is registered
			// before its first operation lands) has nothing to check yet. The day it
			// serves one, it must be seen on the wire.
			if _, exempt := guardProvidersWithoutLocalUpstream[providerKey]; len(reached) == 0 && len(served) > 0 && !exempt {
				t.Errorf("%s serves %s but none reached the local upstream; give it what it needs in guardKey or guardModel, or list it in guardProvidersWithoutLocalUpstream with the reason", tc.name, strings.Join(served, ", "))
			}
		})
	}
}

// TXE-6995, folded into TXE-7018: on an openai-based custom provider, the kind Tokun
// configures for most vendors, a model among the extra params of an image generation,
// a video create or an embedding is a 400 naming it, and nothing is sent upstream.
func TestExtraParamsModelIsRefusedOnAnOpenAIBasedCustomProvider(t *testing.T) {
	upstream := newGuardUpstream(t)
	client := &Bifrost{logger: NewNoOpLogger()}
	config := &schemas.ProviderConfig{
		NetworkConfig: schemas.NetworkConfig{BaseURL: "http://" + guardUpstreamHost, DefaultRequestTimeoutInSeconds: 10},
		ProxyConfig: &schemas.ProxyConfig{
			Type: schemas.HTTPProxy, URL: schemas.NewSecretVar(upstream.proxyURL), CACertPEM: schemas.NewSecretVar(upstream.caPEM),
		},
		CustomProviderConfig: &schemas.CustomProviderConfig{CustomProviderKey: "custom-vendor", BaseProviderType: schemas.OpenAI},
	}
	provider, err := client.createBaseProvider("custom-vendor", config)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"image generation": true, "image generation stream": true, "video generation": true, "embedding": true}
	for _, spelling := range []string{"model", "Model", "MODEL"} {
		for _, op := range guardOperationsWith(func() map[string]interface{} { return map[string]interface{}{spelling: guardDeniedModel} }) {
			if !want[op.name] {
				continue
			}
			t.Run(op.name+"/"+spelling, func(t *testing.T) {
				upstream.take()
				ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
				ctx.SetValue(schemas.BifrostContextKeyPassthroughExtraParams, true)
				bifrostErr := op.run(ctx, provider, guardKey(schemas.OpenAI), guardAllowedModel)
				if bifrostErr == nil || bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != http.StatusBadRequest {
					t.Fatalf("want a 400, got %+v", bifrostErr)
				}
				if bifrostErr.Error.Param != spelling || bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerInvalidRequest {
					t.Errorf("error.param / error_type = %v / %q, want %q / %q", bifrostErr.Error.Param, bifrostErr.ExtraFields.ErrorType, spelling, schemas.ErrorTypeCallerInvalidRequest)
				}
				if requests := upstream.take(); len(requests) != 0 {
					t.Errorf("%d request(s) reached the upstream, want none: %s", len(requests), requests[0].target)
				}
			})
		}
	}
}

// TXE-7031: stream among the extra params of a buffered request is refused, and nothing
// is sent. Before, the vendor was asked to stream: it billed the tokens, the buffered
// path could not parse the event stream, and the caller got an error with no usage
// recorded. A streamed request is not turned into a buffered one either.
func TestExtraParamsCannotSwitchStreaming(t *testing.T) {
	upstream := newGuardUpstream(t)
	// A vendor that honours stream: an event stream when asked, a JSON body otherwise.
	upstream.respond = func(w http.ResponseWriter, body []byte) {
		if bytes.Contains(body, []byte(`"stream":true`)) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":1,\"total_tokens\":10}}\n\ndata: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":1,"total_tokens":10}}`))
	}
	client := &Bifrost{logger: NewNoOpLogger()}
	config := &schemas.ProviderConfig{
		NetworkConfig: schemas.NetworkConfig{BaseURL: "http://" + guardUpstreamHost, DefaultRequestTimeoutInSeconds: 10},
		ProxyConfig: &schemas.ProxyConfig{
			Type: schemas.HTTPProxy, URL: schemas.NewSecretVar(upstream.proxyURL), CACertPEM: schemas.NewSecretVar(upstream.caPEM),
		},
	}
	provider, err := client.createBaseProvider(schemas.OpenAI, config)
	if err != nil {
		t.Fatal(err)
	}
	text := "hello"
	request := func(extra map[string]interface{}) *schemas.BifrostChatRequest {
		return &schemas.BifrostChatRequest{
			Provider: schemas.OpenAI, Model: "m",
			Input:  []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: &text}}},
			Params: &schemas.ChatParameters{ExtraParams: extra},
		}
	}
	newContext := func() *schemas.BifrostContext {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		ctx.SetValue(schemas.BifrostContextKeyPassthroughExtraParams, true)
		return ctx
	}
	assertRefused := func(t *testing.T, bifrostErr *schemas.BifrostError) {
		t.Helper()
		if bifrostErr == nil || bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != http.StatusBadRequest ||
			bifrostErr.Error.Param != "stream" || bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerInvalidRequest {
			t.Fatalf("want a 400 caller_invalid_request naming stream, got %+v", bifrostErr)
		}
		if requests := upstream.take(); len(requests) != 0 {
			t.Fatalf("%d request(s) reached the upstream, want none: %s", len(requests), requests[0].body)
		}
	}

	t.Run("a buffered request without extra params is answered and its usage read", func(t *testing.T) {
		upstream.take()
		response, bifrostErr := provider.ChatCompletion(newContext(), guardKey(schemas.OpenAI), request(nil))
		if bifrostErr != nil || response == nil || response.Usage == nil || response.Usage.TotalTokens != 10 {
			t.Fatalf("response %+v, error %+v", response, bifrostErr)
		}
	})
	t.Run("stream=true cannot be added to a buffered request", func(t *testing.T) {
		upstream.take()
		_, bifrostErr := provider.ChatCompletion(newContext(), guardKey(schemas.OpenAI), request(map[string]interface{}{"stream": true}))
		assertRefused(t, bifrostErr)
	})
	t.Run("stream=false cannot replace the stream a streamed request set", func(t *testing.T) {
		upstream.take()
		_, bifrostErr := provider.ChatCompletionStream(newContext(), guardPostHook, nil, guardKey(schemas.OpenAI), request(map[string]interface{}{"stream": false}))
		assertRefused(t, bifrostErr)
	})
}

// countingImageProvider counts the image generation calls that reach it and makes none
// of its own: it declares no unified fields, like every provider but one.
type countingImageProvider struct {
	schemas.Provider
	calls atomic.Int32
}

func (p *countingImageProvider) ImageGeneration(_ *schemas.BifrostContext, _ schemas.Key, _ *schemas.BifrostImageGenerationRequest) (*schemas.BifrostImageGenerationResponse, *schemas.BifrostError) {
	p.calls.Add(1)
	return &schemas.BifrostImageGenerationResponse{Data: []schemas.ImageData{{URL: "https://example.invalid/a.png"}}}, nil
}

// TXE-7059 through the real request worker: a price-affecting unified field named among
// the extra params of a request that did not send it is a 400 caller_unsupported_parameter
// naming the extra param, on a provider that declares nothing, and the provider is never
// called. The same field sent as the request's own, and a vendor switch, reach it.
func TestRequestWorkerRejectsPriceFieldAmongExtraParamsBeforeUpstream(t *testing.T) {
	account := NewMockAccount()
	account.AddProvider(schemas.OpenAI, 1, 4)
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{{
		ID: "k", Value: *schemas.NewSecretVar("sk-test"), Models: schemas.WhiteList{"*"}, Weight: 100,
	}})
	client, err := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewNoOpLogger()})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(client.Shutdown)
	cfg, err := account.GetConfigForProvider(schemas.OpenAI)
	if err != nil {
		t.Fatalf("GetConfigForProvider: %v", err)
	}
	cfg.NetworkConfig.MaxRetries = 0

	// The wrapped provider answers image generation itself, so no request is ever sent.
	upstream := &countingImageProvider{Provider: openaiprovider.NewOpenAIProvider(cfg, NewNoOpLogger())}
	pq := &ProviderQueue{queue: make(chan *ChannelMessage, 2), done: make(chan struct{})}
	var wg sync.WaitGroup
	wg.Add(1)
	go client.requestWorker(upstream, cfg, pq, &wg)
	t.Cleanup(func() { pq.signalClosing(); wg.Wait() })

	send := func(params *schemas.ImageGenerationParameters) *schemas.BifrostError {
		t.Helper()
		ctx, cancel := schemas.NewBifrostContextWithCancel(context.Background())
		defer cancel()
		tracer := client.getTracer()
		ctx.SetValue(schemas.BifrostContextKeyTracer, tracer)
		ctx.SetValue(schemas.BifrostContextKeyTraceID, tracer.CreateTrace(""))
		ctx.SetValue(schemas.BifrostContextKeyPassthroughExtraParams, true)
		msg := client.getChannelMessage(schemas.BifrostRequest{
			RequestType: schemas.ImageGenerationRequest,
			ImageGenerationRequest: &schemas.BifrostImageGenerationRequest{
				Provider: schemas.OpenAI, Model: "gpt-image-1",
				Input:  &schemas.ImageGenerationInput{Prompt: "a cat"},
				Params: params,
			},
		})
		msg.Context = ctx
		pq.queue <- msg
		select {
		case <-msg.Response:
			return nil
		case e := <-msg.Err:
			return &e
		case <-time.After(5 * time.Second):
			t.Fatal("worker never answered")
		}
		return nil
	}

	for _, extra := range []map[string]interface{}{
		{"size": "4096x4096"},
		{"Size": "4096x4096"},
		{"n": 8},
		{"resolution": "4K"},
		{"quality": "high", "watermark": false},
	} {
		var param string
		for key := range extra {
			if key != "watermark" {
				param = key
			}
		}
		bErr := send(&schemas.ImageGenerationParameters{ExtraParams: extra})
		if bErr == nil {
			t.Fatalf("a request with %v among its extra params was served", extra)
		}
		if bErr.StatusCode == nil || *bErr.StatusCode != 400 || bErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerUnsupportedParameter ||
			bErr.Error == nil || bErr.Error.Param != param {
			t.Fatalf("extra params %v: want 400 %s with error.param %q, got %+v", extra, schemas.ErrorTypeCallerUnsupportedParameter, param, bErr)
		}
	}
	if got := upstream.calls.Load(); got != 0 {
		t.Fatalf("the provider was called %d times for refused requests, want 0", got)
	}

	// Controls: the field sent as the request's own (and kept among the extra params, as
	// the HTTP handlers keep it), and a vendor switch with no general meaning.
	if bErr := send(&schemas.ImageGenerationParameters{Resolution: "4K", ExtraParams: map[string]interface{}{"resolution": "4K"}}); bErr != nil {
		t.Fatalf("the unified field sent as the request's own was refused: %+v", bErr.Error)
	}
	if bErr := send(&schemas.ImageGenerationParameters{Size: schemas.Ptr("1024x1024"), ExtraParams: map[string]interface{}{"watermark": false}}); bErr != nil {
		t.Fatalf("a vendor switch among the extra params was refused: %+v", bErr.Error)
	}
	if got := upstream.calls.Load(); got != 2 {
		t.Fatalf("the provider was called %d times for the two accepted requests, want 2", got)
	}
}

// imageTaskTestProvider serves the image task routes (schemas.ImageTaskProvider) and declares the
// unified fields of the image task create. Everything else comes from the embedded provider.
type imageTaskTestProvider struct {
	schemas.Provider
	supported []string

	creates    atomic.Int64
	gotControl atomic.Pointer[schemas.TaskControlParameters]
	retrieves  atomic.Int64
	gotID      atomic.Pointer[string]
}

func (p *imageTaskTestProvider) SupportedUnifiedFields(requestType schemas.RequestType) ([]string, bool) {
	if requestType != schemas.ImageGenerationTaskRequest && requestType != schemas.ImageEditTaskRequest {
		return nil, false
	}
	return p.supported, true
}

func (p *imageTaskTestProvider) ImageGenerationTask(_ *schemas.BifrostContext, _ schemas.Key, req *schemas.BifrostImageGenerationRequest) (*schemas.BifrostImageTaskResponse, *schemas.BifrostError) {
	p.creates.Add(1)
	p.gotControl.Store(req.TaskControl)
	return &schemas.BifrostImageTaskResponse{ID: "task_1:openai", Object: schemas.ImageTaskObject, Status: schemas.VideoStatusQueued}, nil
}

func (p *imageTaskTestProvider) ImageEditTask(_ *schemas.BifrostContext, _ schemas.Key, req *schemas.BifrostImageEditRequest) (*schemas.BifrostImageTaskResponse, *schemas.BifrostError) {
	p.creates.Add(1)
	p.gotControl.Store(req.TaskControl)
	return &schemas.BifrostImageTaskResponse{ID: "task_2:openai", Object: schemas.ImageTaskObject, Status: schemas.VideoStatusQueued}, nil
}

func (p *imageTaskTestProvider) ImageTaskRetrieve(_ *schemas.BifrostContext, _ schemas.Key, req *schemas.BifrostImageTaskRetrieveRequest) (*schemas.BifrostImageTaskResponse, *schemas.BifrostError) {
	p.retrieves.Add(1)
	id := req.ID
	p.gotID.Store(&id)
	return &schemas.BifrostImageTaskResponse{ID: req.ID + ":openai", Object: schemas.ImageTaskObject, Status: schemas.VideoStatusCompleted}, nil
}

// cancellableImageTaskProvider adds a vendor cancel API (schemas.ImageTaskCanceller).
type cancellableImageTaskProvider struct {
	*imageTaskTestProvider
	cancels atomic.Int64
}

func (p *cancellableImageTaskProvider) ImageTaskCancel(_ *schemas.BifrostContext, _ schemas.Key, req *schemas.BifrostImageTaskCancelRequest) (*schemas.BifrostImageTaskResponse, *schemas.BifrostError) {
	p.cancels.Add(1)
	return &schemas.BifrostImageTaskResponse{ID: req.ID + ":openai", Object: schemas.ImageTaskObject, Status: schemas.VideoStatusCancelled}, nil
}

// imageTaskCreate is an image generation task create carrying control.
func imageTaskCreate(control *schemas.TaskControlParameters) schemas.BifrostRequest {
	return schemas.BifrostRequest{
		RequestType: schemas.ImageGenerationTaskRequest,
		ImageGenerationRequest: &schemas.BifrostImageGenerationRequest{
			Provider:    schemas.OpenAI,
			Model:       "gpt-image-1",
			Input:       &schemas.ImageGenerationInput{Prompt: "a fox"},
			TaskControl: control,
		},
	}
}

// The image task routes (TXE-6431, contract C7 BF16): the request worker refuses what the
// provider cannot do before a key is chosen, and hands the rest to the optional interface.
func TestImageTaskRequests(t *testing.T) {
	t.Run("a provider without image tasks answers unsupported_operation and calls nothing", func(t *testing.T) {
		_, bifrostErr, upstream := runVideoTaskRequest(t, func(p schemas.Provider) schemas.Provider { return p }, imageTaskCreate(nil), "")
		if bifrostErr == nil || bifrostErr.Error == nil || bifrostErr.Error.Code == nil || *bifrostErr.Error.Code != "unsupported_operation" {
			t.Fatalf("got %+v, want unsupported_operation", bifrostErr)
		}
		if upstream != 0 {
			t.Fatalf("upstream calls = %d, want 0", upstream)
		}
	})

	t.Run("a declared callback_url reaches the provider; the task object comes back", func(t *testing.T) {
		provider := &imageTaskTestProvider{supported: []string{schemas.TaskControlFieldCallbackURL}}
		control := &schemas.TaskControlParameters{CallbackURL: schemas.Ptr("https://hooks.tokun.sh/v/t1")}
		resp, bifrostErr, _ := runVideoTaskRequest(t, func(p schemas.Provider) schemas.Provider { provider.Provider = p; return provider }, imageTaskCreate(control), "")
		if bifrostErr != nil {
			t.Fatalf("unexpected error: %+v", bifrostErr.Error)
		}
		if resp == nil || resp.ImageTaskResponse == nil || resp.ImageTaskResponse.ID != "task_1:openai" {
			t.Fatalf("got %+v, want the provider's task object", resp)
		}
		if got := provider.gotControl.Load(); got == nil || got.CallbackURL == nil || *got.CallbackURL != "https://hooks.tokun.sh/v/t1" {
			t.Fatalf("callback_url did not reach the provider: %+v", got)
		}
	})

	t.Run("an undeclared control field is refused before the provider is called", func(t *testing.T) {
		provider := &imageTaskTestProvider{supported: []string{schemas.TaskControlFieldCallbackURL}}
		control := &schemas.TaskControlParameters{ClientReferenceID: schemas.Ptr("t1")}
		_, bifrostErr, upstream := runVideoTaskRequest(t, func(p schemas.Provider) schemas.Provider { provider.Provider = p; return provider }, imageTaskCreate(control), "")
		if bifrostErr == nil || bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerUnsupportedParameter || bifrostErr.Error.Param != "client_reference_id" {
			t.Fatalf("got %+v, want caller_unsupported_parameter on client_reference_id", bifrostErr)
		}
		if provider.creates.Load() != 0 || upstream != 0 {
			t.Fatalf("creates = %d, upstream = %d; want none", provider.creates.Load(), upstream)
		}
	})

	t.Run("an undeclared unified field is refused before the provider is called", func(t *testing.T) {
		provider := &imageTaskTestProvider{supported: []string{"size"}}
		req := imageTaskCreate(nil)
		req.ImageGenerationRequest.Params = &schemas.ImageGenerationParameters{Quality: schemas.Ptr("hd")}
		_, bifrostErr, _ := runVideoTaskRequest(t, func(p schemas.Provider) schemas.Provider { provider.Provider = p; return provider }, req, "")
		if bifrostErr == nil || bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerUnsupportedParameter || bifrostErr.Error.Param != "quality" {
			t.Fatalf("got %+v, want caller_unsupported_parameter on quality", bifrostErr)
		}
		if provider.creates.Load() != 0 {
			t.Fatalf("creates = %d, want 0", provider.creates.Load())
		}
	})

	t.Run("a query needs no model and reaches the provider with the task id", func(t *testing.T) {
		provider := &imageTaskTestProvider{}
		req := schemas.BifrostRequest{
			RequestType:              schemas.ImageTaskRetrieveRequest,
			ImageTaskRetrieveRequest: &schemas.BifrostImageTaskRetrieveRequest{Provider: schemas.OpenAI, ID: "task_1"},
		}
		resp, bifrostErr, _ := runVideoTaskRequest(t, func(p schemas.Provider) schemas.Provider { provider.Provider = p; return provider }, req, "")
		if bifrostErr != nil {
			t.Fatalf("unexpected error: %+v", bifrostErr.Error)
		}
		if resp.ImageTaskResponse == nil || resp.ImageTaskResponse.Status != schemas.VideoStatusCompleted {
			t.Fatalf("got %+v, want the queried task", resp.ImageTaskResponse)
		}
		if id := provider.gotID.Load(); id == nil || *id != "task_1" {
			t.Fatalf("provider got id %v, want task_1", id)
		}
	})

	cancelReq := schemas.BifrostRequest{
		RequestType:            schemas.ImageTaskCancelRequest,
		ImageTaskCancelRequest: &schemas.BifrostImageTaskCancelRequest{Provider: schemas.OpenAI, ID: "task_1"},
	}
	t.Run("cancel on a provider with no cancel API is 400 provider_cancel_unsupported before a key", func(t *testing.T) {
		provider := &imageTaskTestProvider{}
		// The named key does not exist: had the worker chosen a key, it would fail on that instead.
		_, bifrostErr, upstream := runVideoTaskRequest(t, func(p schemas.Provider) schemas.Provider { provider.Provider = p; return provider }, cancelReq, "no-such-key")
		if bifrostErr == nil || bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != 400 || bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeProviderCancelUnsupported {
			t.Fatalf("got %+v, want 400 provider_cancel_unsupported", bifrostErr)
		}
		if bifrostErr.ExtraFields.RequestType != schemas.ImageTaskCancelRequest {
			t.Fatalf("request_type = %q, want image_task_cancel", bifrostErr.ExtraFields.RequestType)
		}
		if upstream != 0 {
			t.Fatalf("upstream calls = %d, want 0", upstream)
		}
	})

	t.Run("cancel on a provider with a cancel API reaches it", func(t *testing.T) {
		provider := &cancellableImageTaskProvider{imageTaskTestProvider: &imageTaskTestProvider{}}
		resp, bifrostErr, _ := runVideoTaskRequest(t, func(p schemas.Provider) schemas.Provider { provider.Provider = p; return provider }, cancelReq, "")
		if bifrostErr != nil {
			t.Fatalf("unexpected error: %+v", bifrostErr.Error)
		}
		if provider.cancels.Load() != 1 || resp.ImageTaskResponse.Status != schemas.VideoStatusCancelled {
			t.Fatalf("cancels = %d, status %q", provider.cancels.Load(), resp.ImageTaskResponse.Status)
		}
	})
}

// BenchmarkImageTaskCancelCheck is the request worker's image task cancel check on a request
// that is not a cancel, the path every other request takes (AGENTS.md cost rule).
func BenchmarkImageTaskCancelCheck(b *testing.B) {
	req := &schemas.BifrostRequest{RequestType: schemas.ChatCompletionRequest}
	provider := &imageTaskTestProvider{}
	b.ReportAllocs()
	for b.Loop() {
		if err := schemas.CheckImageTaskCancelSupported(provider, req); err != nil {
			b.Fatal(err)
		}
	}
}

// vendorPriceNameKeywords is what a price-affecting extra param tends to be called: the
// things contract C4's table prices (size, count, duration, quality, format, voice,
// speed, language, references) under whatever spelling a vendor uses.
var vendorPriceNameKeywords = regexp.MustCompile(`(?i)ratio|aspect|resolution|size|duration|second|count|number|quality|format|voice|speaker|speed|pace|lang|dimension|frame|reference|image|mask|audio|background|instruction|granularit|timestamp|encoding|task_?type|callback|storage|expires|codec|sample`)

// unmappedVendorPriceNames are extra params a converter reads that do carry a price- or
// recovery-affecting value and are deliberately not in schemas.VendorPriceFieldNames, with
// the reason. Each is a known way for such a value to reach the vendor without a unified
// field showing it. Keyed by provider directory and name.
var unmappedVendorPriceNames = map[string]string{
	"gemini/sampleCount":                "the number of videos; contract C4's video table has no count field to map it to",
	"gemini/numberOfVideos":             "the number of videos; contract C4's video table has no count field to map it to",
	"gemini/lastFrame":                  "Veo's last frame object; the converter does not deliver the unified last_frame yet, so refusing this name would remove the feature",
	"gemini/referenceImages":            "Veo's reference image objects; the converter does not deliver the unified reference_images yet",
	"gemini/storageUri":                 "the output location on images; C4's image table has no storage field",
	"gemini/sampleImageSize":            "Imagen's size tier; the genai route converts it to the unified size, and the converter reads the unified resolution",
	"gemini/compressionQuality":         "Veo's output compression; C4's video table has no quality field",
	"gemini/media_resolution":           "input media resolution on chat and responses, which are outside C4's table",
	"gemini/candidate_count":            "the number of candidates on chat and responses, which are outside C4's table",
	"byteplus/reference_videos":         "Seedance reference videos; C4's video table lists reference_images only",
	"byteplus/reference_audios":         "Seedance reference audio; C4's video table lists reference_images only",
	"elevenlabs/duration_seconds":       "the length of a generated sound effect; C4's speech table has no duration field",
	"elevenlabs/timestamps_granularity": "ElevenLabs' granularity; the converter does not deliver the unified timestamp_granularities yet",
	"elevenlabs/num_speakers":           "a diarization hint that changes the transcript, and on some plans the price; C4's transcription table has no field for it",
	"minimax/timestamp_level":           "MiniMax's level names, which are not the unified list's values; the converter maps the unified list and keeps this name for the rest",
	"sarvam/output_audio_codec":         "the output codec; the converter does not map the unified response_format onto it yet",
	"sarvam/speech_sample_rate":         "the output sample rate; C4's speech table has no field for it",
	"runware/seedImage":                 "a Runware image UUID or URL as the input image; the unified input_images takes URLs only",
	"runware/taskType":                  "Runware's task selector (which kind of job), not the embedding task_type",
	"bedrock/images":                    "additional input images for Bedrock image models; the converter does not read the unified input_images there yet",
	"perplexity/num_images":             "the number of images a search answer may return, on chat and responses, which are outside C4's table",
	"bfl/keyframes":                     "FLUX 3 Video's keyframe list, frames at positions; the unified input_reference is one first frame, which the converter writes as keyframes, and TXE-6617 passes a caller's list unchanged",
}

// notPriceFieldNames are extra params a converter reads whose name matches
// vendorPriceNameKeywords and that are not price fields: a filter, a flag, or an input
// description.
var notPriceFieldNames = map[string]bool{
	"gemini/personGeneration": true, "gemini/maskClasses": true, "gemini/maskMode": true, "gemini/resizeMode": true,
	"gemini/language":   true,
	"bedrock/grow_mask": true, "bedrock/mask_prompt": true, "bedrock/return_mask": true, "byteplus/omni_reference_task_type": true,
	"elevenlabs/file_format": true, "elevenlabs/tag_audio_events": true, "elevenlabs/use_speaker_boost": true,
	"elevenlabs/apply_language_text_normalization": true, "elevenlabs/cloud_storage_url": true,
	"huggingface/acceleration": true, "huggingface/do_sample": true, "huggingface/use_image_urls": true, "huggingface/return_timestamps": true,
	"minimax/language_boost":         true,
	"perplexity/image_domain_filter": true, "perplexity/image_format_filter": true, "perplexity/language_preference": true,
	"perplexity/return_images": true, "perplexity/search_language_filter": true,
	"runway/content_moderation": true,
	"sarvam/input_audio_codec":  true,
	"vertex/serviceAccount":     true,
	"ollama/images":             true,
}

// TXE-7065: a converter that starts reading a price-looking extra param fails this test
// until the name is classified: mapped to its unified field in
// schemas.VendorPriceFieldNames (so core refuses it unless the request sent that field),
// listed in unmappedVendorPriceNames with the reason it cannot be mapped, or listed in
// notPriceFieldNames. It reads the converters' source, so it sees every literal key a
// converter reads from the extra params; a key built at run time is not seen.
func TestConvertersReadNoUnlistedVendorPriceName(t *testing.T) {
	read := regexp.MustCompile(`(?:ExtraParams|extraParams|extra|ep)\["([A-Za-z0-9_\-]+)"\]`)
	// A name the converter writes at the top level, through a struct's JSON tag or into a
	// body map (BFL's fields["width"], TXE-7499), may be mapped too (TXE-7295);
	// TestNestedPriceFieldsAreDeclaredAndRefused finds those.
	tag := regexp.MustCompile("json:\"([A-Za-z0-9_\\-]+)[,\"]|\\bfields\\[\"([A-Za-z0-9_\\-]+)\"\\]\\s*[,=]")
	written := map[string]bool{}
	unified := map[string]bool{}
	for _, requestType := range []schemas.RequestType{
		schemas.EmbeddingRequest, schemas.ImageGenerationRequest, schemas.ImageEditRequest,
		schemas.VideoGenerationRequest, schemas.SpeechRequest, schemas.TranscriptionRequest,
	} {
		fields := schemas.PriceAffectingUnifiedFields(requestType)
		if len(fields) == 0 {
			t.Fatalf("no price-affecting fields for %s", requestType)
		}
		for _, field := range fields {
			unified[field] = true
		}
	}
	for _, unpriced := range schemas.UnpricedUnifiedFields {
		unified[unpriced] = true
	}
	mapped := map[string]bool{}
	for _, alias := range schemas.VendorPriceFieldNames() {
		mapped[string(alias.Provider)+"/"+alias.Name] = true
	}
	// Vertex runs Gemini's converters for Gemini models, so a name mapped for either
	// covers the gemini directory.
	seen := map[string]bool{}
	err := filepath.WalkDir("providers", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		parts := strings.Split(filepath.ToSlash(path), "/")
		if len(parts) < 3 || parts[1] == "utils" {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, match := range tag.FindAllStringSubmatch(string(source), -1) {
			written[parts[1]+"/"+match[1]+match[2]] = true
		}
		for _, match := range read.FindAllStringSubmatch(string(source), -1) {
			name := match[1]
			key := parts[1] + "/" + name
			if seen[key] {
				continue
			}
			seen[key] = true
			if unified[name] || !vendorPriceNameKeywords.MatchString(name) {
				continue
			}
			if mapped[key] || notPriceFieldNames[key] {
				continue
			}
			if _, leftOut := unmappedVendorPriceNames[key]; leftOut {
				continue
			}
			t.Errorf("%s reads the extra param %q, which looks like a price field. Map it to its unified field in schemas.VendorPriceFieldNames (and make the converter deliver that field), or list %q in unmappedVendorPriceNames with the reason, or in notPriceFieldNames", path, name, key)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) < 100 {
		t.Fatalf("only %d extra-param reads found under providers; the scan is not seeing the converters", len(seen))
	}
	// A stale entry hides nothing but misleads the next reader. A provider that runs another
	// directory's converter is checked against that directory: Vertex runs Gemini's for Gemini
	// models, and VolcEngine and ModelArk run byteplus's Ark video converter (TXE-7493) and its Ark
	// image converter (TXE-10000).
	converterDirOf := map[string]string{"vertex": "gemini", "volcengine": "byteplus", "modelark": "byteplus"}
	for key := range mapped {
		provider, name, _ := strings.Cut(key, "/")
		otherKey := key
		if dir, ok := converterDirOf[provider]; ok {
			otherKey = dir + "/" + name
		}
		if !seen[key] && !seen[otherKey] && !written[key] && !written[otherKey] {
			t.Errorf("schemas.VendorPriceFieldNames lists %s, but no converter of that provider reads it or writes it", key)
		}
	}
	for key := range unmappedVendorPriceNames {
		if !seen[key] {
			t.Errorf("unmappedVendorPriceNames lists %s, but no converter reads it any more", key)
		}
	}
	for key := range notPriceFieldNames {
		if !seen[key] {
			t.Errorf("notPriceFieldNames lists %s, but no converter reads it any more", key)
		}
	}
}

// nestedPriceProbeModels are the extra models TestNestedPriceFieldsAreDeclaredAndRefused
// sends each price field with, beside guardModel: the names from which a provider picks a
// request shape that nests those fields elsewhere (Imagen, Veo and Omni beside the Gemini image
// models; Bedrock's embedding families). A converter that gains a shape for a new model
// family is covered once a model of it is listed here.
var nestedPriceProbeModels = map[schemas.ModelProvider][]string{
	schemas.Gemini:  {"imagen-4.0-generate-001", "veo-3.1-generate-preview", "gemini-omni-1.1-flash"},
	schemas.Vertex:  {"imagen-4.0-generate-001", "veo-3.1-generate-preview", "gemini-omni-1.1-flash-preview"},
	schemas.Bedrock: {"amazon.titan-embed-image-v1", "amazon.nova-2-multimodal-embeddings-v1:0"},
	// Wan 2.6 and earlier take parameters.size; Wan 2.7 and 3.0 (guardModel) take resolution and ratio.
	// Qwen-Image takes n and size inside parameters on the sync image endpoint.
	schemas.DashScope: {"wan2.6-t2v", "qwen-image-" + guardAllowedModel},
	// BFL's images are served only on the image task routes (TXE-7499): FLUX 3 Klein takes a
	// size, a resolution tier and an images array; Kontext takes numbered input images.
	schemas.BFL: {"flux-3-image-klein", "flux-kontext-pro"},
	// MAI-Image on Azure AI Foundry writes width and height from size (TXE-6543).
	schemas.Azure: {"MAI-Image-2.5"},
	// Kling's images are served only on the image task routes (TXE-9122): Image 4.0 nests its
	// settings, the legacy generations and omni-image endpoints take them at the top level.
	schemas.Kling: {"kling-image-4.0", "kling-image-v3", "kling-image-v3-omni", "kling-image-4.0-long"},
}

// voicelessVariant asks a probe for its operation with no voice at all. Every speech variant
// names a voice, since several providers refuse a request without one, so a key written from
// the voice is in each of them; the voiceless request shows the keys an extra param could add
// when the caller sends none (TXE-7295).
const voicelessVariant = -1

// nestedPriceProbe is one request type sent bare and then once per price-affecting field.
type nestedPriceProbe struct {
	requestType schemas.RequestType
	// send runs the operation with the n-th variant of its parameters; variant 0 is the
	// bare request the others are compared with. It returns false past the last variant, and
	// for voicelessVariant on every operation but speech.
	send func(ctx *schemas.BifrostContext, provider schemas.Provider, key schemas.Key, model string, variant int) bool
}

// nestedPriceProbeVideoBaseSeconds is the duration every video probe names on a provider that
// refuses a create naming none: Replicate, whose hosted model would pick its own length and
// report neither it nor a cost (TXE-7297).
var nestedPriceProbeVideoBaseSeconds = map[schemas.ModelProvider]string{
	schemas.Replicate: "4",
}

func nestedPriceProbes() []nestedPriceProbe {
	text := guardOriginalText
	images := []*schemas.ImageGenerationParameters{
		{}, {N: schemas.Ptr(3)}, {Size: schemas.Ptr("1024x1024")}, {Size: schemas.Ptr("1536x1024")}, {Quality: schemas.Ptr("high")},
		{AspectRatio: schemas.Ptr("16:9")}, {ResponseFormat: schemas.Ptr("b64_json")}, {OutputFormat: schemas.Ptr("jpeg")},
		{Background: schemas.Ptr("transparent")}, {Resolution: "2K"},
	}
	edits := []*schemas.ImageEditParameters{
		{}, {N: schemas.Ptr(3)}, {Size: schemas.Ptr("1024x1024")}, {Quality: schemas.Ptr("high")},
		{ResponseFormat: schemas.Ptr("b64_json")}, {OutputFormat: schemas.Ptr("jpeg")}, {Background: schemas.Ptr("transparent")},
	}
	// An image edit task also takes a resolution tier (DashScope's Wan writes it into parameters.size).
	taskEdits := append(append([]*schemas.ImageEditParameters(nil), edits...), &schemas.ImageEditParameters{Resolution: "2K"})
	videos := []*schemas.VideoGenerationParameters{
		{}, {Seconds: schemas.Ptr("8")}, {Seconds: schemas.Ptr("5")}, {Size: "1280x720"}, {Size: "720x1280"},
		{Audio: schemas.Ptr(true)}, {AspectRatio: "16:9"}, {Resolution: "1080p"}, {Resolution: "720p"},
	}
	// Every speech variant names a voice: several providers refuse a request without one.
	// The voice is itself a price field, found by sending a second voice.
	speeches := func(voice string) []*schemas.SpeechParameters {
		named := func() *schemas.SpeechVoiceInput { return &schemas.SpeechVoiceInput{Voice: schemas.Ptr(voice)} }
		other := strings.TrimSuffix(voice, "-A") + "-B"
		return []*schemas.SpeechParameters{
			{VoiceConfig: named()}, {VoiceConfig: &schemas.SpeechVoiceInput{Voice: schemas.Ptr(other)}},
			{VoiceConfig: named(), ResponseFormat: "wav"}, {VoiceConfig: named(), ResponseFormat: "opus"},
			{VoiceConfig: named(), Speed: schemas.Ptr(1.5)}, {VoiceConfig: named(), Instructions: "speak slowly"},
			{VoiceConfig: named(), LanguageCode: schemas.Ptr("en-US")},
		}
	}
	embeddings := []*schemas.EmbeddingParameters{
		{}, {Dimensions: schemas.Ptr(256)}, {EncodingFormat: schemas.Ptr("base64")}, {TaskType: schemas.Ptr("search_query")},
	}
	transcriptions := []*schemas.TranscriptionParameters{
		{}, {Language: schemas.Ptr("en")}, {ResponseFormat: schemas.Ptr("verbose_json")},
	}
	return []nestedPriceProbe{
		{schemas.ImageGenerationRequest, func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string, variant int) bool {
			if variant < 0 || variant >= len(images) {
				return false
			}
			params := *images[variant]
			_, _ = pr.ImageGeneration(ctx, key, &schemas.BifrostImageGenerationRequest{Provider: pr.GetProviderKey(), Model: model, Input: &schemas.ImageGenerationInput{Prompt: text}, Params: &params})
			return true
		}},
		{schemas.ImageEditRequest, func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string, variant int) bool {
			if variant < 0 || variant >= len(edits) {
				return false
			}
			params := *edits[variant]
			_, _ = pr.ImageEdit(ctx, key, &schemas.BifrostImageEditRequest{Provider: pr.GetProviderKey(), Model: model, Input: &schemas.ImageEditInput{Prompt: text, Images: []schemas.ImageInput{{Image: []byte("png")}}}, Params: &params})
			return true
		}},
		// The image task creates (TXE-7499), on every provider that implements them. A provider
		// without them sends nothing; one with them must send a body (imageTaskProbeSent).
		{schemas.ImageGenerationTaskRequest, func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string, variant int) bool {
			taskProvider, ok := pr.(schemas.ImageTaskProvider)
			if !ok || variant < 0 || variant >= len(images) {
				return false
			}
			params := *images[variant]
			_, _ = taskProvider.ImageGenerationTask(ctx, key, &schemas.BifrostImageGenerationRequest{Provider: pr.GetProviderKey(), Model: model, Input: &schemas.ImageGenerationInput{Prompt: text}, Params: &params})
			return true
		}},
		{schemas.ImageEditTaskRequest, func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string, variant int) bool {
			taskProvider, ok := pr.(schemas.ImageTaskProvider)
			if !ok || variant < 0 || variant >= len(taskEdits) {
				return false
			}
			params := *taskEdits[variant]
			_, _ = taskProvider.ImageEditTask(ctx, key, &schemas.BifrostImageEditRequest{Provider: pr.GetProviderKey(), Model: model, Input: &schemas.ImageEditInput{Prompt: text, Images: []schemas.ImageInput{{URL: "https://example.test/a.png"}}}, Params: &params})
			return true
		}},
		{schemas.VideoGenerationRequest, func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string, variant int) bool {
			if variant < 0 || variant >= len(videos) {
				return false
			}
			params := *videos[variant]
			// A provider that refuses a create naming no seconds sends nothing for the bare
			// variant, so every variant names a base duration there; the seconds variants
			// differ from it, so the field is still seen landing.
			if base, needed := nestedPriceProbeVideoBaseSeconds[pr.GetProviderKey()]; needed && params.Seconds == nil {
				params.Seconds = schemas.Ptr(base)
			}
			_, _ = pr.VideoGeneration(ctx, key, &schemas.BifrostVideoGenerationRequest{Provider: pr.GetProviderKey(), Model: model, Input: &schemas.VideoGenerationInput{Prompt: text}, Params: &params})
			return true
		}},
		{schemas.SpeechRequest, func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string, variant int) bool {
			variants := speeches(guardSpeechVoice(pr.GetProviderKey(), model))
			if variant == voicelessVariant {
				_, _ = pr.Speech(ctx, key, &schemas.BifrostSpeechRequest{Provider: pr.GetProviderKey(), Model: model, Input: &schemas.SpeechInput{Input: text}, Params: &schemas.SpeechParameters{}})
				return true
			}
			if variant < 0 || variant >= len(variants) {
				return false
			}
			_, _ = pr.Speech(ctx, key, &schemas.BifrostSpeechRequest{Provider: pr.GetProviderKey(), Model: model, Input: &schemas.SpeechInput{Input: text}, Params: variants[variant]})
			return true
		}},
		{schemas.EmbeddingRequest, func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string, variant int) bool {
			if variant < 0 || variant >= len(embeddings) {
				return false
			}
			params := *embeddings[variant]
			_, _ = pr.Embedding(ctx, key, &schemas.BifrostEmbeddingRequest{Provider: pr.GetProviderKey(), Model: model, Input: []schemas.EmbeddingInputItem{{Content: schemas.EmbeddingContent{{Type: schemas.EmbeddingContentPartTypeText, Text: &text}}}}, Params: &params})
			return true
		}},
		{schemas.TranscriptionRequest, func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, model string, variant int) bool {
			if variant < 0 || variant >= len(transcriptions) {
				return false
			}
			params := *transcriptions[variant]
			_, _ = pr.Transcription(ctx, key, &schemas.BifrostTranscriptionRequest{Provider: pr.GetProviderKey(), Model: model, Input: &schemas.TranscriptionInput{File: []byte(guardOriginalText), Filename: "audio.wav"}, Params: &params})
			return true
		}},
	}
}

// nestedField is a body field the probe found written with a price-affecting field: its
// dotted path (a single name at the top level), the model it was found on and the value.
type nestedField struct {
	requestType schemas.RequestType
	path        string
	model       string
	value       string
}

// topLevelPriceNamesNotRefused are top-level body keys that a converter writes, or changes,
// when a C4 price field is sent, and that core does not refuse as an extra param, with the
// reason each is safe or left out. Keyed by provider, request type and key. A key here is one
// TestNestedPriceFieldsAreDeclaredAndRefused found; one it no longer finds fails the test.
// None today: Seedream's group mode, the one entry until TXE-6605, is refused by the provider
// (ValidateBytePlusImageParams), so no converter writes it.
var topLevelPriceNamesNotRefused = map[string]string{}

// topLevelPriceNamesFound collects, across the providers of one run, the keys of
// topLevelPriceNamesNotRefused that the probe found, so an entry no converter writes any more
// is reported.
var topLevelPriceNamesFound = map[string]bool{}

// checkTopLevelPriceNames is the top-level half of TestNestedPriceFieldsAreDeclaredAndRefused
// (TXE-7295). Extra params merge into the converted body, so a key a converter writes from a
// price field, under the vendor's own name, is added unchecked by an extra param of that name
// whenever the request leaves the unified field out: BFL's duration for seconds (PR #196).
// Every top-level key that appears or changes against the bare body when a C4 field is sent
// must be refused as an extra param by schemas.CheckExtraParamPriceFieldsFor (the unified name
// itself, or a vendor name in schemas.VendorPriceFieldNames), or be listed in
// topLevelPriceNamesNotRefused with the reason.
func checkTopLevelPriceNames(t *testing.T, providerKey schemas.ModelProvider, written []nestedField) (refused int) {
	t.Helper()
	for _, field := range written {
		var planted interface{}
		if err := json.Unmarshal([]byte(field.value), &planted); err != nil {
			t.Fatalf("%s %s: %v", field.requestType, field.path, err)
		}
		req := nestedPriceRequest(field.requestType, providerKey, field.model, field.path, planted)
		bifrostErr := schemas.CheckExtraParamPriceFieldsFor(providerKey, &req)
		if bifrostErr != nil && bifrostErr.StatusCode != nil && *bifrostErr.StatusCode == 400 && bifrostErr.ExtraFields.ErrorType == schemas.ErrorTypeCallerUnsupportedParameter {
			refused++
			continue
		}
		key := string(providerKey) + "/" + string(field.requestType) + "/" + field.path
		if _, listed := topLevelPriceNamesNotRefused[key]; listed {
			topLevelPriceNamesFound[key] = true
			continue
		}
		t.Errorf("%s on %s (model %s) writes %s at the top-level key %q when a price-affecting field is sent, and an extra param %q is not refused. Map it to its unified field in schemas.VendorPriceFieldNames (core/schemas/unifiedfields.go), or list %q in topLevelPriceNamesNotRefused with the reason. Got %+v",
			providerKey, field.requestType, field.model, field.value, field.path, field.path, key, bifrostErr)
	}
	return refused
}

// nestedBodyLeaves flattens a JSON body into its leaves below the top level, keyed by
// dotted path and following objects only: what an extra param named after the parent
// object could add. A list is one leaf; nothing inside it is reachable by the merge.
func nestedBodyLeaves(prefix string, value interface{}, out map[string]string) {
	object, isObject := value.(map[string]interface{})
	if !isObject {
		if strings.Contains(prefix, ".") {
			encoded, _ := json.Marshal(value)
			out[prefix] = string(encoded)
		}
		return
	}
	for name, child := range object {
		path := name
		if prefix != "" {
			path = prefix + "." + name
		}
		nestedBodyLeaves(path, child, out)
	}
}

// nestedPriceRequest is a request of requestType whose only parameters are extra params
// that set value at a dotted body path.
func nestedPriceRequest(requestType schemas.RequestType, provider schemas.ModelProvider, model, path string, value interface{}) schemas.BifrostRequest {
	names := strings.Split(path, ".")
	var current interface{} = value
	for i := len(names) - 1; i >= 0; i-- {
		current = map[string]interface{}{names[i]: current}
	}
	extra := current.(map[string]interface{})
	text := guardOriginalText
	req := schemas.BifrostRequest{RequestType: requestType}
	switch requestType {
	case schemas.ImageGenerationRequest, schemas.ImageGenerationTaskRequest:
		req.ImageGenerationRequest = &schemas.BifrostImageGenerationRequest{Provider: provider, Model: model, Input: &schemas.ImageGenerationInput{Prompt: text}, Params: &schemas.ImageGenerationParameters{ExtraParams: extra}}
	case schemas.ImageEditRequest, schemas.ImageEditTaskRequest:
		req.ImageEditRequest = &schemas.BifrostImageEditRequest{Provider: provider, Model: model, Input: &schemas.ImageEditInput{Prompt: text, Images: []schemas.ImageInput{{Image: []byte("png")}}}, Params: &schemas.ImageEditParameters{ExtraParams: extra}}
	case schemas.VideoGenerationRequest:
		req.VideoGenerationRequest = &schemas.BifrostVideoGenerationRequest{Provider: provider, Model: model, Input: &schemas.VideoGenerationInput{Prompt: text}, Params: &schemas.VideoGenerationParameters{ExtraParams: extra}}
	case schemas.SpeechRequest:
		req.SpeechRequest = &schemas.BifrostSpeechRequest{Provider: provider, Model: model, Input: &schemas.SpeechInput{Input: text}, Params: &schemas.SpeechParameters{ExtraParams: extra}}
	case schemas.EmbeddingRequest:
		req.EmbeddingRequest = &schemas.BifrostEmbeddingRequest{Provider: provider, Model: model, Input: []schemas.EmbeddingInputItem{{Content: schemas.EmbeddingContent{{Type: schemas.EmbeddingContentPartTypeText, Text: &text}}}}, Params: &schemas.EmbeddingParameters{ExtraParams: extra}}
	case schemas.TranscriptionRequest:
		req.TranscriptionRequest = &schemas.BifrostTranscriptionRequest{Provider: provider, Model: model, Input: &schemas.TranscriptionInput{File: []byte(text), Filename: "audio.wav"}, Params: &schemas.TranscriptionParameters{ExtraParams: extra}}
	}
	return req
}

// TXE-7124, contract C4: a price-affecting field that a provider's body holds inside an
// object cannot be set through an extra param named after that object.
//
// The test finds those fields itself. For every standard provider it sends each C4
// operation bare and then once per price-affecting unified field, and reads what the
// converter put on the wire: a leaf below the top level that appears or changes with the
// field is a nested price field of that provider. Then, for each one found:
//
//   - core's check refuses an extra param that sets it, with 400
//     caller_unsupported_parameter. A provider whose converter nests a price field that
//     schemas.NestedPriceFields does not list fails here, so a new provider or a new body
//     shape is covered or the test says which line to add.
//   - sent through the real request worker and the real provider, the request is refused
//     and nothing reaches the upstream.
//
// And every path schemas.NestedPriceFields lists must be one a converter writes, so the
// table cannot keep a path no provider has.
//
// The same probe covers the top level (TXE-7295): a key the bare body lacks that a price
// field adds is one an extra param could add with no unified field showing it, so it must
// be refused by core's check (the unified name, or the vendor's name in
// schemas.VendorPriceFieldNames) or be listed in topLevelPriceNamesNotRefused with the
// reason. checkTopLevelPriceNames has the detail.
func TestNestedPriceFieldsAreDeclaredAndRefused(t *testing.T) {
	upstream := newGuardUpstream(t)
	client := &Bifrost{logger: NewNoOpLogger()}
	probes := nestedPriceProbes()

	// The streaming twin of an operation runs the same converter.
	streamTwin := map[schemas.RequestType]schemas.RequestType{
		schemas.ImageGenerationStreamRequest: schemas.ImageGenerationRequest,
		schemas.ImageEditStreamRequest:       schemas.ImageEditRequest,
		schemas.SpeechStreamRequest:          schemas.SpeechRequest,
		schemas.TranscriptionStreamRequest:   schemas.TranscriptionRequest,
	}
	for _, probe := range probes {
		if len(schemas.PriceAffectingUnifiedFields(probe.requestType)) == 0 {
			t.Fatalf("%s is probed but has no price-affecting fields", probe.requestType)
		}
	}

	total, found, probed, topRefused := 0, 0, 0, 0
	for _, providerKey := range schemas.StandardProviders {
		t.Run(string(providerKey), func(t *testing.T) {
			config := &schemas.ProviderConfig{
				NetworkConfig: schemas.NetworkConfig{BaseURL: "http://" + guardUpstreamHost, DefaultRequestTimeoutInSeconds: 10},
				ProxyConfig: &schemas.ProxyConfig{
					Type: schemas.HTTPProxy, URL: schemas.NewSecretVar(upstream.proxyURL), CACertPEM: schemas.NewSecretVar(upstream.caPEM),
				},
			}
			provider, err := client.createBaseProvider(providerKey, config)
			if err != nil {
				t.Fatalf("construct: %v", err)
			}
			body := func(probe nestedPriceProbe, model string, variant int) (leaves, top map[string]string, sent, more bool) {
				key := guardKey(providerKey)
				// The Vertex Interactions API, which an Omni model runs on, serves the
				// locations global, us and eu only; any other region is a configuration
				// error before a body is built.
				if providerKey == schemas.Vertex && schemas.IsGeminiOmniModel(model) {
					key.VertexKeyConfig.Region = *schemas.NewSecretVar("global")
				}
				upstream.take()
				ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
				ctx.SetValue(schemas.BifrostContextKeyPassthroughExtraParams, true)
				func() {
					// The upstream's answer is no provider's response shape, and a few
					// providers do not survive that. What they sent is already recorded.
					defer func() { _ = recover() }()
					more = probe.send(ctx, provider, key, model, variant)
				}()
				leaves, top = map[string]string{}, map[string]string{}
				for _, request := range upstream.take() {
					var decoded interface{}
					if json.Unmarshal(request.body, &decoded) == nil {
						nestedBodyLeaves("", decoded, leaves)
						if object, isObject := decoded.(map[string]interface{}); isObject {
							for name, value := range object {
								encoded, _ := json.Marshal(value)
								top[name] = string(encoded)
							}
						}
						sent = true
						break
					}
				}
				return leaves, top, sent, more
			}

			var nested, topLevel []nestedField
			seen, seenTop := map[string]bool{}, map[string]bool{}
			sentFor := map[schemas.RequestType]bool{}
			for _, model := range append([]string{guardModel(providerKey)}, nestedPriceProbeModels[providerKey]...) {
				for _, probe := range probes {
					bare, bareTop, bareSent, _ := body(probe, model, 0)
					sentFor[probe.requestType] = sentFor[probe.requestType] || bareSent
					for variant := 1; ; variant++ {
						with, withTop, _, more := body(probe, model, variant)
						if !more {
							break
						}
						// Nothing to compare with: the provider does not serve the
						// operation, or sends no JSON body for it.
						if !bareSent {
							continue
						}
						for path, value := range with {
							id := string(probe.requestType) + " " + path
							if was, inBare := bare[path]; (!inBare || was != value) && !seen[id] {
								seen[id] = true
								nested = append(nested, nestedField{probe.requestType, path, model, value})
							}
						}
						// Only a top-level key the bare body lacks can be added by an extra
						// param: the merge refuses one naming a key the converter set, even
						// to "" (utils.MergeExtraParamsIntoJSON), and nestedBodyLeaves covers
						// what lies inside an object.
						for name, value := range withTop {
							id := string(probe.requestType) + " " + name
							if _, inBare := bareTop[name]; inBare || seenTop[id] {
								continue
							}
							seenTop[id] = true
							topLevel = append(topLevel, nestedField{probe.requestType, name, model, value})
						}
					}
					// The bare speech request names a voice; the keys it has that a
					// voiceless one lacks are written from the voice.
					if _, voicelessTop, voicelessSent, isSpeech := body(probe, model, voicelessVariant); isSpeech && bareSent && voicelessSent {
						for name, value := range bareTop {
							id := string(probe.requestType) + " " + name
							if _, inVoiceless := voicelessTop[name]; inVoiceless || seenTop[id] {
								continue
							}
							seenTop[id] = true
							topLevel = append(topLevel, nestedField{probe.requestType, name, model, value})
						}
					}
				}
			}
			// A provider that implements the image task creates is probed through them, so a new
			// image task provider cannot pass by sending nothing (TXE-7499).
			if _, isTaskProvider := provider.(schemas.ImageTaskProvider); isTaskProvider {
				for _, requestType := range []schemas.RequestType{schemas.ImageGenerationTaskRequest, schemas.ImageEditTaskRequest} {
					if !sentFor[requestType] {
						t.Errorf("%s implements schemas.ImageTaskProvider, but no %s probe reached its upstream with a JSON body; add a model it serves to nestedPriceProbeModels", providerKey, requestType)
					}
				}
			}
			topRefused += checkTopLevelPriceNames(t, providerKey, topLevel)
			probed++
			sort.Slice(nested, func(i, j int) bool {
				if nested[i].requestType != nested[j].requestType {
					return nested[i].requestType < nested[j].requestType
				}
				return nested[i].path < nested[j].path
			})

			// Every nested price field the converter writes is refused as an extra param.
			for _, field := range nested {
				var planted interface{}
				if err := json.Unmarshal([]byte(field.value), &planted); err != nil {
					t.Fatalf("%s %s: %v", field.requestType, field.path, err)
				}
				req := nestedPriceRequest(field.requestType, providerKey, field.model, field.path, planted)
				bifrostErr := schemas.CheckExtraParamPriceFieldsFor(providerKey, &req)
				if bifrostErr == nil || bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != 400 || bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerUnsupportedParameter {
					t.Errorf("%s on %s (model %s) writes the price-affecting value %s at %s, and an extra param that sets it there is not refused. List the path in nestedPriceFields (core/schemas/unifiedfields.go) with the unified field it is written from. Got %+v",
						providerKey, field.requestType, field.model, field.value, field.path, bifrostErr)
				}
			}

			// Every listed path is one the converter writes.
			listed := 0
			for _, entry := range schemas.NestedPriceFields() {
				if entry.Provider != providerKey {
					continue
				}
				listed++
				for _, requestType := range entry.Requests {
					base := requestType
					if twin, isStream := streamTwin[requestType]; isStream {
						base = twin
						if !slices.Contains(entry.Requests, twin) {
							t.Errorf("nestedPriceFields lists %s for %s but not for %s, which runs the same converter", entry.Path, requestType, twin)
						}
					}
					if !seen[string(base)+" "+entry.Path] {
						t.Errorf("nestedPriceFields lists %s for %s on %s, but no price-affecting field sent through that converter lands there; remove the entry, or add the model that takes that shape to nestedPriceProbeModels", entry.Path, requestType, providerKey)
					}
				}
			}
			if listed == 0 {
				return
			}
			total += listed

			// Through the real worker and the real provider: refused, and nothing is sent.
			account := NewMockAccount()
			account.AddProvider(providerKey, 1, 4)
			workerKey := guardKey(providerKey)
			workerKey.Models, workerKey.Weight = schemas.WhiteList{"*"}, 100
			account.SetKeysForProvider(providerKey, []schemas.Key{workerKey})
			core, err := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewNoOpLogger()})
			if err != nil {
				t.Fatalf("Init: %v", err)
			}
			t.Cleanup(core.Shutdown)
			workerConfig, err := account.GetConfigForProvider(providerKey)
			if err != nil {
				t.Fatalf("GetConfigForProvider: %v", err)
			}
			workerConfig.NetworkConfig, workerConfig.ProxyConfig = config.NetworkConfig, config.ProxyConfig
			pq := &ProviderQueue{queue: make(chan *ChannelMessage, 2), done: make(chan struct{})}
			var wg sync.WaitGroup
			wg.Add(1)
			go core.requestWorker(provider, workerConfig, pq, &wg)
			t.Cleanup(func() { pq.signalClosing(); wg.Wait() })

			upstream.take()
			sent := 0
			for _, field := range nested {
				var planted interface{}
				_ = json.Unmarshal([]byte(field.value), &planted)
				ctx, cancel := schemas.NewBifrostContextWithCancel(context.Background())
				tracer := core.getTracer()
				ctx.SetValue(schemas.BifrostContextKeyTracer, tracer)
				ctx.SetValue(schemas.BifrostContextKeyTraceID, tracer.CreateTrace(""))
				ctx.SetValue(schemas.BifrostContextKeyPassthroughExtraParams, true)
				msg := core.getChannelMessage(nestedPriceRequest(field.requestType, providerKey, field.model, field.path, planted))
				msg.Context = ctx
				pq.queue <- msg
				var bifrostErr *schemas.BifrostError
				select {
				case <-msg.Response:
				case e := <-msg.Err:
					bifrostErr = &e
				case <-time.After(10 * time.Second):
					cancel()
					t.Fatalf("%s %s: the worker never answered", field.requestType, field.path)
				}
				cancel()
				sent++
				// error.param is the nested path, or its first name when that object is itself
				// a unified price field and the top-level rule refuses it (voice.name).
				parent, _, _ := strings.Cut(field.path, ".")
				if bifrostErr == nil || bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != 400 ||
					bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerUnsupportedParameter || bifrostErr.Error == nil ||
					(bifrostErr.Error.Param != field.path && bifrostErr.Error.Param != parent) {
					t.Errorf("%s with %s among its extra params: want 400 %s with error.param %q from the worker, got %+v",
						field.requestType, field.path, schemas.ErrorTypeCallerUnsupportedParameter, field.path, bifrostErr)
				}
			}
			if requests := upstream.take(); len(requests) != 0 {
				t.Errorf("%d requests reached the upstream for %d refused requests, want 0: first %s", len(requests), sent, requests[0].target)
			}
			found += sent
			t.Logf("%s: %d nested price fields found and refused through the worker, %d listed", providerKey, sent, listed)
		})
	}
	// A stale entry hides nothing but misleads the next reader. Only a run over every
	// provider can tell.
	if probed == len(schemas.StandardProviders) {
		// Every unified name a converter writes at the top level is among these, so a run
		// that refuses none is not seeing the bodies.
		if topRefused < 50 {
			t.Errorf("only %d top-level price fields written and refused across all providers; the probe is not seeing the bodies", topRefused)
		}
		for key := range topLevelPriceNamesNotRefused {
			if !topLevelPriceNamesFound[key] {
				t.Errorf("topLevelPriceNamesNotRefused lists %s, but no converter writes it unrefused any more", key)
			}
		}
	}
	t.Logf("%d nested price fields across all providers, %d table entries; %d top-level price fields refused", found, total, topRefused)
	if total == 0 {
		t.Fatal("no provider has a listed nested price field: the table or the probes no longer work")
	}
}

// videoTierProbeTiers are the tiers TestVideoTierReadersMatchConverters sends. Each is one a
// video provider documents; a converter that refuses one sends nothing for it, which is not a read.
var videoTierProbeTiers = []string{"720p", "1080p", "4k"}

// videoTierForwardedNotRendered are providers whose converter puts extra_params.resolution in
// the body only because it forwards every extra param, with the reason the tier is not counted
// as rendered. Such a provider stays out of schemas.VideoTierReaderFor, so a requested tier is
// priced at the dearer of it and the size: it never lowers the price.
var videoTierForwardedNotRendered = map[schemas.ModelProvider]string{
	schemas.Replicate: "replicate.ToReplicateVideoGenerationInput copies every extra param into the hosted model's input; whether that model has a resolution input, and renders it, depends on the model",
}

// TestVideoTierReadersMatchConverters keeps schemas.VideoTierReaderFor in step with the video
// converters (fork, TXE-7101). Settlement reads the rate band from a requested resolution tier
// only when that table says the provider renders it, so:
//   - a provider whose converter sends the tier and is not listed is priced as if it might not
//     render it: a job sent with a resolution and no size can be charged the unbanded rate;
//   - a provider listed that no longer sends it is priced at the tier the caller named, whatever
//     it rendered.
//
// Every standard provider is sent a video create bare, then with each tier in the typed field and
// then in extra_params.resolution, with extra-param passthrough off so only what the converter
// itself reads can land. A tier that changes what reaches the upstream is read from there.
func TestVideoTierReadersMatchConverters(t *testing.T) {
	upstream := newGuardUpstream(t)
	client := &Bifrost{logger: NewNoOpLogger()}
	boundary := regexp.MustCompile(`--[0-9A-Za-z'()+_,\-./:=?]{8,70}`)
	// Runware names every task with a fresh UUID.
	uuid := regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

	// signature is everything the converter sent for one create: each request's target and its
	// body, with a multipart boundary (random per request) blanked. "" when nothing was sent.
	signature := func(provider schemas.Provider, key schemas.Key, model string, params schemas.VideoGenerationParameters) string {
		if base, needed := nestedPriceProbeVideoBaseSeconds[provider.GetProviderKey()]; needed && params.Seconds == nil {
			params.Seconds = schemas.Ptr(base)
		}
		upstream.take()
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		func() {
			// The upstream's answer is no provider's response shape; what was sent is recorded.
			defer func() { _ = recover() }()
			_, _ = provider.VideoGeneration(ctx, key, &schemas.BifrostVideoGenerationRequest{
				Provider: provider.GetProviderKey(), Model: model,
				Input: &schemas.VideoGenerationInput{Prompt: guardOriginalText}, Params: &params,
			})
		}()
		var sent strings.Builder
		for _, request := range upstream.take() {
			sent.WriteString(request.target)
			sent.WriteByte('\n')
			sent.Write(uuid.ReplaceAll(boundary.ReplaceAll(request.body, []byte("--BOUNDARY")), []byte("UUID")))
			sent.WriteByte('\n')
		}
		return sent.String()
	}

	observed := map[schemas.ModelProvider]schemas.VideoTierReader{}
	sentAny, probed := 0, 0
	for _, providerKey := range schemas.StandardProviders {
		t.Run(string(providerKey), func(t *testing.T) {
			config := &schemas.ProviderConfig{
				NetworkConfig: schemas.NetworkConfig{BaseURL: "http://" + guardUpstreamHost, DefaultRequestTimeoutInSeconds: 10},
				ProxyConfig: &schemas.ProxyConfig{
					Type: schemas.HTTPProxy, URL: schemas.NewSecretVar(upstream.proxyURL), CACertPEM: schemas.NewSecretVar(upstream.caPEM),
				},
			}
			provider, err := client.createBaseProvider(providerKey, config)
			if err != nil {
				t.Fatalf("construct: %v", err)
			}
			var reader schemas.VideoTierReader
			// A documented tier (VideoTierReader.Tiers) is trusted to be what the provider renders,
			// so each spelling must reach the upstream: one the converter refuses or drops is not.
			documented := map[string]bool{}
			for _, model := range append([]string{guardModel(providerKey)}, nestedPriceProbeModels[providerKey]...) {
				key := guardKey(providerKey)
				bare := signature(provider, key, model, schemas.VideoGenerationParameters{})
				if bare == "" {
					continue
				}
				sentAny++
				if again := signature(provider, key, model, schemas.VideoGenerationParameters{}); again != bare {
					t.Fatalf("model %s: two identical creates sent different requests, so a tier cannot be told apart; blank what varies in signature.\nfirst:  %s\nsecond: %s", model, bare, again)
				}
				for spelling := range schemas.VideoTierReaderFor(providerKey).Tiers {
					if sent := signature(provider, key, model, schemas.VideoGenerationParameters{Resolution: schemas.TolerantString(spelling)}); sent != "" && sent != bare {
						documented[spelling] = true
					}
				}
				for _, tier := range videoTierProbeTiers {
					if typed := signature(provider, key, model, schemas.VideoGenerationParameters{Resolution: schemas.TolerantString(tier)}); typed != "" && typed != bare {
						reader.Typed = true
					}
					if extra := signature(provider, key, model, schemas.VideoGenerationParameters{ExtraParams: map[string]any{"resolution": tier}}); extra != "" && extra != bare {
						reader.Extra = true
					}
				}
			}
			for spelling := range schemas.VideoTierReaderFor(providerKey).Tiers {
				if !documented[spelling] {
					t.Errorf("schemas.VideoTierReaderFor(%s).Tiers lists %q, but a create naming it sent nothing different to the upstream; the converter refuses or drops it, so remove it", providerKey, spelling)
				}
			}
			probed++
			observed[providerKey] = reader
			if reason, forwarded := videoTierForwardedNotRendered[providerKey]; forwarded {
				if !reader.Extra || reader.Typed {
					t.Errorf("videoTierForwardedNotRendered lists %s, but its converter now sends extra_params.resolution: %v and reads the typed field: %v; remove the entry and list it in schemas.VideoTierReaderFor if it reads the tier", providerKey, reader.Extra, reader.Typed)
				}
				t.Logf("%s forwards extra_params.resolution without reading it: %s", providerKey, reason)
				reader.Extra = false
			}
			listed := schemas.VideoTierReaderFor(providerKey)
			if reader.Typed != listed.Typed || reader.Extra != listed.Extra {
				t.Errorf("%s's video converter reads the resolution tier from the typed field: %v, from extra_params.resolution: %v; schemas.VideoTierReaderFor lists typed: %v, extra: %v. Correct its entry in core/schemas/videotiers.go, naming the code that reads it, so settlement prices the tier the provider rendered",
					providerKey, reader.Typed, reader.Extra, listed.Typed, listed.Extra)
			}
		})
	}
	// The rest needs every provider: only a full run can tell.
	if probed != len(schemas.StandardProviders) {
		return
	}
	// The probe must be seeing video bodies: the providers listed today all send one.
	if sentAny < 6 {
		t.Fatalf("only %d provider/model pairs sent a video create to the upstream; the probe is not reaching the converters", sentAny)
	}
	for provider := range schemas.VideoTierReaders() {
		if !slices.Contains(schemas.StandardProviders, provider) {
			t.Errorf("schemas.VideoTierReaderFor lists %s, which is not a standard provider this test can probe", provider)
		}
	}
	t.Logf("observed tier readers: %+v", observed)
}

// A refusal reached through the core request path echoes a bounded amount of the caller's input
// (fork, TXE-7142). A megabyte-scale extra-param key that names the model (the rule ignores
// underscores) and a megabyte-scale video size are both refused, with no upstream call, and the
// error stays a few KiB however large the input was.
func TestCallerRefusalsAreBoundedOnTheRequestPath(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(server.Close)

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 10, server.URL)
	account.AddProviderWithBaseURL(schemas.BytePlus, 1, 10, server.URL)
	client, initErr := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewNoOpLogger()})
	if initErr != nil {
		t.Fatalf("Init failed: %v", initErr)
	}
	t.Cleanup(client.Shutdown)

	assertBounded := func(t *testing.T, what string, bifrostErr *schemas.BifrostError) {
		t.Helper()
		if bifrostErr == nil || bifrostErr.Error == nil {
			t.Fatalf("%s: want a refusal, got %+v", what, bifrostErr)
		}
		encoded, _ := json.Marshal(bifrostErr)
		if len(encoded) > 2*schemas.MaxRefusalMessageBytes {
			t.Errorf("%s: the refusal encodes to %d bytes, want a bounded one", what, len(encoded))
		}
		if p, _ := bifrostErr.Error.Param.(string); len(p) > schemas.MaxEchoedNameBytes {
			t.Errorf("%s: error.param is %d bytes, want at most %d", what, len(p), schemas.MaxEchoedNameBytes)
		}
	}

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	defer ctx.Cancel()
	ctx.SetValue(schemas.BifrostContextKeyPassthroughExtraParams, true)
	hugeModelKey := "model" + strings.Repeat("_\xff\x00", 350000)
	_, bifrostErr := client.ChatCompletionRequest(ctx, &schemas.BifrostChatRequest{
		Provider: schemas.OpenAI,
		Model:    "gpt-4o-mini",
		Input:    []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("hi")}}},
		Params:   &schemas.ChatParameters{ExtraParams: map[string]interface{}{hugeModelKey: "gpt-4o"}},
	})
	assertBounded(t, "an extra param naming the model under a huge key", bifrostErr)

	videoCtx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	defer videoCtx.Cancel()
	_, bifrostErr = client.VideoGenerationRequest(videoCtx, &schemas.BifrostVideoGenerationRequest{
		Provider: schemas.BytePlus,
		Model:    "dreamina-seedance-2-5-260628",
		Input:    &schemas.VideoGenerationInput{Prompt: "a paper boat"},
		Params:   &schemas.VideoGenerationParameters{Size: strings.Repeat("\x00", 1<<20)},
	})
	assertBounded(t, "a huge video size", bifrostErr)

	if got := calls.Load(); got != 0 {
		t.Errorf("refused requests made %d upstream calls, want 0", got)
	}
}

// fasthttpClientsIn returns every *fasthttp.Client reachable from v through pointers, structs and
// embedded fields, so a provider that embeds another (OpenAI-compatible providers do) or keeps a
// second client (streaming, single-attempt) is covered too. Unexported fields can be read, not set,
// through reflect, which is all this needs.
func fasthttpClientsIn(v reflect.Value, path string, seen map[uintptr]bool, out map[string]reflect.Value) {
	clientType := reflect.TypeOf((*fasthttp.Client)(nil))
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return
		}
		if v.Type() == clientType {
			out[path] = v.Elem()
			return
		}
		if seen[v.Pointer()] {
			return
		}
		seen[v.Pointer()] = true
		fasthttpClientsIn(v.Elem(), path, seen, out)
	case reflect.Interface:
		if !v.IsNil() {
			fasthttpClientsIn(v.Elem(), path, seen, out)
		}
	case reflect.Struct:
		// Only Bifrost's own structs: a library struct is not a provider's client to check.
		if !strings.HasPrefix(v.Type().PkgPath(), "github.com/capsohq/bifrost/core") {
			return
		}
		for i := 0; i < v.NumField(); i++ {
			fasthttpClientsIn(v.Field(i), path+"."+v.Type().Field(i).Name, seen, out)
		}
	}
}

// TXE-7148: every provider's fasthttp clients read a buffered response under a limit. The context
// transport applies client.max_response_body_size_mb when a client sets no cap of its own, so a
// client is capped when it uses that transport or sets MaxResponseBodySize itself. A provider
// built from a bare &fasthttp.Client{} without ConfigureDialer reads an unbounded body, and fails
// here by name.
func TestEveryProviderFasthttpClientCapsBufferedResponses(t *testing.T) {
	contextTransport := reflect.TypeOf(providerUtils.NewContextTransport())
	client := &Bifrost{logger: NewNoOpLogger()}
	checked := 0
	for _, providerKey := range schemas.StandardProviders {
		provider, err := client.createBaseProvider(providerKey, &schemas.ProviderConfig{})
		if err != nil {
			t.Fatalf("construct %s with an empty configuration: %v", providerKey, err)
		}
		clients := map[string]reflect.Value{}
		fasthttpClientsIn(reflect.ValueOf(provider), string(providerKey), map[uintptr]bool{}, clients)
		for path, c := range clients {
			checked++
			transport := c.FieldByName("Transport")
			viaContextTransport := !transport.IsNil() && transport.Elem().Type() == contextTransport
			if !viaContextTransport && c.FieldByName("MaxResponseBodySize").Int() <= 0 {
				t.Errorf("%s: fasthttp client reads a buffered response with no size limit; build it through providerUtils.ConfigureDialer (the context transport) or set MaxResponseBodySize", path)
			}
		}
	}
	if checked < len(schemas.StandardProviders) {
		t.Fatalf("found %d fasthttp clients across %d providers: the walk is not reaching provider clients", checked, len(schemas.StandardProviders))
	}
}

// unboundedReadAllowlist lists the whole-body reads in provider and network code that do not read
// an upstream response, keyed by file and enclosing function. Each needs a reason.
var unboundedReadAllowlist = map[string]string{
	"providers/utils/utils.go (*fasthttpRoundTripper).RoundTrip": "reads the outbound request body a library hands to the provider's net/http client",
	"providers/bedrock/bedrock.go signAWSRequest":                "hashes the outbound request body for the SigV4 signature",
	"network/multipart.go ParseMultipartFormFields":              "reads parts of a caller's multipart request already in memory",
	"network/multipart.go ReconstructMultipartBody":              "reads parts of a caller's multipart request already in memory",
}

// TXE-7148: provider and network code reads a whole upstream body only through
// network.ReadAllBounded / ReadAllLimit / NewBoundedReader (or a read already capped by
// io.LimitReader). Each of these, written anywhere else, reads an upstream body of any size into
// memory: io.ReadAll or ioutil.ReadAll of an uncapped reader, fasthttp's BodyGunzip, BodyInflate,
// BodyUnbrotli, BodyUnzstd and BodyUncompressed, a JSON decoder or a ReadFrom on a .Body. Before
// this check, Bedrock read every answer with io.ReadAll(resp.Body) and CheckAndDecodeBody
// decompressed without a bound.
func TestNoUnboundedUpstreamBodyReads(t *testing.T) {
	boundedWrappers := map[string]bool{"LimitReader": true, "NewBoundedReader": true}
	decompressors := map[string]bool{"BodyGunzip": true, "BodyInflate": true, "BodyUnbrotli": true, "BodyUnzstd": true, "BodyUncompressed": true}
	isBodyExpr := func(e ast.Expr) bool {
		sel, ok := e.(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "Body"
	}
	isBoundedCall := func(e ast.Expr) bool {
		call, ok := e.(*ast.CallExpr)
		if !ok {
			return false
		}
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			return boundedWrappers[fn.Sel.Name]
		case *ast.Ident:
			return boundedWrappers[fn.Name]
		}
		return false
	}
	funcName := func(fd *ast.FuncDecl) string {
		if fd.Recv == nil || len(fd.Recv.List) == 0 {
			return fd.Name.Name
		}
		recv := fd.Recv.List[0].Type
		star := ""
		if s, ok := recv.(*ast.StarExpr); ok {
			recv, star = s.X, "*"
		}
		if g, ok := recv.(*ast.IndexExpr); ok {
			recv = g.X
		}
		if id, ok := recv.(*ast.Ident); ok {
			return "(" + star + id.Name + ")." + fd.Name.Name
		}
		return fd.Name.Name
	}

	var violations []string
	usedAllowlist := map[string]bool{}
	for _, root := range []string{"providers", "network"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				key := filepath.ToSlash(path) + " " + funcName(fd)
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					// A bounded read whose error is dropped turns an over-limit body into an empty
					// one: the caller then reports the vendor's status, which core may retry or
					// send to a fallback, instead of the gateway's refusal.
					if assign, ok := n.(*ast.AssignStmt); ok && len(assign.Lhs) == 2 && len(assign.Rhs) == 1 {
						if blank, ok := assign.Lhs[1].(*ast.Ident); ok && blank.Name == "_" {
							if rc, ok := assign.Rhs[0].(*ast.CallExpr); ok {
								if rsel, ok := rc.Fun.(*ast.SelectorExpr); ok && (rsel.Sel.Name == "ReadAllBounded" || rsel.Sel.Name == "ReadAllLimit") {
									violations = append(violations, fmt.Sprintf("%s: the error of %s is discarded in %s; an over-limit body must fail the request (wrap it with providerUtils.NewBifrostOperationError)", fset.Position(assign.Pos()), rsel.Sel.Name, funcName(fd)))
								}
							}
						}
					}
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					pkg, _ := sel.X.(*ast.Ident)
					what := ""
					switch {
					case sel.Sel.Name == "ReadAll" && pkg != nil && (pkg.Name == "io" || pkg.Name == "ioutil"):
						if len(call.Args) == 1 && !isBoundedCall(call.Args[0]) {
							what = pkg.Name + ".ReadAll of an uncapped reader"
						}
					case decompressors[sel.Sel.Name] && len(call.Args) == 0:
						what = sel.Sel.Name + "(), which decompresses without a bound"
					case sel.Sel.Name == "NewDecoder" && len(call.Args) == 1 && isBodyExpr(call.Args[0]):
						what = "a decoder on an uncapped .Body"
					case sel.Sel.Name == "ReadFrom" && len(call.Args) == 1 && isBodyExpr(call.Args[0]):
						what = "ReadFrom of an uncapped .Body"
					}
					if what == "" {
						return true
					}
					if _, ok := unboundedReadAllowlist[key]; ok {
						usedAllowlist[key] = true
						return true
					}
					violations = append(violations, fmt.Sprintf("%s: %s in %s; read upstream bodies with network.ReadAllBounded (or wrap the reader in network.NewBoundedReader)", fset.Position(call.Pos()), what, funcName(fd)))
					return true
				})
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	for _, v := range violations {
		t.Error(v)
	}
	// A stale entry would let a new read in that function through unseen.
	for key := range unboundedReadAllowlist {
		if !usedAllowlist[key] {
			t.Errorf("unboundedReadAllowlist entry %q matches no read any more; remove it", key)
		}
	}
}

// TXE-7148: an answer past the response limit ends the request, on the primary and on a
// fallback alike: another provider would be another request that may be billed. Core neither
// retries it nor rotates the key either (ClassifyFailure: is_bifrost_error is Unknown).
func TestResponseBodyTooLargeStopsFallbacksAndRetries(t *testing.T) {
	bifrost := &Bifrost{logger: NewDefaultLogger(schemas.LogLevelError)}
	tooLarge := providerUtils.NewResponseBodyTooLargeError(&network.ResponseBodyTooLargeError{Limit: 1 << 20})
	req := &schemas.BifrostRequest{
		RequestType: schemas.ChatCompletionRequest,
		ChatRequest: &schemas.BifrostChatRequest{
			Provider: schemas.OpenAI, Model: "gpt-4o",
			Fallbacks: []schemas.Fallback{{Provider: schemas.Anthropic, Model: "claude-sonnet-4-5"}},
		},
	}
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	if bifrost.shouldTryFallbacks(ctx, req, tooLarge) {
		t.Fatal("a primary answer past the response limit must not fall back")
	}
	if bifrost.shouldContinueWithFallbacks(schemas.Fallback{Provider: schemas.Anthropic}, tooLarge) {
		t.Fatal("a fallback answer past the response limit must end the fallback chain")
	}
	if class := ClassifyFailure(tooLarge); class == schemas.FailureClassTransient || class.IsPerKey() {
		t.Fatalf("ClassifyFailure = %q: the same request gets the same answer, so it is neither retried nor rotated", class)
	}
}

// Threshold-crossing tests for the large-payload eligibility rule (TXE-7082), through
// Bifrost's dispatch and the real providers against a local fixture. The large-payload hook
// and the response threshold are set on the context the way a transport hook sets them.

// largePayloadUpstream records what a provider sent to its vendor.
type largePayloadUpstream struct {
	mu     sync.Mutex
	bodies []string
	paths  []string
}

func (u *largePayloadUpstream) calls() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.bodies)
}

func (u *largePayloadUpstream) lastBody() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.bodies) == 0 {
		return ""
	}
	return u.bodies[len(u.bodies)-1]
}

// largePayloadClient starts one fixture per provider, each answering every request with
// that provider's response, and a Bifrost client configured to reach them.
func largePayloadClient(t *testing.T, responses map[schemas.ModelProvider]string) (*Bifrost, map[schemas.ModelProvider]*largePayloadUpstream) {
	t.Helper()
	account := NewMockAccount()
	upstreams := map[schemas.ModelProvider]*largePayloadUpstream{}
	for provider, response := range responses {
		upstream := &largePayloadUpstream{}
		upstreams[provider] = upstream
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			upstream.mu.Lock()
			upstream.bodies = append(upstream.bodies, string(body))
			upstream.paths = append(upstream.paths, r.URL.Path)
			upstream.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, response)
		}))
		t.Cleanup(server.Close)
		account.AddProviderWithBaseURL(provider, 1, 4, server.URL)
		account.configs[provider].NetworkConfig.AllowPrivateNetwork = true
		account.configs[provider].NetworkConfig.MaxRetries = 0
		account.keys[provider][0].Models = schemas.WhiteList{"*"}
	}
	client, err := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewNoOpLogger()})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(client.Shutdown)
	return client, upstreams
}

// stageLargeRequest puts a request body on the context as the large-payload hook does: the
// body is a stream, nothing of it is parsed, and only routing metadata is known.
func stageLargeRequest(ctx *schemas.BifrostContext, body, model string) {
	ctx.SetValue(schemas.BifrostContextKeyLargePayloadMode, true)
	ctx.SetValue(schemas.BifrostContextKeyLargePayloadReader, io.Reader(strings.NewReader(body)))
	ctx.SetValue(schemas.BifrostContextKeyLargePayloadContentLength, len(body))
	ctx.SetValue(schemas.BifrostContextKeyLargePayloadContentType, "application/json")
	ctx.SetValue(schemas.BifrostContextKeyLargePayloadMetadata, &schemas.LargePayloadMetadata{Model: model})
}

func routeCtx(wire string) *schemas.BifrostContext {
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	if wire != "" {
		ctx.SetValue(schemas.BifrostContextKeyIntegrationType, wire)
	}
	return ctx
}

// cohereEmbedResponse is Cohere's /v2/embed answer: the tokens Cohere bills are under
// meta.billed_units, not in a usage object, and floats pads the body past a threshold.
func cohereEmbedResponse(floats int) string {
	values := make([]string, floats)
	for i := range values {
		values[i] = "0.125"
	}
	return `{"id":"emb_1","embeddings":{"float":[[` + strings.Join(values, ",") + `]]},"texts":["hello"],"meta":{"api_version":{"version":"2"},"billed_units":{"input_tokens":7}}}`
}

const (
	openAIChatResponse      = `{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-5","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`
	anthropicMessageReponse = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":1}}`
)

// A converted response is the same below and above the response threshold: the caller gets
// unified usage from Cohere's billed units, and the vendor gets the mapped native field. On
// the code before TXE-7082 the response above the threshold was Cohere's own body streamed
// raw, with no usage on the response.
func TestLargeResponseAboveThresholdIsStillConverted(t *testing.T) {
	text := "hello"
	request := func() *schemas.BifrostEmbeddingRequest {
		return &schemas.BifrostEmbeddingRequest{
			Provider: schemas.Cohere,
			Model:    "embed-v4.0",
			Params:   &schemas.EmbeddingParameters{TaskType: schemas.Ptr("search_query")},
			Input:    []schemas.EmbeddingInputItem{{Content: schemas.EmbeddingContent{{Type: schemas.EmbeddingContentPartTypeText, Text: &text}}}},
		}
	}
	type observed struct {
		promptTokens int
		dimensions   int
		inputType    string
	}
	observe := func(t *testing.T, threshold int64) observed {
		t.Helper()
		client, upstreams := largePayloadClient(t, map[schemas.ModelProvider]string{schemas.Cohere: cohereEmbedResponse(4000)})
		ctx := routeCtx("")
		if threshold > 0 {
			ctx.SetValue(schemas.BifrostContextKeyLargeResponseThreshold, threshold)
		}
		response, bifrostErr := client.EmbeddingRequest(ctx, request())
		if bifrostErr != nil {
			t.Fatalf("embedding failed: %s", bifrostErr.Error.Message)
		}
		if ctx.Value(schemas.BifrostContextKeyLargeResponseMode) != nil {
			t.Error("the response was handed to the transport as a raw stream")
		}
		var wire struct {
			InputType string `json:"input_type"`
		}
		if err := json.Unmarshal([]byte(upstreams[schemas.Cohere].lastBody()), &wire); err != nil {
			t.Fatalf("upstream body is not JSON: %v", err)
		}
		got := observed{inputType: wire.InputType}
		if response.Usage != nil {
			got.promptTokens = response.Usage.PromptTokens
		}
		if len(response.Data) == 1 {
			got.dimensions = len(response.Data[0].Embedding.EmbeddingArray)
		}
		return got
	}

	below := observe(t, 0)
	above := observe(t, 1024)
	want := observed{promptTokens: 7, dimensions: 4000, inputType: "search_query"}
	if below != want {
		t.Errorf("below the threshold: got %+v, want %+v", below, want)
	}
	if above != want {
		t.Errorf("above the threshold: got %+v, want %+v (the same as below)", above, want)
	}
}

// A staged large request reaches the vendor unparsed only where the caller's wire is the
// vendor's. Everywhere else it is refused with 413 before anything is written upstream. On
// the code before TXE-7082 the converting rows were streamed too: Mistral received the
// OpenAI body as written, and Cohere a unified embeddings body with no input_type.
func TestStagedLargeRequestIsForwardedOnlyWhereNothingIsConverted(t *testing.T) {
	const (
		embeddings = "embeddings"
		chat       = "chat"
		responses  = "responses"
		speech     = "speech"
	)
	for _, tt := range []struct {
		name      string
		wire      string
		provider  schemas.ModelProvider
		model     string
		operation string
		guardrail bool
		wantRaw   bool
	}{
		{"cohere embeddings on the neutral route", "", schemas.Cohere, "embed-v4.0", embeddings, false, false},
		{"cohere embeddings on the OpenAI route", "openai", schemas.Cohere, "embed-v4.0", embeddings, false, false},
		{"cohere embeddings on the Cohere route", "cohere", schemas.Cohere, "embed-v4.0", embeddings, false, true},
		{"mistral chat on the OpenAI route", "openai", schemas.Mistral, "mistral-large-latest", chat, false, false},
		{"elevenlabs speech on the OpenAI route", "openai", schemas.Elevenlabs, "eleven_v3", speech, false, false},
		{"openai chat on the OpenAI route", "openai", schemas.OpenAI, "gpt-5", chat, false, true},
		{"openai chat on the neutral route", "", schemas.OpenAI, "gpt-5", chat, false, false},
		{"anthropic messages on the Anthropic route", "anthropic", schemas.Anthropic, "claude-sonnet-4-5", responses, false, true},
		{"anthropic messages with a guardrail that rewrites the body", "anthropic", schemas.Anthropic, "claude-sonnet-4-5", responses, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client, upstreams := largePayloadClient(t, map[schemas.ModelProvider]string{
				schemas.Cohere:     cohereEmbedResponse(2),
				schemas.Mistral:    openAIChatResponse,
				schemas.OpenAI:     openAIChatResponse,
				schemas.Elevenlabs: `{}`,
				schemas.Anthropic:  anthropicMessageReponse,
			})
			callerModel := string(tt.provider) + "/" + tt.model
			callerBody := fmt.Sprintf(`{"model":%q,"caller_field":"kept as written","payload":%q}`, callerModel, strings.Repeat("x", 4096))
			ctx := routeCtx(tt.wire)
			stageLargeRequest(ctx, callerBody, callerModel)
			if tt.guardrail {
				schemas.RequireBodyConversion(ctx, "the redaction guardrail rewrites message text")
			}

			var bifrostErr *schemas.BifrostError
			switch tt.operation {
			case embeddings:
				_, bifrostErr = client.EmbeddingRequest(ctx, &schemas.BifrostEmbeddingRequest{Provider: tt.provider, Model: tt.model})
			case chat:
				_, bifrostErr = client.ChatCompletionRequest(ctx, &schemas.BifrostChatRequest{Provider: tt.provider, Model: tt.model})
			case responses:
				_, bifrostErr = client.ResponsesRequest(ctx, &schemas.BifrostResponsesRequest{Provider: tt.provider, Model: tt.model})
			case speech:
				_, bifrostErr = client.SpeechRequest(ctx, &schemas.BifrostSpeechRequest{Provider: tt.provider, Model: tt.model})
			}

			upstream := upstreams[tt.provider]
			if !tt.wantRaw {
				if bifrostErr == nil {
					t.Fatalf("the request was served; the vendor received %q", upstream.lastBody())
				}
				if bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != http.StatusRequestEntityTooLarge {
					t.Errorf("status = %v, want 413: %s", bifrostErr.StatusCode, bifrostErr.Error.Message)
				}
				if bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerInvalidRequest {
					t.Errorf("error_type = %q, want %q", bifrostErr.ExtraFields.ErrorType, schemas.ErrorTypeCallerInvalidRequest)
				}
				if tt.guardrail && !strings.Contains(bifrostErr.Error.Message, "the redaction guardrail rewrites message text") {
					t.Errorf("the refusal does not give the plugin's reason: %s", bifrostErr.Error.Message)
				}
				if upstream.calls() != 0 {
					t.Errorf("the vendor was called %d times with %q; the refusal must come before any upstream write", upstream.calls(), upstream.lastBody())
				}
				return
			}
			if bifrostErr != nil {
				t.Fatalf("a native request was refused: %s", bifrostErr.Error.Message)
			}
			if upstream.calls() != 1 {
				t.Fatalf("upstream calls = %d, want 1", upstream.calls())
			}
			// The vendor gets the caller's bytes; only the provider prefix leaves the model.
			if want := strings.Replace(callerBody, callerModel, tt.model, 1); upstream.lastBody() != want {
				t.Errorf("upstream body differs from the caller's:\n got: %.200s\nwant: %.200s", upstream.lastBody(), want)
			}
		})
	}
}

// Eligibility is decided per attempt. A staged request refused for a converting primary has
// not been read, so a fallback whose vendor takes the caller's wire still receives it whole,
// when it serves the model the body names. The body goes out unparsed: only the provider
// prefix leaves its model.
func TestStagedLargeRequestFallsBackToAProviderThatTakesItUnchanged(t *testing.T) {
	client, upstreams := largePayloadClient(t, map[schemas.ModelProvider]string{
		schemas.Mistral: openAIChatResponse,
		schemas.OpenAI:  openAIChatResponse,
	})
	callerBody := `{"model":"mistral/gpt-5","messages":[{"role":"user","content":"hello"}]}`
	ctx := routeCtx("openai")
	stageLargeRequest(ctx, callerBody, "mistral/gpt-5")

	_, bifrostErr := client.ChatCompletionRequest(ctx, &schemas.BifrostChatRequest{
		Provider:  schemas.Mistral,
		Model:     "gpt-5",
		Fallbacks: []schemas.Fallback{{Provider: schemas.OpenAI, Model: "gpt-5"}},
	})
	if bifrostErr != nil {
		t.Fatalf("the fallback was not served: %s", bifrostErr.Error.Message)
	}
	if calls := upstreams[schemas.Mistral].calls(); calls != 0 {
		t.Errorf("mistral was called %d times with an unconverted body", calls)
	}
	if calls := upstreams[schemas.OpenAI].calls(); calls != 1 {
		t.Fatalf("openai calls = %d, want 1", calls)
	}
	if got, want := upstreams[schemas.OpenAI].lastBody(), `{"model":"gpt-5","messages":[{"role":"user","content":"hello"}]}`; got != want {
		t.Errorf("openai did not receive the caller's body under the model the attempt serves:\n got: %s\nwant: %s", got, want)
	}
}

// A staged body cannot be rewritten to another model, so a fallback that serves a different
// model than the body names does not forward it: the key and governance checks admitted the
// fallback's model, and the vendor would be asked for the primary's (TXE-7082, security
// review). The attempt is refused like one that would have to convert, and nothing is sent.
func TestStagedLargeRequestIsNotForwardedToAFallbackThatServesAnotherModel(t *testing.T) {
	for _, tt := range []struct {
		name        string
		stagedModel string // as the caller's body names it
		primary     schemas.ModelProvider
		model       string
	}{
		{"a converting primary, a native fallback on another model", "mistral/gpt-5", schemas.Mistral, "gpt-5"},
		{"a native primary that fails, a native fallback on another model", "openai/gpt-5", schemas.OpenAI, "gpt-5"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client, upstreams := largePayloadClient(t, map[schemas.ModelProvider]string{
				schemas.Mistral: openAIChatResponse,
				schemas.OpenAI:  openAIChatResponse,
				schemas.Azure:   openAIChatResponse,
			})
			callerBody := `{"model":"` + tt.stagedModel + `","messages":[{"role":"user","content":"hello"}]}`
			ctx := routeCtx("openai")
			stageLargeRequest(ctx, callerBody, tt.stagedModel)

			// The decision alone: an attempt on gpt-4o-mini with this body staged is not raw.
			decision := routeCtx("openai")
			stageLargeRequest(decision, callerBody, tt.stagedModel)
			refusal := decideLargePayloadForAttempt(decision, schemas.OpenAI, schemas.OpenAI, schemas.ChatCompletionRequest, "gpt-4o-mini", "gpt-4o-mini")
			if refusal == nil || refusal.StatusCode == nil || *refusal.StatusCode != 413 {
				t.Fatalf("an attempt on gpt-4o-mini with a body that names gpt-5: got %+v, want a 413 refusal", refusal)
			}
			if !strings.Contains(refusal.Error.Message, `names model "gpt-5"`) || !strings.Contains(refusal.Error.Message, `serves "gpt-4o-mini"`) {
				t.Errorf("the refusal does not say which models differ: %s", refusal.Error.Message)
			}
			// The same body on the model it names is still raw.
			same := routeCtx("openai")
			stageLargeRequest(same, callerBody, tt.stagedModel)
			if refusal := decideLargePayloadForAttempt(same, schemas.OpenAI, schemas.OpenAI, schemas.ChatCompletionRequest, "gpt-5", "gpt-5"); refusal != nil {
				t.Fatalf("an attempt on the model the body names was refused: %s", refusal.Error.Message)
			}

			if tt.primary != schemas.Mistral {
				return // the native primary is served; the decision above is the case
			}
			_, bifrostErr := client.ChatCompletionRequest(ctx, &schemas.BifrostChatRequest{
				Provider:  tt.primary,
				Model:     tt.model,
				Fallbacks: []schemas.Fallback{{Provider: schemas.OpenAI, Model: "gpt-4o-mini"}},
			})
			if bifrostErr == nil {
				t.Fatalf("the request was served; openai received: %s", upstreams[schemas.OpenAI].lastBody())
			}
			for provider, upstream := range upstreams {
				if calls := upstream.calls(); calls != 0 {
					t.Errorf("%s was called %d times, want 0: %s", provider, calls, upstream.lastBody())
				}
			}
		})
	}
}

// A staged body with no metadata names a model nobody has read. The primary attempt takes it
// as the transport routed it; a fallback attempt does not, because nothing shows the body
// names the fallback's model. A body whose metadata says it names no model (the genai routes
// carry it in the URL) still goes to a fallback.
func TestStagedLargeRequestOfUnknownModelIsNotForwardedToAFallback(t *testing.T) {
	const body = `{"model":"gpt-5","messages":[{"role":"user","content":"hello"}]}`
	stage := func(metadata *schemas.LargePayloadMetadata, fallbackIndex int) *schemas.BifrostContext {
		ctx := routeCtx("openai")
		stageLargeRequest(ctx, body, "")
		ctx.SetValue(schemas.BifrostContextKeyLargePayloadMetadata, metadata)
		ctx.SetValue(schemas.BifrostContextKeyFallbackIndex, fallbackIndex)
		return ctx
	}
	decide := func(ctx *schemas.BifrostContext) *schemas.BifrostError {
		return decideLargePayloadForAttempt(ctx, schemas.OpenAI, schemas.OpenAI, schemas.ChatCompletionRequest, "gpt-4o-mini", "gpt-4o-mini")
	}
	if refusal := decide(stage(nil, 0)); refusal != nil {
		t.Fatalf("the primary attempt was refused: %s", refusal.Error.Message)
	}
	refusal := decide(stage(nil, 1))
	if refusal == nil || refusal.StatusCode == nil || *refusal.StatusCode != 413 {
		t.Fatalf("a fallback attempt with a body of unknown model: got %+v, want a 413 refusal", refusal)
	}
	if !strings.Contains(refusal.Error.Message, "is not known") || !strings.Contains(refusal.Error.Message, `"gpt-4o-mini"`) {
		t.Errorf("the refusal does not say the body's model is unknown: %s", refusal.Error.Message)
	}
	if refusal := decide(stage(&schemas.LargePayloadMetadata{}, 1)); refusal != nil {
		t.Fatalf("a fallback attempt with a body that names no model was refused: %s", refusal.Error.Message)
	}
}

// With neither large-payload mode on, which is every request of a gateway with no hook
// installed, the per-attempt decision does nothing and leaves nothing on the context.
func TestDecideLargePayloadForAttemptIsInertWithoutAMode(t *testing.T) {
	ctx := routeCtx("openai")
	if refusal := decideLargePayloadForAttempt(ctx, schemas.Mistral, schemas.Mistral, schemas.ChatCompletionRequest, "mistral-large-latest", "mistral-large-latest"); refusal != nil {
		t.Fatalf("refused a request with no large-payload mode on: %s", refusal.Error.Message)
	}
	if ctx.Value(schemas.BifrostContextKeyLargePayloadEligibility) != nil {
		t.Error("a decision was stamped with no large-payload mode on")
	}
}

func BenchmarkDecideLargePayloadForAttempt(b *testing.B) {
	b.Run("no large-payload mode", func(b *testing.B) {
		ctx := routeCtx("openai")
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = decideLargePayloadForAttempt(ctx, schemas.OpenAI, schemas.OpenAI, schemas.ChatCompletionRequest, "gpt-5", "gpt-5")
		}
	})
	b.Run("response threshold set", func(b *testing.B) {
		ctx := routeCtx("openai")
		ctx.SetValue(schemas.BifrostContextKeyLargeResponseThreshold, int64(10<<20))
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = decideLargePayloadForAttempt(ctx, schemas.OpenAI, schemas.OpenAI, schemas.ChatCompletionRequest, "gpt-5", "gpt-5")
		}
	})
}

// speechFieldSample is one unified speech field the speech route leaves among the extra
// params (schemas.UnifiedSpeechFieldsKeptAsExtraParams): how a request sets the typed field,
// and the copy the route leaves, as a JSON body decodes it.
type speechFieldSample struct {
	set  func(params *schemas.SpeechParameters)
	copy interface{}
}

var speechFieldSamples = map[string]speechFieldSample{
	"language_code": {
		set:  func(p *schemas.SpeechParameters) { p.LanguageCode = schemas.Ptr("en-GB") },
		copy: "en-GB",
	},
	"pronunciation_dictionary_locators": {
		set: func(p *schemas.SpeechParameters) {
			p.PronunciationDictionaryLocators = []schemas.SpeechPronunciationDictionaryLocator{{PronunciationDictionaryID: "dict-1", VersionID: schemas.Ptr("v1")}}
		},
		copy: []interface{}{map[string]interface{}{"pronunciation_dictionary_id": "dict-1", "version_id": "v1"}},
	},
	"enable_logging": {
		set:  func(p *schemas.SpeechParameters) { p.EnableLogging = schemas.Ptr(false) },
		copy: false,
	},
	"optimize_streaming_latency": {
		set:  func(p *schemas.SpeechParameters) { p.OptimizeStreamingLatency = schemas.Ptr(true) },
		copy: true,
	},
	"with_timestamps": {
		set:  func(p *schemas.SpeechParameters) { p.WithTimestamps = schemas.Ptr(true) },
		copy: true,
	},
	"max_output_tokens": {
		set:  func(p *schemas.SpeechParameters) { p.MaxOutputTokens = schemas.Ptr(321) },
		copy: float64(321),
	},
}

// speechFieldsMappedBy is, per provider, the unified speech fields of
// schemas.UnifiedSpeechFieldsKeptAsExtraParams its converter delivers: setting the field
// changes what the provider sends. The test below finds this out from the wire and fails
// when it differs from this table, so the table is a record of the behaviour, not its
// source. A provider absent from it delivers none of them on any speech operation, which
// includes every provider that does not serve speech.
var speechFieldsMappedBy = map[schemas.ModelProvider][]string{
	// The OpenAI-shaped body carries max_output_tokens under the unified name.
	schemas.OpenAI:     {"max_output_tokens"},
	schemas.Azure:      {"max_output_tokens"},
	schemas.Groq:       {"max_output_tokens"},
	schemas.OpenRouter: {"max_output_tokens"},
	// generationConfig.maxOutputTokens; Vertex sends the Gemini converter's body.
	schemas.Gemini: {"max_output_tokens"},
	schemas.Vertex: {"max_output_tokens"},
	// language and with_timestamps of /v1/tts.
	schemas.XAI: {"language_code", "with_timestamps"},
	// input.language_type.
	schemas.DashScope: {"language_code"},
	// Body fields, query parameters and the with-timestamps endpoint.
	schemas.Elevenlabs: {"enable_logging", "language_code", "optimize_streaming_latency", "pronunciation_dictionary_locators", "with_timestamps"},
	// target_language_code.
	schemas.Sarvam: {"language_code"},
	// voice.languageCode.
	schemas.GoogleCloudTTS: {"language_code"},
	// The xml:lang of the SSML document, which is the whole body: no extra param is merged.
	schemas.AzureSpeech: {"language_code"},
}

// The speech route parses some unified fields into the typed request and also leaves them
// among the extra params under their unified names (TXE-7077). A provider that maps the typed
// field to the vendor's own field must not then forward the copy: under
// x-bf-passthrough-extra-params the vendor would get the field twice, once under a name it
// does not have.
//
// For every standard provider, every speech operation and every such field the test sends
// three requests: without the field, with the typed field, and with the typed field plus the
// route's copy. When the typed field changes what is sent, the provider maps it, and the copy
// must then change nothing. A new provider is covered without being added anywhere.
func TestSpeechProvidersNeverForwardTheCopyOfAMappedUnifiedField(t *testing.T) {
	upstream := newGuardUpstream(t)
	client := &Bifrost{logger: NewNoOpLogger()}

	fields := slices.Clone(schemas.UnifiedSpeechFieldsKeptAsExtraParams)
	sort.Strings(fields)
	for _, field := range fields {
		if _, ok := speechFieldSamples[field]; !ok {
			t.Fatalf("schemas.UnifiedSpeechFieldsKeptAsExtraParams lists %q, which has no sample in speechFieldSamples", field)
		}
	}

	type speechOperation struct {
		name string
		run  func(ctx *schemas.BifrostContext, provider schemas.Provider, key schemas.Key, req *schemas.BifrostSpeechRequest) *schemas.BifrostError
	}
	operations := []speechOperation{
		{"speech", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, req *schemas.BifrostSpeechRequest) *schemas.BifrostError {
			_, err := pr.Speech(ctx, key, req)
			return err
		}},
		{"speech stream", func(ctx *schemas.BifrostContext, pr schemas.Provider, key schemas.Key, req *schemas.BifrostSpeechRequest) *schemas.BifrostError {
			return guardDrain(pr.SpeechStream(ctx, guardPostHook, nil, key, req))
		}},
	}

	for _, providerKey := range schemas.StandardProviders {
		t.Run(string(providerKey), func(t *testing.T) {
			config := &schemas.ProviderConfig{
				NetworkConfig: schemas.NetworkConfig{BaseURL: "http://" + guardUpstreamHost, DefaultRequestTimeoutInSeconds: 10},
				ProxyConfig: &schemas.ProxyConfig{
					Type: schemas.HTTPProxy, URL: schemas.NewSecretVar(upstream.proxyURL), CACertPEM: schemas.NewSecretVar(upstream.caPEM),
				},
			}
			provider, err := client.createBaseProvider(providerKey, config)
			if err != nil {
				t.Fatalf("construct %s: %v", providerKey, err)
			}
			key := guardKey(providerKey)

			// send returns what reached the upstream, one line per request, or "" when the
			// provider refused the request or does not serve the operation.
			send := func(op speechOperation, typed []string, copies []string) string {
				upstream.take()
				params := &schemas.SpeechParameters{VoiceConfig: &schemas.SpeechVoiceInput{Voice: schemas.Ptr(guardSpeechVoice(providerKey, guardModel(providerKey)))}}
				for _, field := range typed {
					speechFieldSamples[field].set(params)
				}
				if len(copies) > 0 {
					params.ExtraParams = map[string]interface{}{}
					for _, field := range copies {
						params.ExtraParams[field] = speechFieldSamples[field].copy
					}
				}
				req := &schemas.BifrostSpeechRequest{
					Provider: providerKey,
					Model:    guardModel(providerKey),
					Input:    &schemas.SpeechInput{Input: "say this"},
					Params:   params,
				}
				ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
				ctx.SetValue(schemas.BifrostContextKeyPassthroughExtraParams, true)
				func() {
					// The upstream's answer is no provider's response shape, and a few providers
					// do not survive that. What they sent is already recorded.
					defer func() { _ = recover() }()
					_ = op.run(ctx, provider, key, req)
				}()
				var sent bytes.Buffer
				for _, request := range upstream.take() {
					fmt.Fprintf(&sent, "%s\n%s\n", request.target, request.body)
				}
				return sent.String()
			}

			mapped := map[string]bool{}
			for _, op := range operations {
				without := send(op, nil, nil)
				if without == "" {
					continue // the operation is not served
				}
				for _, field := range fields {
					typed := send(op, []string{field}, nil)
					if typed == "" || typed == without {
						// Refused (contract C4), or not delivered: the copy is then the only
						// way the field travels, and it is left alone.
						continue
					}
					mapped[field] = true
					both := send(op, []string{field}, []string{field})
					if both != typed {
						t.Errorf("%s: %s is mapped by the provider, and the route's copy among the extra params still changed the request\nwith the typed field:\n%swith the typed field and the copy:\n%s", op.name, field, typed, both)
					}
				}
			}

			got := make([]string, 0, len(mapped))
			for field := range mapped {
				got = append(got, field)
			}
			sort.Strings(got)
			want := slices.Clone(speechFieldsMappedBy[providerKey])
			sort.Strings(want)
			if !slices.Equal(got, want) {
				t.Errorf("the provider delivers unified speech fields [%s]; speechFieldsMappedBy records [%s]: update the table", strings.Join(got, ", "), strings.Join(want, ", "))
			}
		})
	}
}

// resourceOverrideIDs are the resource ids every probe sends, in placeholder order: a call
// that names one resource sends the first, one that names a file inside a container sends
// both. They need no escaping, so the override path that reaches the wire carries them
// verbatim.
var resourceOverrideIDs = []string{"rid-7", "rid-8"}

// resourceOverrideCall sends one call that names a resource by id, ids in the order of its
// request type's placeholders in providerUtils.ResourcePathPlaceholders.
type resourceOverrideCall func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, base schemas.ModelProvider, ids []string) *schemas.BifrostError

// resourceOverrideLifecycle returns p's stored-response calls, or the unsupported-operation
// error a base without them gives, which the test reads as a call the base does not serve.
func resourceOverrideLifecycle(p schemas.Provider) (schemas.ResponsesLifecycleProvider, *schemas.BifrostError) {
	if lifecycle, ok := p.(schemas.ResponsesLifecycleProvider); ok {
		return lifecycle, nil
	}
	code := "unsupported_operation"
	return nil, &schemas.BifrostError{Error: &schemas.ErrorField{Code: &code, Message: "stored-response calls are not supported"}}
}

// resourceOverrideCalls sends, for each request type listed in
// providerUtils.ResourcePathPlaceholders, the call that names a resource by id. A request
// type added to the table without a call here fails TestCustomProviderResourcePathOverrides.
var resourceOverrideCalls = map[schemas.RequestType]resourceOverrideCall{
	schemas.BatchRetrieveRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, base schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.BatchRetrieve(ctx, keys, &schemas.BifrostBatchRetrieveRequest{Provider: base, BatchID: ids[0]})
		return err
	},
	schemas.BatchCancelRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, base schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.BatchCancel(ctx, keys, &schemas.BifrostBatchCancelRequest{Provider: base, BatchID: ids[0]})
		return err
	},
	schemas.BatchResultsRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, base schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.BatchResults(ctx, keys, &schemas.BifrostBatchResultsRequest{Provider: base, BatchID: ids[0]})
		return err
	},
	schemas.FileRetrieveRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, base schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.FileRetrieve(ctx, keys, &schemas.BifrostFileRetrieveRequest{Provider: base, FileID: ids[0]})
		return err
	},
	schemas.FileDeleteRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, base schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.FileDelete(ctx, keys, &schemas.BifrostFileDeleteRequest{Provider: base, FileID: ids[0]})
		return err
	},
	schemas.FileContentRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, base schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.FileContent(ctx, keys, &schemas.BifrostFileContentRequest{Provider: base, FileID: ids[0]})
		return err
	},
	schemas.ModelRetrieveRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, _ schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.ModelRetrieve(ctx, keys[0], &schemas.BifrostModelRetrieveRequest{Model: ids[0]})
		return err
	},
	schemas.VideoRetrieveRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, _ schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.VideoRetrieve(ctx, keys[0], &schemas.BifrostVideoRetrieveRequest{ID: ids[0]})
		return err
	},
	schemas.VideoDownloadRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, _ schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.VideoDownload(ctx, keys[0], &schemas.BifrostVideoDownloadRequest{ID: ids[0]})
		return err
	},
	schemas.VideoDeleteRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, _ schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.VideoDelete(ctx, keys[0], &schemas.BifrostVideoDeleteRequest{ID: ids[0]})
		return err
	},
	schemas.VideoRemixRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, _ schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.VideoRemix(ctx, keys[0], &schemas.BifrostVideoRemixRequest{ID: ids[0], Input: &schemas.VideoGenerationInput{Prompt: "again"}})
		return err
	},
	schemas.ContainerRetrieveRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, _ schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.ContainerRetrieve(ctx, keys, &schemas.BifrostContainerRetrieveRequest{ContainerID: ids[0]})
		return err
	},
	schemas.ContainerDeleteRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, _ schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.ContainerDelete(ctx, keys, &schemas.BifrostContainerDeleteRequest{ContainerID: ids[0]})
		return err
	},
	schemas.ContainerFileCreateRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, _ schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.ContainerFileCreate(ctx, keys[0], &schemas.BifrostContainerFileCreateRequest{ContainerID: ids[0], File: []byte("bytes")})
		return err
	},
	schemas.ContainerFileListRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, _ schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.ContainerFileList(ctx, keys, &schemas.BifrostContainerFileListRequest{ContainerID: ids[0]})
		return err
	},
	schemas.ContainerFileRetrieveRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, _ schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.ContainerFileRetrieve(ctx, keys, &schemas.BifrostContainerFileRetrieveRequest{ContainerID: ids[0], FileID: ids[1]})
		return err
	},
	schemas.ContainerFileContentRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, _ schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.ContainerFileContent(ctx, keys, &schemas.BifrostContainerFileContentRequest{ContainerID: ids[0], FileID: ids[1]})
		return err
	},
	schemas.ContainerFileDeleteRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, _ schemas.ModelProvider, ids []string) *schemas.BifrostError {
		_, err := p.ContainerFileDelete(ctx, keys, &schemas.BifrostContainerFileDeleteRequest{ContainerID: ids[0], FileID: ids[1]})
		return err
	},
	schemas.ResponsesRetrieveRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, _ schemas.ModelProvider, ids []string) *schemas.BifrostError {
		lifecycle, err := resourceOverrideLifecycle(p)
		if err != nil {
			return err
		}
		_, err = lifecycle.ResponsesRetrieve(ctx, keys[0], &schemas.BifrostResponsesRetrieveRequest{ResponseID: ids[0]})
		return err
	},
	schemas.ResponsesRetrieveStreamRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, _ schemas.ModelProvider, ids []string) *schemas.BifrostError {
		lifecycle, err := resourceOverrideLifecycle(p)
		if err != nil {
			return err
		}
		runner := func(_ *schemas.BifrostContext, result *schemas.BifrostResponse, err *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError) {
			return result, err
		}
		stream, err := lifecycle.ResponsesRetrieveStream(ctx, runner, func(context.Context) {}, keys[0], &schemas.BifrostResponsesRetrieveRequest{ResponseID: ids[0]})
		if stream != nil {
			deadline := time.After(5 * time.Second)
			for open := true; open; {
				select {
				case _, open = <-stream:
				case <-deadline:
					open = false
				}
			}
		}
		return err
	},
	schemas.ResponsesDeleteRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, _ schemas.ModelProvider, ids []string) *schemas.BifrostError {
		lifecycle, err := resourceOverrideLifecycle(p)
		if err != nil {
			return err
		}
		_, err = lifecycle.ResponsesDelete(ctx, keys[0], &schemas.BifrostResponsesDeleteRequest{ResponseID: ids[0]})
		return err
	},
	schemas.ResponsesCancelRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, _ schemas.ModelProvider, ids []string) *schemas.BifrostError {
		lifecycle, err := resourceOverrideLifecycle(p)
		if err != nil {
			return err
		}
		_, err = lifecycle.ResponsesCancel(ctx, keys[0], &schemas.BifrostResponsesCancelRequest{ResponseID: ids[0]})
		return err
	},
	schemas.ResponsesInputItemsRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, _ schemas.ModelProvider, ids []string) *schemas.BifrostError {
		lifecycle, err := resourceOverrideLifecycle(p)
		if err != nil {
			return err
		}
		_, err = lifecycle.ResponsesInputItems(ctx, keys[0], &schemas.BifrostResponsesInputItemsRequest{ResponseID: ids[0]})
		return err
	},
}

// resourceOverrideGaps are the calls a base serves without honouring their override: it
// sends the vendor's own path, or the override with the placeholder still in it. Each entry
// names the ticket that fixes it, and the test fails on a stale entry. There are none since
// TXE-7096: every call a base serves is either templated
// (providerUtils.ResourcePathOverrideBases) or refused when the provider is written, with
// the reason (providerUtils.ResourcePathOverrideRefusedBases: bedrock's batch and file calls,
// gemini's and kling's video queries). A new entry needs a ticket that brings it to one of
// the two.
var resourceOverrideGaps = map[schemas.ModelProvider]map[schemas.RequestType]string{}

// resourceOverridePath is the override every probe configures for requestType (given its
// placeholders), and the path the call must reach (given its ids, each in its placeholder's
// place).
func resourceOverridePath(requestType schemas.RequestType, segments []string) string {
	return "/ovr/" + string(requestType) + "/" + strings.Join(segments, "/") + "/tail"
}

// TestCustomProviderResourcePathOverrides runs every call that names a resource by id
// (providerUtils.ResourcePathPlaceholders) on a custom provider of every base type, with a
// request_path_overrides template for each, and records what reaches the wire (TXE-7084).
// A call a base serves must reach the override's path with the id in place, unless it is a
// recorded gap (resourceOverrideGaps). A base that honours any such override must be in
// providerUtils.ResourcePathOverrideBases, so its overrides are checked when the provider is
// written, and a base listed there may have no gap. A base that cannot template them is in
// providerUtils.ResourcePathOverrideRefusedBases with its reason: a provider on it is never
// written with such an override, and here it must send nothing to an override's path and
// carry no gap. A new base, or a new request type in the table, that ignores an override or
// loses the id fails here.
func TestCustomProviderResourcePathOverrides(t *testing.T) {
	upstream := newGuardUpstream(t)
	client := &Bifrost{logger: NewNoOpLogger()}

	requestTypes := make([]schemas.RequestType, 0, len(providerUtils.ResourcePathPlaceholders))
	for requestType := range providerUtils.ResourcePathPlaceholders {
		requestTypes = append(requestTypes, requestType)
	}
	slices.Sort(requestTypes)
	overrides := make(map[schemas.RequestType]string, len(requestTypes))
	for _, requestType := range requestTypes {
		if _, ok := resourceOverrideCalls[requestType]; !ok {
			t.Fatalf("%s is in ResourcePathPlaceholders but resourceOverrideCalls has no call for it", requestType)
		}
		overrides[requestType] = resourceOverridePath(requestType, providerUtils.ResourcePathPlaceholders[requestType])
	}

	for _, base := range schemas.SupportedBaseProviders {
		t.Run(string(base), func(t *testing.T) {
			name := schemas.ModelProvider("custom-" + string(base))
			config := &schemas.ProviderConfig{
				NetworkConfig: schemas.NetworkConfig{BaseURL: "http://" + guardUpstreamHost, DefaultRequestTimeoutInSeconds: 10},
				ProxyConfig: &schemas.ProxyConfig{
					Type: schemas.HTTPProxy, URL: schemas.NewSecretVar(upstream.proxyURL), CACertPEM: schemas.NewSecretVar(upstream.caPEM),
				},
				CustomProviderConfig: &schemas.CustomProviderConfig{CustomProviderKey: string(name), BaseProviderType: base, RequestPathOverrides: overrides},
			}
			provider, err := client.createBaseProvider(name, config)
			if err != nil {
				t.Fatalf("construct: %v", err)
			}
			keys := []schemas.Key{guardKey(base)}
			templatesAny := len(providerUtils.ResourcePathOverrideBases[base]) > 0
			refusals := providerUtils.ResourcePathOverrideRefusedBases[base]
			refused := len(refusals) > 0
			// Core picks the keys of a batch or file call by the provider's own key. A custom
			// provider that reported its base's name there would be served with the base
			// provider's keys, or with none, and never reach its override (replicate,
			// modelark and volcengine did before TXE-7085).
			if got := provider.GetProviderKey(); (templatesAny || refused) && got != name {
				t.Errorf("a custom provider on the %s base reports the provider key %q, want its own name %q", base, got, name)
			}
			for requestType, refusal := range refusals {
				if _, listed := providerUtils.ResourcePathPlaceholders[requestType]; !listed {
					t.Errorf("%s refuses %s overrides, which is not a request type of ResourcePathPlaceholders", base, requestType)
				}
				if ticket, gap := resourceOverrideGaps[base][requestType]; gap || providerUtils.TemplatesResourcePath(base, requestType) {
					t.Errorf("%s refuses %s overrides when written (%s), so the pair may be neither in ResourcePathOverrideBases nor carry a gap (%s)", base, requestType, refusal, ticket)
				}
				if err := providerUtils.ResourcePathOverrideRefusal(base, requestType, overrides[requestType]); err == nil || !strings.Contains(err.Error(), refusal) {
					t.Errorf("%s %s: the refusal on write must name the reason %q, got %v", base, requestType, refusal, err)
				}
			}
			for _, requestType := range requestTypes {
				listed := providerUtils.TemplatesResourcePath(base, requestType)
				ids := resourceOverrideIDs[:len(providerUtils.ResourcePathPlaceholders[requestType])]
				upstream.take()
				ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
				var bifrostErr *schemas.BifrostError
				func() {
					defer func() { _ = recover() }()
					bifrostErr = resourceOverrideCalls[requestType](ctx, provider, keys, base, ids)
				}()
				requests := upstream.take()
				targets := make([]string, 0, len(requests))
				for _, request := range requests {
					targets = append(targets, request.target)
				}
				code := ""
				if bifrostErr != nil && bifrostErr.Error != nil && bifrostErr.Error.Code != nil {
					code = *bifrostErr.Error.Code
				}
				served := code != "unsupported_operation" || len(targets) > 0
				want := resourceOverridePath(requestType, ids)
				honoured := false
				for _, target := range targets {
					if strings.Contains(target, want) {
						honoured = true
					}
				}
				ticket, gap := resourceOverrideGaps[base][requestType]
				switch {
				case refusals[requestType] != "":
					// The override is refused on write; a provider built past that check
					// still must not follow it.
					if honoured {
						t.Errorf("%s %s reached the override's path, but the base refuses such overrides when written (%s)", base, requestType, refusals[requestType])
					}
				case gap && listed:
					t.Errorf("%s %s is in ResourcePathOverrideBases but carries a gap (%s)", base, requestType, ticket)
				case gap && (honoured || !served):
					t.Errorf("%s %s: the gap entry (%s) is stale: the call now honours the override or is no longer served; remove it", base, requestType, ticket)
				case served && !honoured && !gap:
					t.Errorf("%s %s ignores its request_path_overrides template or loses the id: want a call to %s, sent %s", base, requestType, want, fmt.Sprint(targets))
				case honoured && !listed:
					t.Errorf("%s honours the %s override but the pair is not in providerUtils.ResourcePathOverrideBases, so it is not checked when the provider is written", base, requestType)
				}
			}
		})
	}
}

// videoDeleteProviders are the providers whose video delete reaches the vendor. The test
// below finds this out from the wire and fails when it differs, so the table is a record,
// not the source: a provider that starts or stops deleting has to be looked at.
var videoDeleteProviders = []schemas.ModelProvider{
	schemas.OpenAI, schemas.Azure, schemas.Volcengine, schemas.ModelArk, schemas.BytePlus, schemas.MiniMax, schemas.Runway,
}

// A video delete that the vendor accepted answers the caller's success shape whatever the
// vendor's 2xx carried (TXE-7366). Ark documents its task DELETE as 200 with an empty object
// (docs.volcengine.com/docs/82379/1521720: "成功时 HTTP 状态码为 200，返回结构中 Result 为空对象
// {}"), a stand-in may send no body at all, and Runway documents 204. VolcEngine's delete went
// through the OpenAI handler, which wanted 200 and a JSON body naming the video: no body was a
// 500 and {} was deleted:false with no id.
//
// For every standard provider and each such answer the test sends a delete through a local
// upstream that answers the DELETE with it (anything else, such as a token exchange, gets the
// usual JSON). A provider that sent a DELETE must answer deleted:true, object video.deleted
// and the id the caller asked to delete.
func TestEveryVideoDeleteAcceptsAnEmptySuccessBody(t *testing.T) {
	upstream := newGuardUpstream(t)
	client := &Bifrost{logger: NewNoOpLogger()}
	const videoID = "video_guard_7366"

	answers := []struct {
		name   string
		status int
		body   string
	}{
		{"200 without a body", http.StatusOK, ""},
		{"200 with an empty object", http.StatusOK, "{}"},
		{"204", http.StatusNoContent, ""},
	}

	deleting := map[schemas.ModelProvider]bool{}
	for _, providerKey := range schemas.StandardProviders {
		t.Run(string(providerKey), func(t *testing.T) {
			config := &schemas.ProviderConfig{
				NetworkConfig: schemas.NetworkConfig{BaseURL: "http://" + guardUpstreamHost, DefaultRequestTimeoutInSeconds: 10},
				ProxyConfig: &schemas.ProxyConfig{
					Type: schemas.HTTPProxy, URL: schemas.NewSecretVar(upstream.proxyURL), CACertPEM: schemas.NewSecretVar(upstream.caPEM),
				},
			}
			provider, err := client.createBaseProvider(providerKey, config)
			if err != nil {
				t.Fatalf("construct %s: %v", providerKey, err)
			}
			key := guardKey(providerKey)

			for _, answer := range answers {
				upstream.take()
				upstream.mu.Lock()
				upstream.respondTo = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
					if r.Method != http.MethodDelete {
						return false
					}
					if answer.body != "" {
						w.Header().Set("Content-Type", "application/json")
					}
					w.WriteHeader(answer.status)
					_, _ = w.Write([]byte(answer.body))
					return true
				}
				upstream.mu.Unlock()

				ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
				var resp *schemas.BifrostVideoDeleteResponse
				var bifrostErr *schemas.BifrostError
				func() {
					defer func() { _ = recover() }()
					resp, bifrostErr = provider.VideoDelete(ctx, key, &schemas.BifrostVideoDeleteRequest{
						Provider: providerKey, ID: providerUtils.AddVideoIDProviderSuffix(videoID, providerKey),
					})
				}()

				sentDelete := false
				for _, request := range upstream.take() {
					if strings.HasPrefix(request.target, http.MethodDelete+" ") {
						sentDelete = true
					}
				}
				if !sentDelete {
					continue
				}
				deleting[providerKey] = true
				switch {
				case bifrostErr != nil:
					msg := ""
					if bifrostErr.Error != nil {
						msg = bifrostErr.Error.Message
					}
					t.Errorf("%s: the vendor accepted the delete, but the caller got an error: %s", answer.name, msg)
				case resp == nil:
					t.Errorf("%s: the vendor accepted the delete, but the caller got no response", answer.name)
				case !resp.Deleted || resp.Object != "video.deleted" || providerUtils.StripVideoIDProviderSuffix(resp.ID, providerKey) != videoID:
					t.Errorf("%s: answered id %q, object %q, deleted %v; want id %q, object video.deleted, deleted true", answer.name, resp.ID, resp.Object, resp.Deleted, videoID)
				}
			}
		})
	}
	upstream.mu.Lock()
	upstream.respondTo = nil
	upstream.mu.Unlock()

	want := map[schemas.ModelProvider]bool{}
	for _, p := range videoDeleteProviders {
		want[p] = true
	}
	for _, p := range schemas.StandardProviders {
		if deleting[p] != want[p] {
			t.Errorf("%s sends a video delete to the vendor: %v; videoDeleteProviders says %v: update the table", p, deleting[p], want[p])
		}
	}
}

// allowedRequestsGateCalls are the calls TestCustomProviderAllowedRequestsGateEveryCall sends
// besides resourceOverrideCalls: one of each kind a custom provider is commonly enabled for.
var allowedRequestsGateCalls = map[schemas.RequestType]resourceOverrideCall{
	schemas.ChatCompletionRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, base schemas.ModelProvider, _ []string) *schemas.BifrostError {
		text := "hi"
		_, err := p.ChatCompletion(ctx, keys[0], &schemas.BifrostChatRequest{Provider: base, Model: "m", Input: []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: &text}}}})
		return err
	},
	schemas.ResponsesRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, base schemas.ModelProvider, _ []string) *schemas.BifrostError {
		text := "hi"
		role := schemas.ResponsesInputMessageRoleUser
		_, err := p.Responses(ctx, keys[0], &schemas.BifrostResponsesRequest{Provider: base, Model: "m", Input: []schemas.ResponsesMessage{{Role: &role, Content: &schemas.ResponsesMessageContent{ContentStr: &text}}}})
		return err
	},
	schemas.EmbeddingRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, base schemas.ModelProvider, _ []string) *schemas.BifrostError {
		text := "hi"
		_, err := p.Embedding(ctx, keys[0], &schemas.BifrostEmbeddingRequest{Provider: base, Model: "m", Input: []schemas.EmbeddingInputItem{{Content: schemas.EmbeddingContent{{Type: schemas.EmbeddingContentPartTypeText, Text: &text}}}}})
		return err
	},
	schemas.VideoGenerationRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, base schemas.ModelProvider, _ []string) *schemas.BifrostError {
		_, err := p.VideoGeneration(ctx, keys[0], &schemas.BifrostVideoGenerationRequest{Provider: base, Model: "owner/m", Input: &schemas.VideoGenerationInput{Prompt: "p"}, Params: &schemas.VideoGenerationParameters{Seconds: schemas.Ptr("4")}})
		return err
	},
	schemas.FileUploadRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, base schemas.ModelProvider, _ []string) *schemas.BifrostError {
		_, err := p.FileUpload(ctx, keys[0], &schemas.BifrostFileUploadRequest{Provider: base, File: []byte(`{"a":1}`), Filename: "a.jsonl", Purpose: "batch"})
		return err
	},
	schemas.FileListRequest: func(ctx *schemas.BifrostContext, p schemas.Provider, keys []schemas.Key, base schemas.ModelProvider, _ []string) *schemas.BifrostError {
		_, err := p.FileList(ctx, keys, &schemas.BifrostFileListRequest{Provider: base})
		return err
	},
}

// allowedRequestsGateGaps are the (base, request type) pairs that still reach the upstream with
// the request type disabled, each with the ticket that closes it. The test fails on a stale
// entry. TXE-7370 closed the last ones; core also checks every request type before dispatch
// (allowedrequests.go), so this list holds only a gap found later, with its ticket.
var allowedRequestsGateGaps = map[schemas.ModelProvider]map[schemas.RequestType]string{}

// TestCustomProviderAllowedRequestsGateEveryCall builds a custom provider of every base with
// nothing in allowed_requests and sends every listed call. None may reach the upstream: a custom
// provider is served with its own keys, so its allowed_requests is the operator's
// least-privilege control (TXE-7085; the volcengine and modelark bases, and replicate's file
// calls, did not check it). A pair that still leaks is a recorded gap (allowedRequestsGateGaps).
func TestCustomProviderAllowedRequestsGateEveryCall(t *testing.T) {
	upstream := newGuardUpstream(t)
	client := &Bifrost{logger: NewNoOpLogger()}
	calls := make(map[schemas.RequestType]resourceOverrideCall, len(resourceOverrideCalls)+len(allowedRequestsGateCalls))
	for requestType, call := range resourceOverrideCalls {
		calls[requestType] = call
	}
	for requestType, call := range allowedRequestsGateCalls {
		calls[requestType] = call
	}
	requestTypes := make([]schemas.RequestType, 0, len(calls))
	for requestType := range calls {
		requestTypes = append(requestTypes, requestType)
	}
	slices.Sort(requestTypes)

	for _, base := range schemas.SupportedBaseProviders {
		t.Run(string(base), func(t *testing.T) {
			name := schemas.ModelProvider("gated-" + string(base))
			config := &schemas.ProviderConfig{
				NetworkConfig: schemas.NetworkConfig{BaseURL: "http://" + guardUpstreamHost, DefaultRequestTimeoutInSeconds: 10},
				ProxyConfig: &schemas.ProxyConfig{
					Type: schemas.HTTPProxy, URL: schemas.NewSecretVar(upstream.proxyURL), CACertPEM: schemas.NewSecretVar(upstream.caPEM),
				},
				CustomProviderConfig: &schemas.CustomProviderConfig{CustomProviderKey: string(name), BaseProviderType: base, AllowedRequests: &schemas.AllowedRequests{}},
			}
			provider, err := client.createBaseProvider(name, config)
			if err != nil {
				t.Fatalf("construct: %v", err)
			}
			keys := []schemas.Key{guardKey(base)}
			for _, requestType := range requestTypes {
				ids := resourceOverrideIDs
				if placeholders, ok := providerUtils.ResourcePathPlaceholders[requestType]; ok {
					ids = resourceOverrideIDs[:len(placeholders)]
				}
				upstream.take()
				ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
				func() {
					defer func() { _ = recover() }()
					_ = calls[requestType](ctx, provider, keys, base, ids)
				}()
				leaked := len(upstream.take()) > 0
				ticket, gap := allowedRequestsGateGaps[base][requestType]
				switch {
				case leaked && !gap:
					t.Errorf("%s %s reached the upstream with %s disabled in allowed_requests", base, requestType, requestType)
				case gap && !leaked:
					t.Errorf("%s %s: the gap entry (%s) is stale: the call is gated now; remove it", base, requestType, ticket)
				}
			}
		})
	}
}

// speechStreamProviders are the providers whose SpeechStream reaches the vendor. The sweep
// below fails when that set changes, so a new speech-stream provider is held to the
// cancelled-stream billing rule from its first commit (TXE-7072).
var speechStreamProviders = []schemas.ModelProvider{ // sorted
	schemas.Azure, schemas.AzureSpeech, schemas.Elevenlabs, schemas.Gemini, schemas.Minimax,
	schemas.OpenAI, schemas.Sarvam, schemas.Vertex,
}

// TestEverySpeechStreamBillsItsInputWhenCancelled dispatches a speech stream to every
// standard provider through core, the vendor answers 200 and then stalls, and the caller
// cancels. The error the post-hooks receive must carry the input's characters on
// BilledUsage.SpeechInputChars: the vendor has accepted the synthesis and may bill it, and
// without the count governance and logging price the request at zero (TXE-7072).
func TestEverySpeechStreamBillsItsInputWhenCancelled(t *testing.T) {
	upstream := newGuardUpstream(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	upstream.respondTo = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if strings.Contains(r.URL.Path, "token") {
			return false // an OAuth exchange gets the default answer
		}
		// Every shape a speech stream reads: SSE frames and raw audio both wait here.
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
		return true
	}
	client := &Bifrost{logger: NewNoOpLogger()}
	const input = "héllo wörld, say this" // code points, not bytes
	wantChars := utf8.RuneCountInString(input)

	var served []schemas.ModelProvider
	for _, providerKey := range schemas.StandardProviders {
		t.Run(string(providerKey), func(t *testing.T) {
			config := &schemas.ProviderConfig{
				NetworkConfig: schemas.NetworkConfig{BaseURL: "http://" + guardUpstreamHost, DefaultRequestTimeoutInSeconds: 10},
				ProxyConfig: &schemas.ProxyConfig{
					Type: schemas.HTTPProxy, URL: schemas.NewSecretVar(upstream.proxyURL), CACertPEM: schemas.NewSecretVar(upstream.caPEM),
				},
			}
			provider, err := client.createBaseProvider(providerKey, config)
			if err != nil {
				t.Fatalf("construct %s: %v", providerKey, err)
			}
			model := guardModel(providerKey)
			req := &schemas.BifrostSpeechRequest{
				Provider: providerKey,
				Model:    model,
				Input:    &schemas.SpeechInput{Input: input},
				Params: &schemas.SpeechParameters{
					VoiceConfig: &schemas.SpeechVoiceInput{Voice: schemas.Ptr(guardSpeechVoice(providerKey, model))},
				},
			}
			ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
			msg := &ChannelMessage{
				BifrostRequest: schemas.BifrostRequest{RequestType: schemas.SpeechStreamRequest, SpeechRequest: req},
				Context:        ctx,
			}
			// The post-hooks are where governance and logging bill, so the test reads what they
			// receive; the stream channel drops chunks once the caller has gone.
			var mu sync.Mutex
			var hooked []*schemas.BifrostError
			recordHook := func(_ *schemas.BifrostContext, result *schemas.BifrostResponse, err *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError) {
				if err != nil {
					mu.Lock()
					hooked = append(hooked, err)
					mu.Unlock()
				}
				return result, err
			}
			var stream chan *schemas.BifrostStreamChunk
			var bifrostErr *schemas.BifrostError
			func() {
				defer func() { _ = recover() }()
				stream, bifrostErr = client.handleProviderStreamRequest(provider, config, msg, guardKey(providerKey), recordHook, nil)
			}()
			if bifrostErr != nil || stream == nil {
				return // the provider does not serve a speech stream
			}
			served = append(served, providerKey)
			time.AfterFunc(testtime.Scale(200*time.Millisecond), ctx.Cancel)
			deadline := time.After(10 * time.Second)
		drain:
			for {
				select {
				case _, ok := <-stream:
					if !ok {
						break drain
					}
				case <-deadline:
					t.Fatalf("the stream did not end within 10s of the caller cancelling")
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if len(hooked) != 1 {
				t.Fatalf("the post-hooks saw %d errors after the caller cancelled, want 1: %+v", len(hooked), hooked)
			}
			billed := hooked[0].ExtraFields.BilledUsage
			if billed == nil || billed.SpeechInputChars != wantChars {
				t.Fatalf("a cancelled speech stream must bill its input: BilledUsage %+v, want SpeechInputChars %d (error: %+v)", billed, wantChars, hooked[0].Error)
			}
		})
	}
	slices.Sort(served)
	if !slices.Equal(served, speechStreamProviders) {
		t.Errorf("speech stream is served by %v; speechStreamProviders records %v: update the list", served, speechStreamProviders)
	}
}

// TestCoreRaisedErrorsDeclareTheirType fails on any error core raises itself that would reach
// a client as error_type "_OTHER" (TXE-7634). ClassifyErrorType answers "_OTHER" only for an
// error with no declared type, no marker, no status and IsBifrostError false, so every
// BifrostError composite literal in this package must set one of ExtraFields.ErrorType,
// Type, StatusCode or IsBifrostError: true (or be a StreamControl sentinel, which is never
// sent), and every call to newBifrostError or newBifrostErrorFromMsg must declare a named
// type other than ErrorTypeOther, or derive one with providerQueueErrorType.
//
// Production answered a request for a provider the gateway lacks with 400 "_OTHER"; 190 of
// the package's 206 literals and all 22 constructor calls could do the same before this.
func TestCoreRaisedErrorsDeclareTheirType(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	literals, calls := 0, 0
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		// A literal handed straight to declareErrorType gets its type there: the constructors'
		// errorType, which the call check below holds every caller to.
		declared := map[ast.Node]bool{}
		ast.Inspect(file, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "declareErrorType" && len(call.Args) > 0 {
					if u, ok := call.Args[0].(*ast.UnaryExpr); ok {
						declared[u.X] = true
					}
				}
			}
			return true
		})
		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CompositeLit:
				if sel, ok := node.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "BifrostError" {
					literals++
					if !declared[node] && !literalDeclaresType(node) {
						t.Errorf("%s: a BifrostError literal sets none of ExtraFields.ErrorType, Type, StatusCode or IsBifrostError: true, so it is sent as error_type _OTHER", fset.Position(node.Pos()))
					}
				}
			case *ast.CallExpr:
				id, ok := node.Fun.(*ast.Ident)
				if !ok || (id.Name != "newBifrostError" && id.Name != "newBifrostErrorFromMsg") {
					return true
				}
				calls++
				if len(node.Args) == 0 || !declaresNamedType(node.Args[0]) {
					t.Errorf("%s: %s must declare a named schemas.ErrorType (not ErrorTypeOther) or providerQueueErrorType(err)", fset.Position(node.Pos()), id.Name)
				}
			}
			return true
		})
	}
	// The scan must have seen the package's errors, or it proves nothing.
	if literals < 150 || calls < 20 {
		t.Fatalf("scanned %d BifrostError literals and %d constructor calls; expected the package's (>=150, >=20)", literals, calls)
	}
}

// TestNilProviderResponseIsBifrostInternal: "received nil response from provider" is raised
// after dispatch, for a valid request, so it is never the caller's (connector P2 on #365): every
// error carrying that message is declared bifrost_internal, in its literal or by wrapping it in
// declareErrorType(..., schemas.ErrorTypeBifrostInternal), never a caller_ type a meter could
// charge.
func TestNilProviderResponseIsBifrostInternal(t *testing.T) {
	const message = `"received nil response from provider"`
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	found := 0
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		var stack []ast.Node
		ast.Inspect(file, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if lit, ok := n.(*ast.BasicLit); ok && lit.Value == message {
				found++
				if !enclosedAsBifrostInternal(stack) {
					t.Errorf("%s: %s is not declared bifrost_internal", fset.Position(lit.Pos()), message)
				}
			}
			stack = append(stack, n)
			return true
		})
	}
	if found < 9 {
		t.Fatalf("found the message %d times; expected the package's 9", found)
	}
}

// enclosedAsBifrostInternal reports whether one of the enclosing nodes declares
// bifrost_internal: a BifrostError literal whose ExtraFields.ErrorType is
// schemas.ErrorTypeBifrostInternal, or a declareErrorType call naming it.
func enclosedAsBifrostInternal(stack []ast.Node) bool {
	isInternal := func(e ast.Expr) bool {
		sel, ok := e.(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "ErrorTypeBifrostInternal"
	}
	for i := len(stack) - 1; i >= 0; i-- {
		switch node := stack[i].(type) {
		case *ast.CallExpr:
			if id, ok := node.Fun.(*ast.Ident); ok && id.Name == "declareErrorType" && len(node.Args) == 2 && isInternal(node.Args[1]) {
				return true
			}
		case *ast.CompositeLit:
			sel, ok := node.Type.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "BifrostError" {
				continue
			}
			for _, elt := range node.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				if k, ok := kv.Key.(*ast.Ident); !ok || k.Name != "ExtraFields" {
					continue
				}
				if extra, ok := kv.Value.(*ast.CompositeLit); ok {
					for _, e := range extra.Elts {
						if ekv, ok := e.(*ast.KeyValueExpr); ok {
							if k, ok := ekv.Key.(*ast.Ident); ok && k.Name == "ErrorType" && isInternal(ekv.Value) {
								return true
							}
						}
					}
				}
			}
		}
	}
	return false
}

// TestRefusalsBeforeDispatchDeclareUpstreamSentFalse: an error core raises itself as caller_
// (but caller_cancelled) or bifrost_dropped, or with only a 4xx status (but 499), is refused
// before any request is written to a vendor, so it declares upstream_sent false and a client
// never charges it as a vendor rejection (TXE-7651). Literals handed to declareErrorType get it
// there (TestDeclaredErrorTypeIsSentAsDeclared).
func TestRefusalsBeforeDispatchDeclareUpstreamSentFalse(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	refusals := 0
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		wrapped := map[ast.Node]bool{}
		ast.Inspect(file, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "declareErrorType" && len(call.Args) > 0 {
					if u, ok := call.Args[0].(*ast.UnaryExpr); ok {
						wrapped[u.X] = true
					}
				}
			}
			return true
		})
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || wrapped[n] {
				return true
			}
			if sel, ok := lit.Type.(*ast.SelectorExpr); !ok || sel.Sel.Name != "BifrostError" {
				return true
			}
			declared, status, marker, sentFalse := "", 0, false, false
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				switch kv.Key.(*ast.Ident).Name {
				case "StatusCode":
					if call, ok := kv.Value.(*ast.CallExpr); ok && len(call.Args) == 1 {
						if b, ok := call.Args[0].(*ast.BasicLit); ok {
							status, _ = strconv.Atoi(b.Value)
						}
					}
				case "Error":
					marker = strings.Contains(types.ExprString(kv.Value), "Type:")
				case "ExtraFields":
					extra, ok := kv.Value.(*ast.CompositeLit)
					if !ok {
						continue
					}
					for _, e := range extra.Elts {
						ekv, ok := e.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						switch ekv.Key.(*ast.Ident).Name {
						case "ErrorType":
							if s, ok := ekv.Value.(*ast.SelectorExpr); ok {
								declared = s.Sel.Name
							}
						case "UpstreamSent":
							sentFalse = types.ExprString(ekv.Value) == "schemas.Ptr(false)"
						}
					}
				}
			}
			refused := (strings.HasPrefix(declared, "ErrorTypeCaller") && declared != "ErrorTypeCallerCancelled") ||
				declared == "ErrorTypeBifrostDropped" ||
				(declared == "" && !marker && status >= 400 && status < 500 && status != 499)
			if !refused {
				return true
			}
			refusals++
			if !sentFalse {
				t.Errorf("%s: a refusal before dispatch (%s, status %d) does not declare UpstreamSent: schemas.Ptr(false)", fset.Position(lit.Pos()), declared, status)
			}
			return true
		})
	}
	if refusals < 150 {
		t.Fatalf("found %d refusals before dispatch; expected the package's (>=150)", refusals)
	}
}

func literalDeclaresType(lit *ast.CompositeLit) bool {
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, _ := kv.Key.(*ast.Ident)
		if key == nil {
			continue
		}
		switch key.Name {
		case "Type", "StatusCode", "StreamControl":
			return true
		case "IsBifrostError":
			if v, ok := kv.Value.(*ast.Ident); ok && v.Name == "true" {
				return true
			}
		case "ExtraFields":
			extra, ok := kv.Value.(*ast.CompositeLit)
			if !ok {
				continue
			}
			for _, e := range extra.Elts {
				if ekv, ok := e.(*ast.KeyValueExpr); ok {
					if k, ok := ekv.Key.(*ast.Ident); ok && k.Name == "ErrorType" && declaresNamedType(ekv.Value) {
						return true
					}
				}
			}
		}
	}
	return false
}

func declaresNamedType(arg ast.Expr) bool {
	switch a := arg.(type) {
	case *ast.SelectorExpr:
		return strings.HasPrefix(a.Sel.Name, "ErrorType") && a.Sel.Name != "ErrorTypeOther"
	case *ast.CallExpr:
		id, ok := a.Fun.(*ast.Ident)
		return ok && id.Name == "providerQueueErrorType"
	}
	return false
}

// TestRequestForAProviderTheGatewayLacks is the request production answered "_OTHER" on
// 2026-11-16: a provider with no config is refused before any vendor call as
// caller_model_not_available, 400, the type a model no key serves gets.
func TestRequestForAProviderTheGatewayLacks(t *testing.T) {
	account := NewMockAccount()
	account.AddProvider(schemas.OpenAI, 1, 10)
	client, err := Init(context.Background(), schemas.BifrostConfig{
		Account: account,
		Logger:  NewDefaultLogger(schemas.LogLevelError),
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer client.Shutdown()

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	text := "ping"
	_, bifrostErr := client.ChatCompletionRequest(ctx, &schemas.BifrostChatRequest{
		Provider: schemas.Mistral,
		Model:    "mistral-small-latest",
		Input:    []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: &text}}},
	})
	if bifrostErr == nil {
		t.Fatal("a provider the account has no config for must be refused")
	}
	if got := bifrostErr.ResolveErrorType(); got != schemas.ErrorTypeCallerModelNotAvailable {
		t.Errorf("error_type %q, want %q (message %q)", got, schemas.ErrorTypeCallerModelNotAvailable, bifrostErr.Error.Message)
	}
	if got := bifrostErr.EffectiveHTTPStatus(); got != http.StatusBadRequest {
		t.Errorf("status %d, want 400", got)
	}
	// Refused before any vendor call: upstream_sent false, on the wire (TXE-7651).
	if s := bifrostErr.ExtraFields.UpstreamSent; s == nil || *s {
		t.Errorf("upstream_sent %v, want false", s)
	}
	if raw, err := json.Marshal(bifrostErr); err != nil || !strings.Contains(string(raw), `"upstream_sent":false`) {
		t.Errorf("serialized error %s (err %v) does not carry upstream_sent false", raw, err)
	}
}

// upstream_sent is call-wide (C6): a primary refused before dispatch (a provider the gateway
// lacks) whose fallback reached its vendor must not report upstream_sent false, whichever error the
// call returns (connector P1 on #366, TXE-7651).
func TestUpstreamSentIsCallWideAcrossFallbacks(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"bad request from the vendor","type":"invalid_request_error"}}`))
	}))
	defer server.Close()

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 10, server.URL)
	account.configs[schemas.OpenAI].NetworkConfig.MaxRetries = 0
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
		{ID: "fallback-key", Value: *schemas.NewSecretVar("sk-fallback"), Models: schemas.WhiteList{"*"}, Weight: 100},
	})
	client, err := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewDefaultLogger(schemas.LogLevelError)})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer client.Shutdown()

	text := "ping"
	_, bifrostErr := client.ChatCompletionRequest(schemas.NewBifrostContext(context.Background(), schemas.NoDeadline), &schemas.BifrostChatRequest{
		Provider:  schemas.Mistral,
		Model:     "mistral-small-latest",
		Input:     []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: &text}}},
		Fallbacks: []schemas.Fallback{{Provider: schemas.OpenAI, Model: "gpt-4o-mini"}},
	})
	if bifrostErr == nil {
		t.Fatal("the fallback's vendor answered 400: the call must fail")
	}
	if hits.Load() == 0 {
		t.Fatal("the fallback never reached its vendor, so this test proves nothing")
	}
	if s := bifrostErr.ExtraFields.UpstreamSent; s != nil && !*s {
		t.Errorf("upstream_sent false although the fallback reached its vendor (error_type %q)", bifrostErr.ExtraFields.ErrorType)
	}
}

// The vendor call's upstream_sent comes from the shared HTTP client (TXE-6746): a provider whose
// endpoint refuses the connection reports false; one whose vendor answered reports true.
func TestVendorCallReportsWhetherTheRequestWasWritten(t *testing.T) {
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refusedURL := "http://" + closed.Addr().String()
	_ = closed.Close()
	answered := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"bad request from the vendor","type":"invalid_request_error"}}`))
	}))
	defer answered.Close()

	for _, c := range []struct {
		name    string
		baseURL string
		want    bool
	}{{"connection refused", refusedURL, false}, {"vendor answered 400", answered.URL, true}} {
		t.Run(c.name, func(t *testing.T) {
			account := NewMockAccount()
			account.AddProviderWithBaseURL(schemas.OpenAI, 1, 10, c.baseURL)
			account.configs[schemas.OpenAI].NetworkConfig.MaxRetries = 0
			account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
				{ID: "k", Value: *schemas.NewSecretVar("sk-test"), Models: schemas.WhiteList{"*"}, Weight: 100},
			})
			client, err := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewDefaultLogger(schemas.LogLevelError)})
			if err != nil {
				t.Fatalf("Init: %v", err)
			}
			defer client.Shutdown()
			text := "ping"
			_, bifrostErr := client.ChatCompletionRequest(schemas.NewBifrostContext(context.Background(), schemas.NoDeadline), &schemas.BifrostChatRequest{
				Provider: schemas.OpenAI,
				Model:    "gpt-4o-mini",
				Input:    []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: &text}}},
			})
			if bifrostErr == nil {
				t.Fatal("the call must fail")
			}
			if s := bifrostErr.ExtraFields.UpstreamSent; s == nil || *s != c.want {
				t.Errorf("upstream_sent %v, want %v (error_type %q, message %q)", s, c.want, bifrostErr.ResolveErrorType(), bifrostErr.Error.Message)
			}
		})
	}
}

// upstream_sent belongs to one call (TXE-6746): a call on a context an earlier call used starts
// with nothing written, and a call on the client's shared default context (a nil ctx) records
// nothing, so it never inherits another call's write.
func TestUpstreamSentIsScopedToOneCall(t *testing.T) {
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"bad request from the vendor","type":"invalid_request_error"}}`))
	}))
	defer vendor.Close()
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refusedURL := "http://" + closed.Addr().String()
	_ = closed.Close()

	account := NewMockAccount()
	for provider, baseURL := range map[schemas.ModelProvider]string{schemas.OpenAI: vendor.URL, schemas.Groq: refusedURL} {
		account.AddProviderWithBaseURL(provider, 1, 10, baseURL)
		account.configs[provider].NetworkConfig.MaxRetries = 0
		account.SetKeysForProvider(provider, []schemas.Key{
			{ID: "k-" + string(provider), Value: *schemas.NewSecretVar("sk-test"), Models: schemas.WhiteList{"*"}, Weight: 100},
		})
	}
	client, err := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewDefaultLogger(schemas.LogLevelError)})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer client.Shutdown()
	text := "ping"
	chat := func(ctx *schemas.BifrostContext, provider schemas.ModelProvider) *bool {
		_, bifrostErr := client.ChatCompletionRequest(ctx, &schemas.BifrostChatRequest{
			Provider: provider,
			Model:    "gpt-4o-mini",
			Input:    []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: &text}}},
		})
		if bifrostErr == nil {
			t.Fatalf("%s: the call must fail", provider)
		}
		return bifrostErr.ExtraFields.UpstreamSent
	}

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	if got := chat(ctx, schemas.OpenAI); got == nil || !*got {
		t.Fatalf("a vendor that answered: upstream_sent %v, want true", got)
	}
	if got := chat(ctx, schemas.Groq); got == nil || *got {
		t.Errorf("the next call on the same context, refused at connect: upstream_sent %v, want false (the earlier call's write is not this call's)", got)
	}

	// Calls with a nil ctx share the client's default context. While one of them is at a vendor
	// (it holds the vendor until the other has finished), another refused at connect must not
	// report the first one's write as its own.
	reached, release := make(chan struct{}), make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(reached)
		<-release
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"bad request from the vendor","type":"invalid_request_error"}}`))
	}))
	defer slow.Close()
	account.mu.Lock()
	account.configs[schemas.OpenAI].NetworkConfig.BaseURL = slow.URL
	account.mu.Unlock()
	if err := client.UpdateProvider(schemas.OpenAI); err != nil {
		t.Fatalf("UpdateProvider: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = client.ChatCompletionRequest(nil, &schemas.BifrostChatRequest{
			Provider: schemas.OpenAI,
			Model:    "gpt-4o-mini",
			Input:    []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: &text}}},
		})
	}()
	<-reached
	got := chat(nil, schemas.Groq)
	close(release)
	<-done
	if got != nil && *got {
		t.Errorf("nil ctx, refused at connect while another nil-ctx call was at a vendor: upstream_sent true, want untold or false")
	}
}

// An MCP agent run is one call (TXE-6746): when turn 1 reached the vendor and turn 2 is refused
// at connect, the error the run returns reports upstream_sent true.
func TestAgentTurnRefusedAfterAVendorTurnReportsSent(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var turns atomic.Int32
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		turns.Add(1)
		// Turn 1 asks for the echo tool, then the vendor goes away: nothing listens for turn 2.
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Connection", "close")
		fmt.Fprint(w, `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"m",`+
			`"choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"call-1","type":"function",`+
			`"function":{"name":"bifrostInternal-echo","arguments":"{\"message\":\"hi\"}"}}]},"finish_reason":"tool_calls"}],`+
			`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
		_ = ln.Close()
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.OpenAI, 1, 1, "http://"+ln.Addr().String())
	account.configs[schemas.OpenAI].NetworkConfig.MaxRetries = 0
	account.SetKeysForProvider(schemas.OpenAI, []schemas.Key{
		{ID: "openai-key", Value: *schemas.NewSecretVar("sk-test"), Models: schemas.WhiteList{"*"}, Weight: 100},
	})
	client := newAgentLoopClient(t, account)

	ctx := schemas.NewBifrostContext(context.Background(), time.Now().Add(30*time.Second))
	defer ctx.Cancel()
	_, bifrostErr := client.ChatCompletionRequest(ctx, &schemas.BifrostChatRequest{
		Provider: schemas.OpenAI,
		Model:    "gpt-4o-mini",
		Input:    []schemas.ChatMessage{{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("echo hi")}}},
	})
	if bifrostErr == nil {
		t.Fatal("turn 2 is refused at connect, so the run must fail")
	}
	if n := turns.Load(); n != 1 {
		t.Fatalf("the vendor answered %d turns, want 1", n)
	}
	if s := bifrostErr.ExtraFields.UpstreamSent; s == nil || !*s {
		t.Errorf("upstream_sent %v, want true: turn 1 reached the vendor (error_type %q, message %q)", s, bifrostErr.ResolveErrorType(), bifrostErr.Error.Message)
	}
}

// TestProviderQueueErrorType: only getProviderQueue's no-config error is the caller's; a
// provider that fails to start is Bifrost's own fault.
func TestProviderQueueErrorType(t *testing.T) {
	if got := providerQueueErrorType(&providerNotConfiguredError{msg: "no config"}); got != schemas.ErrorTypeCallerModelNotAvailable {
		t.Errorf("not configured: %q", got)
	}
	if got := providerQueueErrorType(context.DeadlineExceeded); got != schemas.ErrorTypeBifrostInternal {
		t.Errorf("other error: %q", got)
	}
}

// TXE-7301: no provider walks on to another key after an answer past the response limit
// (client.max_response_body_size_mb). The next key would download the same object again, up to
// the limit, and a later key's error would replace the bifrost_internal refusal the caller is
// owed. Every loop over keys that records a per-key error in lastErr must open with
//
//	if providerUtils.StopKeyWalk(lastErr) {
//		break
//	}
//
// so a loop added later without it fails here, by file and line.
func TestEveryKeyWalkStopsAtAResponseLimitRefusal(t *testing.T) {
	fset := token.NewFileSet()
	checked := 0
	err := filepath.WalkDir("providers", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "utils" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			loop, ok := n.(*ast.RangeStmt)
			if !ok || !rangesOverKeys(loop.X) || !assignsLastErr(loop.Body) {
				return true
			}
			checked++
			if !opensWithStopKeyWalk(loop.Body) {
				t.Errorf("%s: a loop over keys records lastErr but does not open with `if providerUtils.StopKeyWalk(lastErr) { break }`", fset.Position(loop.Pos()))
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("scan providers: %v", err)
	}
	if checked < 50 {
		t.Fatalf("found %d key-walk loops; the scan no longer sees them", checked)
	}
}

func rangesOverKeys(x ast.Expr) bool {
	ident, ok := x.(*ast.Ident)
	return ok && strings.HasSuffix(strings.ToLower(ident.Name), "keys")
}

func assignsLastErr(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if assign, ok := n.(*ast.AssignStmt); ok {
			for _, lhs := range assign.Lhs {
				// Either spelling: six Gemini loops named it lastError and were never checked (TXE-8031).
				if ident, ok := lhs.(*ast.Ident); ok && (ident.Name == "lastErr" || ident.Name == "lastError") {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

func opensWithStopKeyWalk(body *ast.BlockStmt) bool {
	if len(body.List) == 0 {
		return false
	}
	guard, ok := body.List[0].(*ast.IfStmt)
	if !ok || guard.Init != nil || guard.Else != nil || len(guard.Body.List) != 1 {
		return false
	}
	call, ok := guard.Cond.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "StopKeyWalk" {
		return false
	}
	if arg, ok := call.Args[0].(*ast.Ident); !ok || arg.Name != "lastErr" {
		return false
	}
	branch, ok := guard.Body.List[0].(*ast.BranchStmt)
	return ok && branch.Tok == token.BREAK && branch.Label == nil
}

// TXE-8031, TXE-8032: every retrieve and list request type is read under the retrieve limit, and
// no other is. The expectation comes from each constant's Go name (FooRetrieveRequest,
// FooListRequest, ListModelsRequest), while the classification
// (RequestType.ReadUnderRetrieveLimit) reads the wire value (foo_retrieve, foo_list), so a
// retrieve or list type added later whose value is named otherwise fails here until it is read
// under the limit. A streamed retrieve is relayed as it arrives and is not held to it. The mark
// follows the request, not the context: a mark left on a shared context is cleared by the next
// request that is not a retrieve or list.
func TestEveryRetrieveRequestTypeIsReadUnderTheRetrieveLimit(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "schemas/bifrost.go", nil, 0)
	if err != nil {
		t.Fatalf("parse schemas/bifrost.go: %v", err)
	}
	type declared struct {
		name  string
		value schemas.RequestType
	}
	var types []declared
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		if ident, ok := spec.Type.(*ast.Ident); !ok || ident.Name != "RequestType" {
			return true
		}
		for i, value := range spec.Values {
			if lit, ok := value.(*ast.BasicLit); ok && i < len(spec.Names) {
				v, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("unquote %s: %v", lit.Value, err)
				}
				types = append(types, declared{spec.Names[i].Name, schemas.RequestType(v)})
			}
		}
		return true
	})

	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	marked := func() bool {
		v, _ := ctx.Value(schemas.BifrostContextKeyRetrieveRequest).(bool)
		return v
	}
	retrieves := 0
	for _, rt := range types {
		want := (strings.Contains(rt.name, "Retrieve") || strings.Contains(rt.name, "List")) && !strings.Contains(rt.name, "Stream")
		if want {
			retrieves++
		}
		// From a context carrying the opposite mark, so a request that leaves it alone fails too.
		ctx.SetValue(schemas.BifrostContextKeyRetrieveRequest, !want)
		markRetrieve(ctx, rt.value)
		if got := marked(); got != want {
			t.Errorf("%s (%q): read under the retrieve limit = %v, want %v", rt.name, rt.value, got, want)
		}
	}
	// The scan must see the retrieves and lists this change was made for, or it is reading the
	// wrong thing: nine retrieves, seven lists.
	if retrieves < 16 {
		t.Fatalf("the scan of schemas/bifrost.go found %d retrieve and list types in %d", retrieves, len(types))
	}
}

// TXE-8031, TXE-8032, through the request worker: a batch retrieve whose job is past the retrieve
// limit is refused naming that limit, and so is a batch list holding the same job, while reading
// the job's results, a download, keeps the whole limit. Before, all three were read under it.
func TestBatchRetrieveThroughBifrostIsReadUnderTheRetrieveLimit(t *testing.T) {
	network.SetMaxResponseBodySizeMB(4) // retrieve limit 1 MiB
	t.Cleanup(func() { network.SetMaxResponseBodySizeMB(0) })

	results := strings.Repeat(`{"response":{"candidates":[{"content":{"parts":[{"text":"lorem ipsum"}]}}]}},`, (2<<20)/80)
	results = strings.TrimSuffix(results, ",")
	job := `{"name":"batches/big","metadata":{"name":"batches/big","state":"BATCH_STATE_SUCCEEDED","createTime":"2026-11-01T00:00:00Z","output":{"inlinedResponses":{"inlinedResponses":[` + results + `]}}},"done":true}`
	var retrieves, lists atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/batches/big") {
			retrieves.Add(1)
			_, _ = w.Write([]byte(job))
			return
		}
		lists.Add(1)
		_, _ = fmt.Fprintf(w, `{"operations":[%s]}`, job)
	}))
	defer ts.Close()

	account := NewMockAccount()
	account.AddProviderWithBaseURL(schemas.Gemini, 1, 4, ts.URL+"/v1beta")
	account.keys[schemas.Gemini][0].UseForBatchAPI = schemas.Ptr(true)
	client, initErr := Init(context.Background(), schemas.BifrostConfig{Account: account, Logger: NewNoOpLogger()})
	if initErr != nil {
		t.Fatalf("init: %v", initErr)
	}
	defer client.Shutdown()

	ctx, cancel := schemas.NewBifrostContextWithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, bifrostErr := client.BatchRetrieveRequest(ctx, &schemas.BifrostBatchRetrieveRequest{Provider: schemas.Gemini, BatchID: "big"})
	if bifrostErr == nil || bifrostErr.Error == nil {
		t.Fatalf("a %d-byte retrieve was read under a 1 MiB retrieve limit", len(job))
	}
	if !strings.Contains(bifrostErr.Error.Message, "limit 1 MiB, for a retrieve") {
		t.Errorf("the refusal does not name the retrieve limit: %s", bifrostErr.Error.Message)
	}
	if got := retrieves.Load(); got != 1 {
		t.Errorf("the job was requested %d times, want once", got)
	}

	listCtx, listCancel := schemas.NewBifrostContextWithTimeout(context.Background(), 30*time.Second)
	defer listCancel()
	_, bifrostErr = client.BatchListRequest(listCtx, &schemas.BifrostBatchListRequest{Provider: schemas.Gemini})
	if bifrostErr == nil || bifrostErr.Error == nil {
		t.Fatalf("a list holding the %d-byte job was read under a 1 MiB retrieve limit", len(job))
	}
	if !strings.Contains(bifrostErr.Error.Message, "limit 1 MiB, for a retrieve or list") {
		t.Errorf("the list refusal does not name the retrieve limit: %s", bifrostErr.Error.Message)
	}
	if got := lists.Load(); got != 1 {
		t.Errorf("the list was requested %d times, want once", got)
	}

	resultsCtx, resultsCancel := schemas.NewBifrostContextWithTimeout(context.Background(), 30*time.Second)
	defer resultsCancel()
	if _, bifrostErr = client.BatchResultsRequest(resultsCtx, &schemas.BifrostBatchResultsRequest{Provider: schemas.Gemini, BatchID: "big"}); bifrostErr != nil {
		t.Fatalf("the job's results, a download, were refused: %+v", bifrostErr.Error)
	}
}

// BenchmarkMarkRetrieve measures what the request worker pays per request to stamp the context:
// a chat request on a fresh context reads once and writes nothing.
func BenchmarkMarkRetrieve(b *testing.B) {
	for name, rt := range map[string]schemas.RequestType{
		"chat":           schemas.ChatCompletionRequest,
		"batch retrieve": schemas.BatchRetrieveRequest,
	} {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				markRetrieve(ctx, rt)
			}
		})
	}
}

// TestNoProviderChangesAReasoningSettingOutsideTheChatConverter: a reasoning setting reaches the
// vendor as sent, converted as documented, or is refused (contract C4; fork, TXE-7954 and
// TXE-8011). Every standard provider is built as Bifrost builds it and sent each case, unary and
// streamed, against a recording upstream. The body that reaches /chat/completions is judged by
// openai.ChatReasoningChangeOnWire, whatever code built it; a request refused with 400
// caller_unsupported_parameter must reach nothing. Before TXE-8011 the DeepSeek provider turned
// thinking off before the converter ran, so a caller's effort was dropped unjudged, and
// Perplexity's own converter dropped a reasoning budget; a rule added to any provider's own code
// fails here the same way.
func TestNoProviderChangesAReasoningSettingOutsideTheChatConverter(t *testing.T) {
	tools := []schemas.ChatTool{{Type: schemas.ChatToolTypeFunction, Function: &schemas.ChatToolFunction{Name: "lookup"}}}
	user := schemas.ChatMessage{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: Ptr("hi")}}
	toolTurn := []schemas.ChatMessage{
		user,
		{Role: schemas.ChatMessageRoleAssistant, ChatAssistantMessage: &schemas.ChatAssistantMessage{ToolCalls: []schemas.ChatAssistantMessageToolCall{{
			ID: Ptr("call_1"), Type: Ptr("function"), Function: schemas.ChatAssistantMessageToolCallFunction{Name: Ptr("lookup"), Arguments: "{}"},
		}}}},
		{Role: schemas.ChatMessageRoleTool, Content: &schemas.ChatMessageContent{ContentStr: Ptr("42")}, ChatToolMessage: &schemas.ChatToolMessage{ToolCallID: Ptr("call_1")}},
	}
	required := &schemas.ChatToolChoice{ChatToolChoiceStr: Ptr(string(schemas.ChatToolChoiceTypeRequired))}
	cases := []struct {
		name   string
		input  []schemas.ChatMessage
		params func() *schemas.ChatParameters
	}{
		{"effort high", []schemas.ChatMessage{user}, func() *schemas.ChatParameters {
			return &schemas.ChatParameters{Reasoning: &schemas.ChatReasoning{Effort: Ptr("high")}}
		}},
		{"effort none", []schemas.ChatMessage{user}, func() *schemas.ChatParameters {
			return &schemas.ChatParameters{Reasoning: &schemas.ChatReasoning{Effort: Ptr("none")}}
		}},
		{"budget", []schemas.ChatMessage{user}, func() *schemas.ChatParameters {
			return &schemas.ChatParameters{Reasoning: &schemas.ChatReasoning{MaxTokens: Ptr(2048)}}
		}},
		{"effort high with a forced tool choice", []schemas.ChatMessage{user}, func() *schemas.ChatParameters {
			return &schemas.ChatParameters{Reasoning: &schemas.ChatReasoning{Effort: Ptr("high")}, Tools: tools, ToolChoice: required}
		}},
		{"no reasoning with a forced tool choice", []schemas.ChatMessage{user}, func() *schemas.ChatParameters {
			return &schemas.ChatParameters{Tools: tools, ToolChoice: required}
		}},
		{"effort low after a tool turn without reasoning", toolTurn, func() *schemas.ChatParameters {
			return &schemas.ChatParameters{Reasoning: &schemas.ChatReasoning{Effort: Ptr("low")}, Tools: tools}
		}},
		{"caller thinking enabled with a forced tool choice", []schemas.ChatMessage{user}, func() *schemas.ChatParameters {
			return &schemas.ChatParameters{Tools: tools, ToolChoice: required,
				ExtraParams: map[string]interface{}{"thinking": map[string]interface{}{"type": "enabled"}}}
		}},
	}

	covered := map[schemas.ModelProvider]bool{}
	for _, providerKey := range schemas.StandardProviders {
		for _, c := range cases {
			for _, stream := range []bool{false, true} {
				name := fmt.Sprintf("%s/%s/stream=%v", providerKey, c.name, stream)
				t.Run(name, func(t *testing.T) {
					var mu sync.Mutex
					var bodies [][]byte
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						body, _ := io.ReadAll(r.Body)
						if strings.HasSuffix(r.URL.Path, "/chat/completions") {
							mu.Lock()
							bodies = append(bodies, body)
							mu.Unlock()
						}
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":{"message":"recorded","type":"invalid_request_error"}}`))
					}))
					defer server.Close()
					provider, err := (&Bifrost{logger: NewNoOpLogger()}).createBaseProvider(providerKey, &schemas.ProviderConfig{
						NetworkConfig: schemas.NetworkConfig{BaseURL: server.URL, DefaultRequestTimeoutInSeconds: 5, AllowPrivateNetwork: true},
					})
					if err != nil || provider == nil {
						t.Skipf("not constructible without more configuration: %v", err)
					}
					request := func() *schemas.BifrostChatRequest {
						return &schemas.BifrostChatRequest{Provider: providerKey, Model: "txe-8011-model", Input: c.input, Params: c.params()}
					}
					ctx := schemas.NewBifrostContext(context.Background(), time.Now().Add(10*time.Second))
					defer ctx.Cancel()
					ctx.SetValue(schemas.BifrostContextKeyBaseProviderType, providerKey)
					// The caller's extra params are sent, so a thinking type the caller set is judged too.
					ctx.SetValue(schemas.BifrostContextKeyPassthroughExtraParams, true)
					key := schemas.Key{ID: "k", Value: *schemas.NewSecretVar("sk-test"), Models: schemas.WhiteList{"*"}, Weight: 1}
					var bifrostErr *schemas.BifrostError
					func() {
						defer func() {
							if r := recover(); r != nil {
								t.Skipf("provider needs more configuration: %v", r)
							}
						}()
						if stream {
							var ch chan *schemas.BifrostStreamChunk
							ch, bifrostErr = provider.ChatCompletionStream(ctx,
								func(_ *schemas.BifrostContext, r *schemas.BifrostResponse, e *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError) {
									return r, e
								}, nil, key, request())
							if ch != nil {
								for range ch {
								}
							}
						} else {
							_, bifrostErr = provider.ChatCompletion(ctx, key, request())
						}
					}()
					mu.Lock()
					defer mu.Unlock()
					if bifrostErr != nil && bifrostErr.ExtraFields.ErrorType == schemas.ErrorTypeCallerUnsupportedParameter {
						if len(bodies) != 0 {
							t.Fatalf("refused (%s) but the request reached the upstream: %s", bifrostErr.Error.Message, bodies[0])
						}
						return
					}
					if len(bodies) == 0 {
						return // not an OpenAI-shape chat body on this provider
					}
					covered[providerKey] = true
					req := request()
					field, sent, err := openaiprovider.ChatReasoningChangeOnWire(ctx, providerKey, req.Model, req.Params.Reasoning, req.Params.ExtraParams, true, bodies[0])
					if err != nil {
						t.Fatalf("decode the wire body: %v", err)
					}
					if field != "" {
						t.Errorf("%s was sent %s: the provider changed a reasoning setting outside the documented conversions\nwire: %s", field, sent, bodies[0])
					}
				})
			}
		}
	}
	// The providers whose chat goes out in the OpenAI shape; each must have been compared.
	for _, p := range []schemas.ModelProvider{schemas.OpenAI, schemas.DeepSeek, schemas.Groq, schemas.Mistral, schemas.XAI, schemas.Moonshot, schemas.MiniMax, schemas.Cerebras} {
		if !covered[p] {
			t.Errorf("%s sent no OpenAI-shape chat body; the check did not cover it", p)
		}
	}
}
