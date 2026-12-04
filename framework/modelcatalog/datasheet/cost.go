package datasheet

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/capsohq/bifrost/core/schemas"
	configstoreTables "github.com/capsohq/bifrost/framework/configstore/tables"
)

// CalculateCost calculates the cost of a Bifrost response.
// It handles all request types, cache, guardrail, and routing billing, and tiered pricing.
// If scopes is nil, an empty LookupScopes is used; global and provider-scoped
// overrides may still apply since the provider is derived from the response.
func (s *Store) CalculateCost(result *schemas.BifrostResponse, scopes *LookupScopes) float64 {
	breakdown := s.CalculateCostBreakdown(result, scopes)
	if breakdown == nil {
		return 0
	}
	return breakdown.TotalCost
}

// CalculateCostBreakdown mirrors CalculateCost but returns the full per-category
// cost breakdown (input / output / cache) instead of only the total. Returns nil
// when there is no cost to record. CalculateCost is a thin wrapper over this that
// returns breakdown.TotalCost, so both paths compute cost identically.
func (s *Store) CalculateCostBreakdown(result *schemas.BifrostResponse, scopes *LookupScopes) *schemas.BifrostCost {
	if result == nil {
		return nil
	}

	var lookupScopes LookupScopes
	if scopes != nil {
		lookupScopes = *scopes
	}

	extraFields := result.GetExtraFields()

	// Handle semantic cache billing
	var requestCost *schemas.BifrostCost
	if extraFields != nil && extraFields.CacheDebug != nil {
		requestCost = s.calculateCostWithCache(result, extraFields.CacheDebug, lookupScopes)
	} else {
		requestCost = s.calculateRequestCost(result, lookupScopes)
	}
	if extraFields == nil {
		return requestCost
	}

	// The main request and each internal sidecar are independently billable, so
	// price every debug stamp rather than returning on the first one present:
	// cache, guardrail, and routing metadata can coexist on one response.
	guardrailCost := s.CalculateGuardrailCost(extraFields.GuardrailDebug, &lookupScopes)

	// Each routing-classification call is billed independently: a request that
	// classifies via semantic and then falls back to the llm classifier makes
	// two billable calls, and each carries its own count_toward_budgets flag.
	// A call's cost only folds in here when that flag is set; telemetry prices
	// every call unconditionally via RoutingCallCost directly, without this gate.
	var routingCost float64
	if extraFields.RoutingMetadata != nil {
		for _, call := range extraFields.RoutingMetadata.Calls {
			if call.CountTowardBudgets {
				routingCost += s.RoutingCallCost(call, &lookupScopes)
			}
		}
	}

	sidecarCost := guardrailCost + routingCost
	if sidecarCost == 0 {
		return requestCost
	}
	// Copy rather than mutate: requestCost may alias the provider-supplied
	// usage.Cost. The judge and classification calls are separate internal costs
	// with no input/output token category, so they land on the additional side
	// (and the total).
	merged := &schemas.BifrostCost{}
	if requestCost != nil {
		*merged = *requestCost
		if requestCost.AdditionalCostDetails != nil {
			d := *requestCost.AdditionalCostDetails
			merged.AdditionalCostDetails = &d
		}
	}
	if merged.AdditionalCostDetails == nil {
		merged.AdditionalCostDetails = &schemas.AdditionalCostDetails{}
	}
	merged.AdditionalCost += sidecarCost
	merged.AdditionalCostDetails.GuardrailCost += guardrailCost
	merged.AdditionalCostDetails.RoutingCost += routingCost
	merged.TotalCost += sidecarCost
	return merged
}

// calculateRequestCost prices the request itself. A Responses aggregate that carries
// BillingSegments settles several provider responses on one billing unit; each is priced on
// its own, under the aggregate's ExtraFields, and the breakdowns are summed, so context-length
// thresholds, service tiers and per-request fees apply per response rather than to the merged
// usage. Sidecar costs stay with the caller, so they are added once.
func (s *Store) calculateRequestCost(result *schemas.BifrostResponse, scopes LookupScopes) *schemas.BifrostCost {
	aggregate := result.ResponsesResponse
	if aggregate == nil || len(aggregate.BillingSegments) == 0 {
		return s.calculateBaseCost(result, scopes)
	}
	var total *schemas.BifrostCost
	for _, segment := range aggregate.BillingSegments {
		segment.ExtraFields = aggregate.ExtraFields
		segment.BillingSegments = nil
		if segment.Model == "" {
			segment.Model = aggregate.Model
		}
		total = total.Add(s.calculateBaseCost(&schemas.BifrostResponse{ResponsesResponse: &segment}, scopes))
	}
	return total
}

// summedTurns reports whether usage adds up separate provider calls, which pricing then takes
// one at a time, each call's own provider-reported cost included.
func summedTurns(usage *schemas.BifrostLLMUsage) bool {
	return usage != nil && len(usage.BillingTurns) > 1
}

// RoutingCallCost calculates the cost of one routing-classification call — a
// semantic embed, LLM completion, or decision-model call. Exported so
// telemetry can price each call independently and unconditionally, while
// CalculateCost folds a call's cost into the request's cost only when that
// call's CountTowardBudgets is set. If scopes is nil, an empty LookupScopes is
// used.
func (s *Store) RoutingCallCost(call schemas.BifrostRoutingCall, scopes *LookupScopes) float64 {
	if call.ProviderUsed == nil || call.ModelUsed == nil || call.InputTokens == nil {
		return 0
	}
	// Malformed usage must never create a negative sidecar cost that subtracts
	// from the request's budget attribution.
	if *call.InputTokens < 0 {
		return 0
	}
	if call.OutputTokens != nil && *call.OutputTokens < 0 {
		return 0
	}
	var lookupScopes LookupScopes
	if scopes != nil {
		lookupScopes = *scopes
	}
	// The classification call may use a different configured provider key, so
	// do not let the parent request's key-specific override price this call.
	lookupScopes.SelectedKeyID = ""
	// The classifier may use a different provider from the main request, so
	// provider-scoped overrides must be resolved against ProviderUsed.
	lookupScopes.Provider = *call.ProviderUsed
	// Older metadata infers chat versus embedding from token shape. New calls
	// set RequestType explicitly when the provider uses another pricing mode.
	requestType := call.RequestType
	if requestType == "" {
		requestType = schemas.EmbeddingRequest
		if call.OutputTokens != nil {
			requestType = schemas.ChatCompletionRequest
		}
	}
	// Internal classification calls have no alias-resolution context, so
	// RoutingInfo.Model is the model identifier used for pricing.
	pricing := s.resolvePricing(schemas.RoutingInfo{
		Provider: schemas.ModelProvider(*call.ProviderUsed),
		Model:    *call.ModelUsed,
	}, requestType, lookupScopes)
	if pricing == nil {
		return 0
	}
	usage := &schemas.BifrostLLMUsage{PromptTokens: *call.InputTokens}
	if call.OutputTokens != nil {
		usage.CompletionTokens = *call.OutputTokens
	}
	// The compute helpers return a per-category breakdown; a routing call is an
	// internal sidecar with no category of its own, so only the total is kept.
	var breakdown *schemas.BifrostCost
	switch requestType {
	case schemas.EmbeddingRequest:
		breakdown = computeEmbeddingCost(pricing, usage, serviceTier{})
	case schemas.ChatCompletionRequest:
		breakdown = computeTextCost(pricing, usage, serviceTier{})
	case schemas.DecisionRequest:
		breakdown = computeDecisionCost(pricing, usage, serviceTier{})
	default:
		return 0
	}
	// computeCostFromInput is bypassed here, so apply its off-peak discount.
	if m, ok := offPeakMultiplier(pricing, lookupScopes.BilledAt); ok {
		scaleUsageCost(breakdown, m)
	}
	var cost float64
	if breakdown != nil {
		cost = breakdown.TotalCost
	}
	// Each routing classification is a distinct provider request, so its flat
	// fee applies once on top of the usage-based cost.
	if pricing.CostPerRequest != nil {
		cost += *pricing.CostPerRequest
	}
	return cost
}

// CalculateCostForUsage computes the dollar cost from a bare usage object plus
// provider / model / request type, for cases where no full BifrostResponse
// exists. The primary use is billing partial usage carried on a failed or
// cancelled request via BifrostError.ExtraFields.BilledUsage: the
// provider consumed tokens, so we must charge for them even though there is no
// success response to read. It mirrors CalculateCost's compute path so success
// and failure billing use identical rates. Returns 0 when usage is nil. A thin
// wrapper over CalculateCostBreakdownForUsage returning only the total, so both
// paths compute cost identically.
func (s *Store) CalculateCostForUsage(usage *schemas.BifrostLLMUsage, provider schemas.ModelProvider, model string, requestType schemas.RequestType, scopes *LookupScopes) float64 {
	breakdown := s.CalculateCostBreakdownForUsage(usage, provider, model, requestType, scopes)
	if breakdown == nil {
		return 0
	}
	return breakdown.TotalCost
}

// CalculateCostBreakdownForUsage mirrors CalculateCostForUsage but returns the
// full per-category breakdown instead of only the total, so callers billing a
// bare usage object (failed/cancelled requests) can denormalize the input /
// output / additional split, not just the scalar total. Returns nil when there
// is no cost to record.
func (s *Store) CalculateCostBreakdownForUsage(usage *schemas.BifrostLLMUsage, provider schemas.ModelProvider, model string, requestType schemas.RequestType, scopes *LookupScopes) *schemas.BifrostCost {
	if usage == nil {
		return nil
	}

	var lookupScopes LookupScopes
	if scopes != nil {
		lookupScopes = *scopes
	}

	// If the provider already computed cost, trust it (matches calculateBaseCost).
	if !summedTurns(usage) && s.providerCostUsable(usage.Cost, provider) {
		return usage.Cost
	}

	// Apply the served tier (fast mode / data residency) carried on the usage so
	// cancelled/failed fast or US-residency streams keep their multiplier.
	input := costInput{usage: usage, audioSeconds: usage.AudioSeconds}
	// A cancelled, timed-out or truncated speech stream carries its input's characters
	// (TXE-7072), priced as the success path's audioTextInputChars. Input tokens the vendor
	// already reported win: computeSpeechCost prices characters ahead of tokens, so a
	// token-priced model (Gemini, Vertex) would otherwise bill the character count at the
	// token rate instead of the tokens it reported.
	if usage.PromptTokens == 0 {
		input.audioTextInputChars = interruptedSpeechBilledChars(usage)
	}
	input.tier = tierFromResponse(usage.ServiceTier, usage.Speed, usage.InferenceGeo)

	return s.computeCostFromInput(
		input,
		schemas.RoutingInfo{
			Provider:                provider,
			Model:                   model,
			ServerSideFallbackModel: usage.ServerSideFallbackModel,
		},
		normalizeStreamRequestType(requestType),
		lookupScopes,
	)
}

// CalculateCostForEstimatedImageUsage prices Bifrost's estimate of an image request whose answer
// the response limit refused unread (fork, TXE-7302): the requested images and the input images at
// the request's size, quality, resolution and steps, through the same image pricing a delivered
// response takes. A size and quality that pricing prices at 0, on a row with an image token rate
// and no per-image price for that tier, takes the output tokens per image in
// estimatedimagetokens.go (TXE-7492), and prices to 0 when its model has none.
// routingInfo is the refused request's, resolved key alias included, so an alias whose label is
// not itself a catalog row is priced at the model it names. Returns 0 when estimate is nil or the
// model has no pricing.
func (s *Store) CalculateCostForEstimatedImageUsage(estimate *schemas.EstimatedImageUsage, routingInfo schemas.RoutingInfo, requestType schemas.RequestType, scopes *LookupScopes) float64 {
	if estimate == nil || estimate.OutputImages <= 0 {
		return 0
	}
	var lookupScopes LookupScopes
	if scopes != nil {
		lookupScopes = *scopes
	}
	price := func(size, quality string) float64 {
		outputImages := estimate.OutputImages
		imageUsage := &schemas.ImageUsage{OutputImages: &outputImages, NumInputImages: estimate.InputImages}
		// The count image pricing reads, as a delivered response's Data length sets it.
		populateOutputImageCount(imageUsage, outputImages)
		breakdown := s.computeCostFromInput(
			costInput{
				imageUsage:      imageUsage,
				imageSize:       size,
				imageQuality:    quality,
				imageResolution: estimate.Resolution,
				imageSteps:      estimate.Steps,
			},
			routingInfo,
			normalizeStreamRequestType(requestType),
			lookupScopes,
		)
		if breakdown == nil {
			return 0
		}
		return breakdown.TotalCost
	}
	// A request that names no size or quality, or auto, is billed at whatever the vendor chose,
	// which only the unread answer would have said. The estimate then takes the dearest tier the row
	// prices, so the budget is never charged less than the vendor may have billed.
	sizes := []string{estimate.Size}
	if estimate.Size == "" || estimate.Size == "auto" {
		sizes = append(sizes, estimatedImageSizeTiers...)
	}
	qualities := []string{estimate.Quality}
	if estimate.Quality == "" || estimate.Quality == "auto" {
		qualities = append(qualities, estimatedImageQualityTiers...)
	}
	// A tier image pricing prices at 0 takes the token estimate, if the row has one, before the
	// dearest is taken: a row may price some tiers per image and leave others to the tokens.
	// It is resolved on the first such tier, so a fully priced row pays nothing for it.
	var tokenFallback func(size, quality string) float64
	fallbackResolved := false
	cost := 0.0
	for _, size := range sizes {
		for _, quality := range qualities {
			c := price(size, quality)
			// An unset or auto size or quality stands for the tiers enumerated after it; the
			// fallback prices those, never the placeholder, which per-pixel and per-tier prices
			// cannot resolve.
			if c == 0 && (unresolvedImageTier(size, sizes) || unresolvedImageTier(quality, qualities)) {
				continue
			}
			if c == 0 && !fallbackResolved {
				tokenFallback = s.imageTokenFallback(estimate, routingInfo, normalizeStreamRequestType(requestType), lookupScopes)
				fallbackResolved = true
			}
			if c == 0 && tokenFallback != nil {
				c = tokenFallback(size, quality)
			}
			cost = max(cost, c)
		}
	}
	return cost
}

// unresolvedImageTier reports whether value is an unset or auto size or quality that the estimate
// enumerated the tiers for.
func unresolvedImageTier(value string, candidates []string) bool {
	return (value == "" || value == "auto") && len(candidates) > 1
}

// estimatedImageQualityTiers are the quality values image pricing distinguishes, and
// estimatedImageSizeTiers the sizes a vendor picks for a request that names none (the OpenAI and
// Azure image sizes, up to 1792 pixels); an estimate that names none is priced at the dearest
// (fork, TXE-7302). Larger sizes are not listed: a vendor does not choose them unasked, and a
// per-pixel row would be charged many times the image the request most likely got.
var (
	estimatedImageQualityTiers = []string{"low", "medium", "high", "standard", "hd", "xhigh", "max"}
	estimatedImageSizeTiers    = []string{"256x256", "512x512", "1024x1024", "1024x1536", "1536x1024", "1024x1792", "1792x1024"}
)

// CalculateGuardrailCost computes judge cost when no parent response is available.
//
// CalculateCost uses this for normal responses. Logging also calls it directly
// for input guardrail blocks, where the main provider call never produced a
// BifrostResponse.
func (s *Store) CalculateGuardrailCost(metadata *schemas.BifrostGuardrailMetadata, scopes *LookupScopes) float64 {
	if metadata == nil || len(metadata.JudgeCalls) == 0 {
		return 0
	}

	var total float64
	for _, call := range metadata.JudgeCalls {
		total += s.computeGuardrailJudgeCost(call, scopes)
	}
	return total
}

// computeGuardrailJudgeCost computes one internal judge chat-completion cost.
func (s *Store) computeGuardrailJudgeCost(call schemas.BifrostGuardrailJudgeCall, scopes *LookupScopes) float64 {
	if call.JudgeProvider == "" || call.JudgeModel == "" {
		return 0
	}

	// Price the judge call using its own provider/model. Keep virtual-key
	// attribution for the caller, but do not reuse the main request's selected
	// provider key: the judge may use a different configured key.
	judgeScopes := LookupScopes{Provider: string(call.JudgeProvider)}
	if scopes != nil {
		judgeScopes.VirtualKeyID = scopes.VirtualKeyID
		// The judge call is part of the same request, so it prices against the
		// same instant. Dropping this would silently fall back to wall-clock
		// time-of-day pricing for judge calls only.
		judgeScopes.BilledAt = scopes.BilledAt
	}

	usage := &schemas.BifrostLLMUsage{
		PromptTokens:            call.PromptTokens,
		PromptTokensDetails:     call.PromptTokensDetails,
		CompletionTokens:        call.CompletionTokens,
		CompletionTokensDetails: call.CompletionTokensDetails,
		TotalTokens:             call.TotalTokens,
	}
	requestType := call.JudgeRequestType
	if requestType == "" {
		requestType = schemas.ChatCompletionRequest
	}
	return s.CalculateCostForUsage(
		usage,
		call.JudgeProvider,
		call.JudgeModel,
		requestType,
		&judgeScopes,
	)
}

// BatchCostDetails captures the rate inputs used to price a batch result row.
// InputCostPerTokenBatches/OutputCostPerTokenBatches are the rates actually
// applied — the catalog's explicit batch rate when set, otherwise
// defaultBatchPricingRatio of the standard rate. There is no field marking
// which case occurred; callers that need to distinguish an authoritative
// catalog rate from an assumed default must compare against the standard rate
// themselves.
type BatchCostDetails struct {
	Cost                      float64
	Priced                    bool
	ProviderCostUsed          bool
	InputCostPerTokenBatches  *float64
	OutputCostPerTokenBatches *float64
}

// defaultBatchPricingRatio is the fraction of the standard synchronous rate
// used to price a batch request when the catalog has no batch-specific rate
// for the model.
const defaultBatchPricingRatio = 0.5

// resolveBatchRate returns the catalog's explicit batch rate when set, else
// defaultBatchPricingRatio times the standard rate when that's available, else
// nil — meaning there is truly nothing to price this with.
func resolveBatchRate(standard, batch *float64) *float64 {
	if batch != nil {
		return cloneFloat64Pointer(batch)
	}
	if standard != nil {
		defaulted := *standard * defaultBatchPricingRatio
		return &defaulted
	}
	return nil
}

// CalculateBatchCostDetailsForUsage computes batch result cost and returns the
// explicit batch rates used so aggregate logs can explain historical pricing.
// When the catalog has no batch-specific rate, it defaults to
// defaultBatchPricingRatio of the standard rate rather than refusing to price —
// only a model with no pricing at all (neither batch nor standard) is unpriced.
func (s *Store) CalculateBatchCostDetailsForUsage(usage *schemas.BifrostLLMUsage, provider schemas.ModelProvider, model string, requestType schemas.RequestType, scopes *LookupScopes) BatchCostDetails {
	if usage == nil {
		return BatchCostDetails{}
	}
	// Only honor a provider-supplied cost when it is actually populated. A
	// non-nil but zero cost (e.g. a partial cost object on the wire) must fall
	// through to the catalog rates rather than price the row at zero — matching
	// CalculateCostForUsage and calculateBaseCost.
	if s.providerCostUsable(usage.Cost, provider) {
		return BatchCostDetails{
			Cost:             usage.Cost.TotalCost,
			Priced:           true,
			ProviderCostUsed: true,
		}
	}

	var lookupScopes LookupScopes
	if scopes != nil {
		lookupScopes = *scopes
	}
	pricing := s.resolvePricing(schemas.RoutingInfo{Provider: provider, Model: model}, normalizeStreamRequestType(requestType), lookupScopes)
	if pricing == nil {
		return BatchCostDetails{}
	}

	rates, settles := batchLineRates(pricing, requestType)
	if !settles {
		return BatchCostDetails{}
	}
	price := computeBatchTextCost
	if rates.image != nil {
		price = computeBatchImageCost
	}
	inputRate, outputRate := rates.input, rates.output
	if usage.PromptTokens > 0 && inputRate == nil {
		return BatchCostDetails{}
	}
	if usage.CompletionTokens > 0 && outputRate == nil {
		return BatchCostDetails{}
	}
	// Speed or InferenceGeo are carried on BifrostLLMUsage for exactly this —
	// the bare-usage batch path never sees a full response to read a served
	// tier off, mirroring CalculateCostForUsage.
	tier := tierFromResponse(nil, usage.Speed, usage.InferenceGeo)
	breakdown := price(pricing, usage, tier)
	// Time-of-day pricing, as in computeCostFromInput: the off-peak multiplier
	// scales the usage charge (and the effective rates reported with it), never
	// the flat per-request fee added below.
	if m, ok := offPeakMultiplier(pricing, lookupScopes.BilledAt); ok {
		scaleUsageCost(breakdown, m)
		inputRate = scaledRate(inputRate, m)
		outputRate = scaledRate(outputRate, m)
	}
	cost := 0.0
	if breakdown != nil {
		cost = breakdown.TotalCost
	}
	// Flat per-request surcharge, mirroring computeCostFromInput: each row in
	// a batch is its own distinct request, so a per-request fee applies once
	// per row exactly as it would have applied once per synchronous call.
	if pricing.CostPerRequest != nil {
		cost += *pricing.CostPerRequest
	}
	return BatchCostDetails{
		Cost:                      cost,
		Priced:                    true,
		InputCostPerTokenBatches:  inputRate,
		OutputCostPerTokenBatches: outputRate,
	}
}

// batchLineRateSet is the rates a batch line is settled at: token rates (the batch rate, else the
// standard one at the default batch ratio) and, for an image line, the image-token rate.
type batchLineRateSet struct {
	input, output, image *float64
}

// batchLineRates resolves the rates a batch line settled as requestType is priced at, and whether
// the mode settles in a batch at all. An image line (fork, TXE-7354) settles only when the row
// prices image tokens, in a batch or synchronously: a row priced per image or per pixel has no
// batch rate to apply, so the line stays unpriced and the job waits for repricing. Settlement
// (CalculateBatchCostDetailsForUsage) and admission (BatchPriceStatus) both read this, so they
// cannot disagree on what a batch can be charged.
func batchLineRates(pricing *configstoreTables.TableModelPricing, requestType schemas.RequestType) (batchLineRateSet, bool) {
	rates := batchLineRateSet{
		input:  resolveBatchRate(pricing.InputCostPerToken, pricing.InputCostPerTokenBatches),
		output: resolveBatchRate(pricing.OutputCostPerToken, pricing.OutputCostPerTokenBatches),
	}
	switch normalizeStreamRequestType(requestType) {
	case schemas.ImageGenerationRequest, schemas.ImageEditRequest:
		rates.image = pricing.OutputCostPerImageTokenBatches
		if rates.image == nil {
			rates.image = pricing.OutputCostPerImageToken
		}
		return rates, rates.image != nil
	case schemas.BatchResultsRequest, schemas.ChatCompletionRequest, schemas.TextCompletionRequest, schemas.ResponsesRequest, schemas.EmbeddingRequest:
		return rates, true
	default:
		return batchLineRateSet{}, false
	}
}

// BatchPriceStatus is PriceStatus for a batch line settled as requestType: whether the row
// CalculateBatchCostDetailsForUsage resolves carries the rates it applies (fork, TXE-7957). An image
// line needs an image-token rate and the input token rate; a text line the input token rate, and
// the output one unless it is an embedding; any other mode has no batch price. A batch admitted on
// a price its settlement cannot use is parked uncharged, so admission reads the same rules.
func (s *Store) BatchPriceStatus(provider schemas.ModelProvider, model string, requestType schemas.RequestType, scopes *LookupScopes) PriceStatus {
	if model == "" {
		return Unpriced
	}
	var lookupScopes LookupScopes
	if scopes != nil {
		lookupScopes = *scopes
	}
	if lookupScopes.Provider == "" {
		lookupScopes.Provider = string(provider)
	}
	requestType = normalizeStreamRequestType(requestType)
	pricing := s.resolvePricing(schemas.RoutingInfo{Provider: provider, Model: model}, requestType, lookupScopes)
	if pricing == nil {
		return Unpriced
	}
	lineRates, settles := batchLineRates(pricing, requestType)
	if !settles {
		return Unpriced
	}
	// Settlement needs the input rate for prompt tokens and the output rate for completion tokens
	// (an image line's too); an embedding line has no completion tokens.
	rates := []*float64{lineRates.input}
	if requestType != schemas.EmbeddingRequest {
		rates = append(rates, lineRates.output)
	}
	if lineRates.image != nil {
		rates = append(rates, lineRates.image)
	}
	free := pricing.CostPerRequest == nil || *pricing.CostPerRequest == 0
	for _, rate := range rates {
		if rate == nil {
			return Unpriced
		}
		if *rate != 0 {
			free = false
		}
	}
	if free {
		return Free
	}
	return Priced
}

// scaledRate returns rate multiplied by m, or nil for a nil rate.
func scaledRate(rate *float64, m float64) *float64 {
	if rate == nil {
		return nil
	}
	scaled := *rate * m
	return &scaled
}

// cloneFloat64Pointer returns an independent copy of value.
func cloneFloat64Pointer(value *float64) *float64 {
	if value == nil {
		return nil
	}
	clone := *value
	return &clone
}

// calculateCostWithCache handles cost calculation when semantic cache metadata is present.
func (s *Store) calculateCostWithCache(result *schemas.BifrostResponse, cacheMetadata *schemas.BifrostCacheMetadata, scopes LookupScopes) *schemas.BifrostCost {
	if cacheMetadata.CacheHit {
		// Direct cache hit — no LLM call, no cost
		if cacheMetadata.HitType != nil && *cacheMetadata.HitType == "direct" {
			return nil
		}
		// Semantic cache hit — only the embedding lookup cost. It's an internal
		// sidecar cost (a separate embedding call), so it lands on the additional
		// side, alongside guardrail/MCP, not folded into the request's input.
		if cacheMetadata.ProviderUsed != nil && cacheMetadata.ModelUsed != nil && cacheMetadata.InputTokens != nil {
			c := s.computeCacheEmbeddingCost(cacheMetadata, scopes)
			if c == 0 {
				return nil
			}
			return &schemas.BifrostCost{
				AdditionalCost:        c,
				AdditionalCostDetails: &schemas.AdditionalCostDetails{SemanticCacheCost: c},
				TotalCost:             c,
			}
		}
		return nil
	}

	// Cache miss — full LLM cost + embedding lookup cost (a sidecar additional cost)
	base := s.calculateRequestCost(result, scopes)
	embeddingCost := s.computeCacheEmbeddingCost(cacheMetadata, scopes)
	if embeddingCost == 0 {
		return base
	}
	// Copy rather than mutate: base may alias the provider-supplied usage.Cost.
	merged := &schemas.BifrostCost{}
	if base != nil {
		*merged = *base
		if base.AdditionalCostDetails != nil {
			d := *base.AdditionalCostDetails
			merged.AdditionalCostDetails = &d
		}
	}
	if merged.AdditionalCostDetails == nil {
		merged.AdditionalCostDetails = &schemas.AdditionalCostDetails{}
	}
	merged.AdditionalCost += embeddingCost
	merged.AdditionalCostDetails.SemanticCacheCost += embeddingCost
	merged.TotalCost += embeddingCost
	return merged
}

// computeCacheEmbeddingCost calculates the embedding cost for a semantic cache lookup.
func (s *Store) computeCacheEmbeddingCost(cacheMetadata *schemas.BifrostCacheMetadata, scopes LookupScopes) float64 {
	if cacheMetadata == nil || cacheMetadata.ProviderUsed == nil || cacheMetadata.ModelUsed == nil || cacheMetadata.InputTokens == nil {
		return 0
	}
	if scopes.Provider == "" {
		scopes.Provider = *cacheMetadata.ProviderUsed
	}
	// Cache metadata pricing has only a single model identifier (whatever the
	// cache recorded). Maps to RoutingInfo.Model — no alias resolution
	// context exists for the cache-replayed request.
	pricing := s.resolvePricing(schemas.RoutingInfo{
		Provider: schemas.ModelProvider(*cacheMetadata.ProviderUsed),
		Model:    *cacheMetadata.ModelUsed,
	}, schemas.EmbeddingRequest, scopes)
	if pricing == nil {
		return 0
	}
	cost := float64(*cacheMetadata.InputTokens) * tieredInputRate(pricing, *cacheMetadata.InputTokens, serviceTier{})
	// Off-peak discount on the usage charge, as computeCostFromInput applies it.
	if m, ok := offPeakMultiplier(pricing, scopes.BilledAt); ok {
		cost *= m
	}
	// The lookup is a separate embedding call, so the embedding model's flat
	// per-request fee applies once, mirroring the synchronous/batch paths.
	if pricing.CostPerRequest != nil {
		cost += *pricing.CostPerRequest
	}
	return cost
}

// CalculateCacheEmbeddingCost computes the semantic-cache embedding lookup cost.
func (s *Store) CalculateCacheEmbeddingCost(cacheMetadata *schemas.BifrostCacheMetadata, scopes *LookupScopes) float64 {
	var lookupScopes LookupScopes
	if scopes != nil {
		lookupScopes = *scopes
	}
	return s.computeCacheEmbeddingCost(cacheMetadata, lookupScopes)
}

// computeContainerCreationCost returns the cost for creating a container from an already-resolved pricing entry.
func computeContainerCreationCost(pricing *configstoreTables.TableModelPricing) *schemas.BifrostCost {
	if pricing == nil || pricing.CodeInterpreterCostPerSession == nil {
		return nil
	}
	// Container creation is a flat per-session cost, not a token cost, so it folds
	// onto the input side as a flat request cost.
	return totalOnlyCost(*pricing.CodeInterpreterCostPerSession)
}

// calculateBaseCost extracts usage from the response and routes to the appropriate compute function.
func (s *Store) calculateBaseCost(result *schemas.BifrostResponse, scopes LookupScopes) *schemas.BifrostCost {
	extraFields := result.GetExtraFields()
	if extraFields == nil {
		return nil
	}

	// Read routing info populated by core.bifrost at request time.
	//
	// Backward-compat fallback: when the caller (e.g. LoggerPlugin's
	// RecalculateCosts replaying logs written before RoutingInfo existed,
	// or third-party plugins still on the legacy ExtraFields shape) leaves
	// RoutingInfo empty, synthesise one from the deprecated triplet so
	// pricing keeps working. Triggered only when RoutingInfo is fully
	// unset — partial population is trusted as-is.
	routingInfo := extraFields.RoutingInfo
	if routingInfo.Provider == "" && routingInfo.Model == "" && routingInfo.ResolvedKeyAlias == nil {
		routingInfo.Provider = extraFields.Provider
		routingInfo.Model = extraFields.OriginalModelRequested
		if r := extraFields.ResolvedModelUsed; r != "" && r != extraFields.OriginalModelRequested {
			routingInfo.ResolvedKeyAlias = &schemas.ResolvedKeyAlias{ModelID: r}
		}
	}
	requestType := extraFields.RequestType
	if extraFields.PricingRequestType != "" {
		requestType = extraFields.PricingRequestType
	}

	// A retrieve is a status read, not a generation. Providers that report the job's cost on the
	// polled response (e.g. Runware, which echoes it on every getResponse once the task has
	// succeeded) would otherwise be billed again on every poll, inflating logs, traces and
	// governance budgets.
	// A cancel returns the same task object and is no generation either (fork, TXE-6521).
	// The image task query and cancel return the task object too (fork, TXE-6431).
	if requestType == schemas.VideoRetrieveRequest || requestType == schemas.VideoCancelRequest ||
		requestType == schemas.ImageTaskRetrieveRequest || requestType == schemas.ImageTaskCancelRequest {
		return nil
	}

	// Extract usage data from the response (passthrough and native paths unified)
	input := extractCostInput(result)

	// A video is billed once, at settlement — the job may still be queued, may
	// produce different dimensions than were asked for, and may fail outright. This
	// gate sits *ahead* of the provider-cost short-circuit below rather than in the
	// modality switch, because a provider-reported cost on a job that has not
	// finished is a quote, not a bill, and would otherwise be returned here before
	// any status was consulted.
	//
	// An absent status means the provider does not report one, so there is nothing
	// to gate on and pricing proceeds as before.
	if input.videoStatus != "" && input.videoStatus != schemas.VideoStatusCompleted {
		return nil
	}

	// If provider already computed cost, use it unless the provider is configured to ignore it
	if input.usage != nil && !summedTurns(input.usage) && s.providerCostUsable(input.usage.Cost, routingInfo.Provider) {
		return input.usage.Cost
	}
	// Image responses carry usage on imageUsage, never on input.usage.
	if input.imageUsage != nil && s.providerCostUsable(input.imageUsage.Cost, routingInfo.Provider) {
		return input.imageUsage.Cost
	}

	// If no usage data at all, nothing to price.
	//
	// Rerank is exempt: it bills per query rather than per unit of reported usage, so a call
	// that reports nothing still owes one query. Vertex returns no usage on rerank at all, and
	// treating that as free would silently under-report every one of its calls.
	if requestType != schemas.RerankRequest &&
		input.usage == nil && input.audioSeconds == nil && input.audioTokenDetails == nil && input.imageUsage == nil && input.videoSeconds == nil && input.videoOutputTokens == nil && input.videoInputTokens == nil && input.videoCount == 0 && input.videoInputImages == 0 && input.audioTextInputChars == 0 && input.ocrProcessedPages == nil && input.containerIdentifierString == "" && input.embeddingVideoSeconds == 0 {
		return nil
	}

	if result.PassthroughResponse != nil {
		// Infer request type from usage fields + path; passthrough bypasses stream normalization.
		requestType = inferPassthroughRequestType(routingInfo.Provider, extraFields.PassthroughPath, result.PassthroughResponse.PassthroughUsage)
	} else {
		// Normalize stream request types to their base type for pricing lookup
		requestType = normalizeStreamRequestType(requestType)
	}

	// Azure Model Router bills a flat per-input-token surcharge on top of the
	// real cost of whatever underlying model Azure actually routed to. The
	// response's own model field carries that real model, distinct from the
	// "model-router" deployment name on RoutingInfo.Model.
	if result.PassthroughResponse == nil && routingInfo.Provider == schemas.Azure && schemas.IsAzureModelRouter(routingInfo.Model) &&
		(requestType == schemas.TextCompletionRequest || requestType == schemas.ChatCompletionRequest || requestType == schemas.ResponsesRequest) {
		return s.calculateAzureModelRouterCost(result, input, routingInfo, requestType, scopes)
	}

	return s.computeCostFromInput(input, routingInfo, requestType, scopes)
}

// calculateAzureModelRouterCost bills the Model Router deployment's own
// pricing row (the flat per-input-token surcharge) plus the real cost of the
// model it actually routed to, looked up fresh under the served model name so
// regular per-token/tiered pricing applies to it exactly as if it had been
// called directly.
func (s *Store) calculateAzureModelRouterCost(result *schemas.BifrostResponse, input costInput, routingInfo schemas.RoutingInfo, requestType schemas.RequestType, scopes LookupScopes) *schemas.BifrostCost {
	pricingRequestType := requestType
	if pricingRequestType == schemas.TextCompletionRequest {
		pricingRequestType = schemas.ChatCompletionRequest
	}

	cost := s.computeCostFromInput(input, routingInfo, pricingRequestType, scopes)

	if servedModel := result.ServedModel(); servedModel != "" && servedModel != routingInfo.Model {
		underlyingRoutingInfo := schemas.RoutingInfo{
			Provider: routingInfo.Provider,
			Model:    servedModel,
		}
		cost = cost.Add(s.computeCostFromInput(input, underlyingRoutingInfo, pricingRequestType, scopes))
	}

	return cost
}

// computeCostFromInput resolves pricing for the given routing info + request
// type and routes the extracted usage to the appropriate per-modality compute
// function. Shared by calculateBaseCost (response-driven) and
// CalculateCostForUsage (bare-usage-driven, for failed/cancelled requests).
func (s *Store) computeCostFromInput(input costInput, routingInfo schemas.RoutingInfo, requestType schemas.RequestType, scopes LookupScopes) *schemas.BifrostCost {
	// Usage summed over separate provider calls (an injected-tool loop) is priced call by
	// call, so context-length thresholds and per-request fees apply to each call rather than
	// to the sum. A turn carries the tier and model that served it; the response around it
	// reports only the last turn's.
	if summedTurns(input.usage) {
		var total *schemas.BifrostCost
		for i := range input.usage.BillingTurns {
			turn := &input.usage.BillingTurns[i]
			if s.providerCostUsable(turn.Cost, routingInfo.Provider) {
				total = total.Add(turn.Cost)
				continue
			}
			perTurn := input
			perTurn.usage = turn
			perTurn.audioSeconds = turn.AudioSeconds
			perTurn.tier = tierFromResponse(turn.ServiceTier, turn.Speed, turn.InferenceGeo)
			turnRouting := routingInfo
			turnRouting.ServerSideFallbackModel = turn.ServerSideFallbackModel
			total = total.Add(s.computeCostFromInput(perTurn, turnRouting, requestType, scopes))
		}
		return total
	}
	if scopes.RequestedPromptCacheTTL != "" {
		input.usage = usageWithRequestedCacheWriteTier(input.usage, RequestTTLPricedCacheWrites, s.requestTTLPricingProvider(RequestTTLPricedCacheWrites, routingInfo.Provider), routingInfo, scopes.RequestedPromptCacheTTL)
	}
	if scopes.RequestedCacheControlTTL != "" {
		input.usage = usageWithRequestedCacheWriteTier(input.usage, CacheControlTTLPricedCacheWrites, s.requestTTLPricingProvider(CacheControlTTLPricedCacheWrites, routingInfo.Provider), routingInfo, scopes.RequestedCacheControlTTL)
	}
	// When a pricing model override is set (e.g. container creates always look
	// up "container"), it replaces the lookup hierarchy entirely. Build a
	// synthetic RoutingInfo that reuses Provider but pins the model fields to
	// the container identifier — the lookup tries it as ModelName, the
	// override key is the container identifier so per-container overrides
	// stay addressable.
	if input.containerIdentifierString != "" {
		routingInfo = schemas.RoutingInfo{
			Provider: routingInfo.Provider,
			Model:    input.containerIdentifierString,
		}
	}

	pricing := s.resolvePricing(routingInfo, requestType, scopes)
	if pricing == nil {
		// A model with no pricing row prices nothing of its own, but a provider-side guardrail is
		// priced on the provider's guardrails row, apart from the model (fork, TXE-7390): its units
		// are still charged, and nil is returned when there are none to charge.
		return s.addProviderGuardrailCost(nil, nil, string(routingInfo.Provider), input.usage)
	}

	// Route to the appropriate compute function. Each returns a per-category
	// breakdown: token-based modalities populate input / output (and cache, for
	// text); non-token modalities (OCR per-page, container per-session) fold the
	// flat charge onto the input side as InputCostDetails.RequestCost.
	var cost *schemas.BifrostCost
	switch requestType {
	case schemas.RealtimeRequest:
		// A realtime voice turn reported by duration and no tokens (xAI grok-voice) is billed per
		// second, as GPT Live sessions are (fork, TXE-7367); a turn with tokens is priced on them.
		if realtimeDurationOnly(input) && pricing.InputCostPerSecond != nil {
			cost = computeLiveCost(pricing, input.audioSeconds)
		} else {
			cost = computeTextCost(pricing, input.usage, input.tier)
		}
	case schemas.ChatCompletionRequest, schemas.TextCompletionRequest, schemas.ResponsesRequest, schemas.CompactionRequest:
		cost = computeTextCost(pricing, input.usage, input.tier)
	case schemas.BatchResultsRequest:
		cost = computeBatchTextCost(pricing, input.usage, input.tier)
	case schemas.EmbeddingRequest:
		cost = computeEmbeddingCost(pricing, input.usage, input.tier)
		if c := embeddingVideoCost(pricing, input.embeddingVideoSeconds, input.embeddingVideoInterval); c > 0 {
			cost = withInputVideoCost(cost, c)
		}
	case schemas.RerankRequest:
		cost = computeRerankCost(pricing, input.usage, input.tier)
	case schemas.DecisionRequest:
		cost = computeDecisionCost(pricing, input.usage, input.tier)
	case schemas.SpeechRequest:
		cost = computeSpeechCost(pricing, input.usage, input.audioSeconds, input.audioTextInputChars, input.tier)
	case schemas.TranscriptionRequest:
		cost = computeTranscriptionCost(pricing, input.usage, input.audioSeconds, input.audioTokenDetails, input.tier)
	case schemas.ImageGenerationRequest, schemas.ImageEditRequest, schemas.ImageVariationRequest,
		schemas.ImageGenerationTaskRequest, schemas.ImageEditTaskRequest:
		cost = computeImageCost(pricing, input.imageUsage, imageRequestShape{
			size: input.imageSize, quality: input.imageQuality, resolution: input.imageResolution, steps: input.imageSteps,
			longSkill: input.imageLongSkill, longLength: input.imageLongLength,
		}, input.tier)
	case schemas.VideoGenerationRequest, schemas.VideoRemixRequest, schemas.VideoEditRequest:
		// A video response does not carry the request's audio flag, so the per-request price
		// takes the provider's audio default. Settlement prices from the captured request
		// dimensions instead (CalculateVideoCostDetails).
		// The response carries neither the mode nor the video input either; it carries the
		// output video tokens and the input video seconds the vendor billed (TXE-7357).
		// The default tier, the audio default and the video-input exemption are the rendering
		// provider's: a custom provider's base, as settlement reads them (VideoPricingDimensions
		// BaseProvider). A custom provider's own name has none of them (fork, TXE-9110).
		renderer := routingInfo.Provider
		if base, ok := s.CustomProviderBase(renderer); ok {
			renderer = base
		}
		// A response that reports no size is banded at the model's default tier where Bifrost
		// knows one (Kling, fork, TXE-9110), as settlement bands a job that named none.
		videoSize := input.videoSize
		if videoSize == "" {
			if tier, ok := schemas.DefaultVideoResolution(renderer, routingInfo.Model); ok {
				videoSize = tier
			}
		}
		cost = computeVideoCost(pricing, input.usage, input.videoSeconds, videoSize, input.videoCount, VideoPricedWithAudio(renderer, nil),
			videoJob{videoInput: input.videoInputSeconds > 0, inputSeconds: input.videoInputSeconds, outputTokens: input.videoOutputTokens, inputTokens: input.videoInputTokens, inputImages: input.videoInputImages,
				inputVideoRateExempt: !videoInputRateApplies(requestType, renderer)}, input.tier)
	case schemas.OCRRequest:
		cost = computeOCRCost(pricing, input.ocrProcessedPages, input.ocrIsAnnotated)
	case schemas.ContainerCreateRequest:
		cost = computeContainerCreationCost(pricing)
	case schemas.LiveRequest:
		cost = computeLiveCost(pricing, input.audioSeconds)
	default:
		return nil
	}
	if requestType == schemas.RealtimeRequest {
		cost = addRealtimeTextMessageCost(cost, pricing, input.usage)
	}
	cost = s.addProviderGuardrailCost(cost, pricing, string(routingInfo.Provider), input.usage)

	// Time-of-day pricing: providers that discount outside declared peak windows
	// (e.g. DeepSeek's 50% off-peak rate) scale every usage-based charge by a
	// flat multiplier. Applied here rather than inside each compute*Cost so one
	// branch covers every modality. It lands after computeTextCost's
	// inference_geo multiplier, so the two compose multiplicatively.
	if m, ok := offPeakMultiplier(pricing, scopes.BilledAt); ok {
		scaleUsageCost(cost, m)
		// OCR's page and annotation charges are usage, but totalOnlyCost files them
		// as RequestCost, which scaleUsageCost leaves alone because that is where
		// flat fees live. No flat fee has been added yet, so scale it here.
		if requestType == schemas.OCRRequest && cost != nil && cost.InputCostDetails != nil {
			usage := cost.InputCostDetails.RequestCost
			cost.InputCostDetails.RequestCost = usage * m
			cost.InputCost += usage*m - usage
			cost.TotalCost += usage*m - usage
		}
	}

	// Flat per-request surcharge, billed once on top of usage-based cost whenever
	// the resolved pricing row carries one. It maps to no token category, so it
	// folds into the input side (InputCostDetails.RequestCost) and the total.
	// Deliberately added after the off-peak scaling: a flat per-request fee is
	// not a usage charge and is not discounted. A live billing window is not a request.
	if pricing.CostPerRequest != nil && requestType != schemas.LiveRequest {
		if cost == nil {
			cost = &schemas.BifrostCost{}
		}
		if cost.InputCostDetails == nil {
			cost.InputCostDetails = &schemas.InputCostDetails{}
		}
		cost.InputCost += *pricing.CostPerRequest
		cost.InputCostDetails.RequestCost += *pricing.CostPerRequest
		cost.TotalCost += *pricing.CostPerRequest
	}
	return cost
}

// ---------------------------------------------------------------------------
// Usage extraction
// ---------------------------------------------------------------------------

func extractCostInput(result *schemas.BifrostResponse) costInput {
	var input costInput

	switch {
	case result.PassthroughResponse != nil && result.PassthroughResponse.PassthroughUsage != nil:
		return passthroughUsageToCostInput(result.PassthroughResponse.PassthroughUsage)

	case result.TextCompletionResponse != nil && result.TextCompletionResponse.Usage != nil:
		input.usage = result.TextCompletionResponse.Usage

	case result.ChatResponse != nil && result.ChatResponse.Usage != nil:
		input.usage = result.ChatResponse.Usage
		input.tier = tierFromResponse(result.ChatResponse.ServiceTier, result.ChatResponse.Speed, result.ChatResponse.InferenceGeo)

	case result.ResponsesResponse != nil && result.ResponsesResponse.Usage != nil:
		input.usage = responsesUsageToBifrostUsage(result.ResponsesResponse.Usage)
		input.audioSeconds = input.usage.AudioSeconds
		input.tier = tierFromResponse(result.ResponsesResponse.ServiceTier, result.ResponsesResponse.Speed, result.ResponsesResponse.InferenceGeo)
		if details := result.ResponsesResponse.Usage.InputTokensDetails; details != nil {
			input.audioTokenDetails = &schemas.TranscriptionUsageInputTokenDetails{
				AudioTokens: details.AudioTokens,
				TextTokens:  details.TextTokens,
			}
		}

	case result.CompactionResponse != nil && result.CompactionResponse.Usage != nil:
		input.usage = responsesUsageToBifrostUsage(result.CompactionResponse.Usage)

	case result.ResponsesStreamResponse != nil && result.ResponsesStreamResponse.Response != nil && result.ResponsesStreamResponse.Response.Usage != nil:
		response := result.ResponsesStreamResponse.Response
		input.usage = responsesUsageToBifrostUsage(response.Usage)
		input.audioSeconds = input.usage.AudioSeconds
		input.tier = tierFromResponse(response.ServiceTier, response.Speed, response.InferenceGeo)
		if details := response.Usage.InputTokensDetails; details != nil {
			input.audioTokenDetails = &schemas.TranscriptionUsageInputTokenDetails{
				AudioTokens: details.AudioTokens,
				TextTokens:  details.TextTokens,
			}
		}

	// A multimodal embedding of a video reports its segments and no usage (Vertex
	// multimodalembedding), so it is read even without usage (TXE-7357).
	case result.EmbeddingResponse != nil && (result.EmbeddingResponse.Usage != nil || embeddingHasVideoSegments(result.EmbeddingResponse)):
		input.usage = result.EmbeddingResponse.Usage
		input.embeddingVideoSeconds, input.embeddingVideoInterval = embeddingVideoSegments(result.EmbeddingResponse)

	// Not gated on Usage like its neighbours: rerank bills per query, so a response that
	// carries no usage at all (Vertex reports none) still owes one query's cost.
	case result.RerankResponse != nil:
		input.usage = result.RerankResponse.Usage

	case result.DecisionResponse != nil && result.DecisionResponse.Usage != nil:
		input.usage = result.DecisionResponse.Usage
		input.tier = tierFromResponse(result.DecisionResponse.ServiceTier, result.DecisionResponse.Speed, result.DecisionResponse.InferenceGeo)

	case result.SpeechResponse != nil && result.SpeechResponse.Usage != nil:
		input.usage = speechUsageToBifrostUsage(result.SpeechResponse.Usage)
		input.audioTextInputChars = result.SpeechResponse.Usage.BilledInputChars()

	case result.SpeechStreamResponse != nil && result.SpeechStreamResponse.Usage != nil:
		input.usage = speechUsageToBifrostUsage(result.SpeechStreamResponse.Usage)
		input.audioTextInputChars = result.SpeechStreamResponse.Usage.BilledInputChars()

	case result.TranscriptionResponse != nil && result.TranscriptionResponse.Usage != nil:
		input.usage, input.audioSeconds, input.audioTokenDetails = extractTranscriptionUsage(result.TranscriptionResponse.Usage)

	case result.TranscriptionStreamResponse != nil && result.TranscriptionStreamResponse.Usage != nil:
		input.usage, input.audioSeconds, input.audioTokenDetails = extractTranscriptionUsage(result.TranscriptionStreamResponse.Usage)

	case result.ImageGenerationResponse != nil:
		// Defensive copy: populateOutputImageCount writes into imageUsage,
		// and we must not mutate the caller's BifrostResponse during what is
		// otherwise a pure read path.
		if result.ImageGenerationResponse.Usage != nil {
			input.imageUsage = result.ImageGenerationResponse.Usage.DeepCopy()
		} else {
			// No usage data but response exists — default to empty so per-image pricing can apply
			input.imageUsage = &schemas.ImageUsage{}
		}
		populateOutputImageCount(input.imageUsage, len(result.ImageGenerationResponse.Data))
		// Fork (TXE-7372): the served tier prices priority image output tokens.
		input.tier = tierFromResponse(result.ImageGenerationResponse.ServiceTier, nil, nil)
		if result.ImageGenerationResponse.ContentFilter != nil && len(result.ImageGenerationResponse.Data) == 0 {
			markNoOutputImages(input.imageUsage)
		}
		if result.ImageGenerationResponse.ImageGenerationResponseParameters != nil {
			input.imageSize = result.ImageGenerationResponse.ImageGenerationResponseParameters.Size
			input.imageQuality = result.ImageGenerationResponse.ImageGenerationResponseParameters.Quality
			input.imageResolution = result.ImageGenerationResponse.ImageGenerationResponseParameters.Resolution
			input.imageSteps = result.ImageGenerationResponse.ImageGenerationResponseParameters.NumInferenceSteps
		}

	case result.ImageTaskResponse != nil:
		// Fork (TXE-6431): an image task is billed once, at its create. The vendor charges at
		// submission, and the query and cancel are not billed (see computeCost), so the create is
		// the only response that can carry the charge exactly once. It is priced as the images the
		// create asked for: one on BFL (n must be 1), n or Wan's default of 4 on DashScope
		// (BilledImages, TXE-7050), so an n of 4 is not charged as one image.
		if result.ImageTaskResponse.Usage != nil {
			input.imageUsage = result.ImageTaskResponse.Usage.DeepCopy()
		} else {
			input.imageUsage = &schemas.ImageUsage{}
		}
		populateOutputImageCount(input.imageUsage, max(len(result.ImageTaskResponse.Data), result.ImageTaskResponse.BilledImages, 1))
		// The reference inputs the create sent (TXE-9122): Kling Image 4.0 bills each one, and
		// Kling Image 2.1 bills an image-to-image output at its own rate.
		if result.ImageTaskResponse.BilledInputImages > 0 {
			input.imageUsage.NumInputImages = result.ImageTaskResponse.BilledInputImages
		}
		// The size and tier the create asked for, which core keeps on it (BackfillCreateParams),
		// pick the per-image rate as they do for a sync image.
		if params := result.ImageTaskResponse.BilledParameters; params != nil {
			input.imageSize = params.Size
			input.imageQuality = params.Quality
			input.imageResolution = params.Resolution
			input.imageSteps = params.NumInferenceSteps
			input.imageLongSkill = params.LongImageSkill
			input.imageLongLength = params.LongImageLength
		}

	case result.ImageGenerationStreamResponse != nil:
		// Defensive copy mirrors the non-stream path so CalculateCost never
		// aliases the caller's response — keeps the read-only invariant
		// uniform and prevents accidental mutation if image-count derivation
		// is later added on this branch.
		if result.ImageGenerationStreamResponse.Usage != nil {
			input.imageUsage = result.ImageGenerationStreamResponse.Usage.DeepCopy()
		} else {
			input.imageUsage = &schemas.ImageUsage{}
		}
		input.imageSize = result.ImageGenerationStreamResponse.Size
		input.imageQuality = result.ImageGenerationStreamResponse.Quality
		input.imageResolution = result.ImageGenerationStreamResponse.Resolution
		input.imageSteps = result.ImageGenerationStreamResponse.NumInferenceSteps

	case result.VideoGenerationResponse != nil:
		video := result.VideoGenerationResponse
		input.videoStatus = video.Status
		if video.Usage != nil && video.Usage.Cost != nil {
			// Provider-reported cost (e.g. Runware's per-task cost). Routed through input.usage.Cost so
			// the provider-cost short-circuit in computeCost uses it verbatim; covers task types (3D,
			// etc.) that have no datasheet rate.
			input.usage = &schemas.BifrostLLMUsage{Cost: video.Usage.Cost}
		}
		// Dimensions are kept even when a provider cost is present, so catalog pricing still
		// works when that provider's reported cost is ignored.
		if seconds, ok := VideoPricedSeconds(video); ok {
			input.videoSeconds = &seconds
		}
		// Size and clip count drive the output rate and its multiplier. A clip count alone
		// passes the no-usage guard (TXE-7357): a model priced per clip needs no seconds,
		// and computeVideoCost leaves a job with no length and no clip price unpriced.
		input.videoSize = video.Size
		input.videoCount = videoClipCount(video.Videos)
		if video.Usage != nil {
			if video.Usage.OutputTokens != nil && *video.Usage.OutputTokens > 0 {
				tokens := *video.Usage.OutputTokens
				input.videoOutputTokens = &tokens
			}
			if video.Usage.InputTokens != nil && *video.Usage.InputTokens > 0 {
				tokens := *video.Usage.InputTokens
				input.videoInputTokens = &tokens
			}
			if video.Usage.InputSeconds != nil && *video.Usage.InputSeconds > 0 {
				input.videoInputSeconds = *video.Usage.InputSeconds
			}
			if video.Usage.InputImages != nil && *video.Usage.InputImages > 0 {
				input.videoInputImages = *video.Usage.InputImages
			}
		}

	case result.OCRResponse != nil:
		pages := len(result.OCRResponse.Pages)
		if result.OCRResponse.UsageInfo != nil && result.OCRResponse.UsageInfo.PagesProcessed > 0 {
			pages = result.OCRResponse.UsageInfo.PagesProcessed
		}
		input.ocrProcessedPages = &pages
		isAnnotated := result.OCRResponse.DocumentAnnotation != nil && *result.OCRResponse.DocumentAnnotation != ""
		input.ocrIsAnnotated = &isAnnotated

	case result.ContainerCreateResponse != nil:
		if memLimit := result.ContainerCreateResponse.MemoryLimit; memLimit != "" {
			input.containerIdentifierString = "container-" + memLimit
		} else {
			input.containerIdentifierString = "container"
		}
	}

	return input
}

// responsesUsageToBifrostUsage normalizes Responses API usage for shared pricing.
func responsesUsageToBifrostUsage(u *schemas.ResponsesResponseUsage) *schemas.BifrostLLMUsage {
	usage := &schemas.BifrostLLMUsage{
		PromptTokens:     u.InputTokens,
		CompletionTokens: u.OutputTokens,
		TotalTokens:      u.TotalTokens,
		AudioSeconds:     u.AudioSeconds,
		TextMessages:     u.TextMessages,
		GuardrailUnits:   u.GuardrailUnits,
		Cost:             u.Cost,
	}
	// Map token details for cache and search query pricing
	// Every input detail, video and cached video included (TXE-7357).
	usage.PromptTokensDetails = u.InputTokensDetails.ToChatPromptTokensDetails()
	if u.OutputTokensDetails != nil {
		usage.CompletionTokensDetails = &schemas.ChatCompletionTokensDetails{
			ReasoningTokens: u.OutputTokensDetails.ReasoningTokens,
			AudioTokens:     u.OutputTokensDetails.AudioTokens,
		}
		if u.OutputTokensDetails.NumSearchQueries != nil {
			usage.CompletionTokensDetails.NumSearchQueries = u.OutputTokensDetails.NumSearchQueries
		}
	}
	usage.ToolUsage = u.ToolUsage
	usage.BillingTurns = u.BillingTurns
	return usage
}

// interruptedSpeechBilledChars is the input character count an interrupted or empty speech
// stream is priced on, in the order a finished one uses (SpeechUsage.BilledInputChars): the
// vendor's count, else Bifrost's estimate of it (azurespeech, TXE-7073), else Bifrost's
// code-point count of the input.
func interruptedSpeechBilledChars(usage *schemas.BifrostLLMUsage) int {
	if usage.BilledCharacters != nil && *usage.BilledCharacters > 0 {
		return *usage.BilledCharacters
	}
	if usage.EstimatedBilledCharacters != nil && *usage.EstimatedBilledCharacters > 0 {
		return *usage.EstimatedBilledCharacters
	}
	return usage.SpeechInputChars
}

// speechUsageToBifrostUsage normalizes speech token usage for shared pricing.
func speechUsageToBifrostUsage(u *schemas.SpeechUsage) *schemas.BifrostLLMUsage {
	return &schemas.BifrostLLMUsage{
		PromptTokens:     u.InputTokens,
		CompletionTokens: u.OutputTokens,
		TotalTokens:      u.TotalTokens,
	}
}

// extractTranscriptionUsage normalizes transcription tokens and duration for pricing.
func extractTranscriptionUsage(u *schemas.TranscriptionUsage) (*schemas.BifrostLLMUsage, *float64, *schemas.TranscriptionUsageInputTokenDetails) {
	usage := &schemas.BifrostLLMUsage{Cost: u.Cost}
	if u.InputTokens != nil {
		usage.PromptTokens = *u.InputTokens
	}
	if u.OutputTokens != nil {
		usage.CompletionTokens = *u.OutputTokens
	}
	if u.TotalTokens != nil {
		usage.TotalTokens = *u.TotalTokens
	} else {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}

	var audioTokenDetails *schemas.TranscriptionUsageInputTokenDetails
	if u.InputTokenDetails != nil {
		audioTokenDetails = &schemas.TranscriptionUsageInputTokenDetails{
			AudioTokens: u.InputTokenDetails.AudioTokens,
			TextTokens:  u.InputTokenDetails.TextTokens,
		}
	}

	var audioSeconds *float64
	if u.Seconds != nil {
		seconds := float64(*u.Seconds)
		audioSeconds = &seconds
	}

	return usage, audioSeconds, audioTokenDetails
}

// ---------------------------------------------------------------------------
// Per-request-type cost computation
// ---------------------------------------------------------------------------

// computeTextCost handles chat, text completion, and responses requests.
// It returns a per-category cost breakdown; TotalCost equals the sum of every
// component so callers that only need the total can read that field. Returns
// nil when usage is nil.
// addRealtimeTextMessageCost adds the per-message charge for the text messages a client sent into
// a realtime voice turn: usage.text_messages at input_cost_per_text_message (fork, TXE-7363; xAI
// voice, "$0.004 / text input", docs.x.ai/developers/pricing). It applies to a realtime turn
// whichever way the turn itself is priced (tokens or audio seconds), and lands on the input side
// as text cost. A turn priced at nothing else still owes its messages.
func addRealtimeTextMessageCost(cost *schemas.BifrostCost, pricing *configstoreTables.TableModelPricing, usage *schemas.BifrostLLMUsage) *schemas.BifrostCost {
	if pricing.InputCostPerTextMessage == nil || usage == nil || usage.TextMessages == nil || *usage.TextMessages <= 0 {
		return cost
	}
	charge := float64(*usage.TextMessages) * *pricing.InputCostPerTextMessage
	if cost == nil {
		cost = &schemas.BifrostCost{}
	}
	cost.InputCost += charge
	cost.TotalCost += charge
	if cost.InputCostDetails == nil {
		cost.InputCostDetails = &schemas.InputCostDetails{}
	}
	cost.InputCostDetails.TextCost += charge
	return cost
}

func computeTextCost(pricing *configstoreTables.TableModelPricing, usage *schemas.BifrostLLMUsage, tier serviceTier) *schemas.BifrostCost {
	if usage == nil {
		return nil
	}

	promptTokens := usage.PromptTokens
	completionTokens := usage.CompletionTokens

	// Extract cached token counts
	cachedReadTokens := 0
	cachedWriteTokens := 0
	cachedWriteTokens1h, cachedWriteTokens12h := 0, 0
	if usage.PromptTokensDetails != nil {
		cachedReadTokens = usage.PromptTokensDetails.CachedReadTokens
		cachedWriteTokens = usage.PromptTokensDetails.CachedWriteTokens
		// Anthropic's 1h writes are priced at the above-1hr cache-write rate and OpenAI's 12h
		// writes at the above-12hr rate (fork, TXE-7353), which falls back to the above-1hr
		// rate on a row without one; 5m and 30m stay at the base cache-write rate.
		cachedWriteTokens1h, cachedWriteTokens12h = longLivedCacheWriteTokens(usage.PromptTokensDetails.CachedWriteTokenDetails)
	}

	// Long-context pricing tiers are selected by input context size. Once
	// selected, the tier's input/cache/output rates apply to their respective
	// billed token categories for the request.
	tierTokens := promptTokens
	inputRate := tieredInputRate(pricing, tierTokens, tier)
	outputRate := tieredOutputRate(pricing, tierTokens, tier)
	cacheReadInputRate := tieredCacheReadInputTokenRate(pricing, tierTokens, tier)
	cacheCreationInputRate := tieredCacheCreationInputTokenRate(pricing, tierTokens, tier)
	cacheCreationInputAbove1hrInputRate := tieredCacheCreationInputAbove1hrTokenRate(pricing, tierTokens, tier)
	cacheCreationInputAbove12hrInputRate := tieredCacheCreationInputAbove12hrTokenRate(pricing, tierTokens, tier)

	// Clamp cached token counts to avoid negative billing on malformed provider payloads
	if cachedReadTokens > promptTokens {
		cachedReadTokens = promptTokens
	}
	if cachedWriteTokens > promptTokens-cachedReadTokens {
		cachedWriteTokens = promptTokens - cachedReadTokens
	}
	// Should not happen, but just in case
	cachedWriteTokens12h = min(cachedWriteTokens12h, cachedWriteTokens)
	cachedWriteTokens1h = min(cachedWriteTokens1h, cachedWriteTokens-cachedWriteTokens12h)

	// Input cost components, tracked separately so the breakdown reports each
	// category; together they sum to the input token cost.
	nonCachedPrompt := promptTokens - cachedReadTokens - cachedWriteTokens
	textInputCost := float64(nonCachedPrompt) * inputRate

	cacheReadCost := 0.0
	cachedAudioTokens := 0
	if cachedReadTokens > 0 {
		cacheReadCost = float64(cachedReadTokens) * cacheReadInputRate
		// Cached audio a vendor reports apart (OpenAI's cached_tokens_details, Gemini's
		// cacheTokensDetails) takes the cached-audio rate for the served tier (fork, TXE-7361).
		cachedAudioTokens = min(max(usage.PromptTokensDetails.CachedReadTokenDetails.CachedAudioTokens(), 0), cachedReadTokens)
		if rate := cachedAudioReadRate(pricing, tier); rate != nil && cachedAudioTokens > 0 {
			cacheReadCost += float64(cachedAudioTokens) * (*rate - cacheReadInputRate)
		}
	}

	cacheWriteCost := 0.0
	if cachedWriteTokens > 0 {
		cacheWriteCost += float64(cachedWriteTokens12h) * cacheCreationInputAbove12hrInputRate
		cacheWriteCost += float64(cachedWriteTokens1h) * cacheCreationInputAbove1hrInputRate
		cacheWriteCost += float64(cachedWriteTokens-cachedWriteTokens12h-cachedWriteTokens1h) * cacheCreationInputRate
	}

	textOutputCost := float64(completionTokens) * outputRate

	// Audio token cost: when token details include audio tokens, price them at
	// the dedicated audio rate and drop them from the text token cost above.
	// Realtime and audio-enabled chat models report audio tokens in details.
	// AudioCost carries the full audio-token charge; TextCost keeps only
	// non-audio tokens. The side totals are unchanged: what leaves TextCost at
	// the text rate re-enters AudioCost at the audio rate.
	inputAudioCost := 0.0
	outputAudioCost := 0.0
	inputAudioTokens := 0
	outputAudioTokens := 0
	if usage.PromptTokensDetails != nil {
		inputAudioTokens = usage.PromptTokensDetails.AudioTokens
	}
	if usage.CompletionTokensDetails != nil {
		outputAudioTokens = usage.CompletionTokensDetails.AudioTokens
	}
	// audio_tokens counts cached audio too; the cached part is priced with the cache reads above.
	inputAudioTokens -= cachedAudioTokens
	if inputAudioTokens < 0 {
		inputAudioTokens = 0
	} else if inputAudioTokens > promptTokens {
		inputAudioTokens = promptTokens
	}
	if outputAudioTokens < 0 {
		outputAudioTokens = 0
	} else if outputAudioTokens > completionTokens {
		outputAudioTokens = completionTokens
	}
	if audioRate := audioInputTokenRate(pricing, tier); inputAudioTokens > 0 && audioRate != nil {
		if inputAudioTokens > nonCachedPrompt {
			inputAudioTokens = nonCachedPrompt
		}
		inputAudioCost = float64(inputAudioTokens) * *audioRate
		textInputCost -= float64(inputAudioTokens) * inputRate
	}
	if outputAudioTokens > 0 && pricing.OutputCostPerAudioToken != nil {
		outputAudioCost = float64(outputAudioTokens) * *pricing.OutputCostPerAudioToken
		textOutputCost -= float64(outputAudioTokens) * outputRate
	}

	// Video token cost (fork, TXE-7357): input video tokens a vendor reports apart (Gemini's
	// VIDEO modality, Gemini Live) are priced at input_cost_per_video_token instead of the text
	// rate, and reported as VideoCost (TXE-7373).
	inputVideoCost, videoTextShare := videoTokenInputSplit(pricing, usage, nonCachedPrompt-pricedInputAudioTokens(pricing, inputAudioTokens), inputRate)
	textInputCost -= videoTextShare

	// Search query cost (billed on the output side)
	searchCost := 0.0
	if pricing.WebSearchCostPerRequest != nil && usage.ToolUsage != nil && usage.ToolUsage.WebSearch != nil {
		searchCost = float64(usage.ToolUsage.WebSearch.NumRequests) * *pricing.WebSearchCostPerRequest
	}
	// Gemini grounding with Google Maps, billed per grounded prompt (fork, TXE-7362); it is a
	// grounding fee like the search one, so it is reported with it.
	if pricing.GoogleMapsGroundingCostPerQuery != nil && usage.ToolUsage != nil {
		if maps, ok := usage.ToolUsage.PerTool[schemas.ToolUsagePerToolGoogleMaps]; ok && maps.NumRequests > 0 {
			searchCost += float64(maps.NumRequests) * *pricing.GoogleMapsGroundingCostPerQuery
		}
	}

	// Data residency (Anthropic inference_geo:"us") scales all token/cache costs
	// by a flat multiplier; the per-search fee is not a token category, so it is
	// excluded.
	if tier.inferenceGeoUS && pricing.InferenceGeoUSMultiplier != nil {
		m := *pricing.InferenceGeoUSMultiplier
		textInputCost *= m
		cacheReadCost *= m
		cacheWriteCost *= m
		inputAudioCost *= m
		inputVideoCost *= m
		textOutputCost *= m
		outputAudioCost *= m
	}

	inputCost := textInputCost + cacheReadCost + cacheWriteCost + inputAudioCost + inputVideoCost
	outputCost := textOutputCost + outputAudioCost + searchCost

	cost := &schemas.BifrostCost{
		InputCost:  inputCost,
		OutputCost: outputCost,
		TotalCost:  inputCost + outputCost,
	}
	if textInputCost != 0 || inputAudioCost != 0 || inputVideoCost != 0 || cacheReadCost != 0 || cacheWriteCost != 0 {
		cost.InputCostDetails = &schemas.InputCostDetails{
			TextCost:        textInputCost,
			AudioCost:       inputAudioCost,
			VideoCost:       inputVideoCost,
			CachedReadCost:  cacheReadCost,
			CachedWriteCost: cacheWriteCost,
		}
	}
	if textOutputCost != 0 || outputAudioCost != 0 || searchCost != 0 {
		cost.OutputCostDetails = &schemas.OutputCostDetails{
			TextCost:          textOutputCost,
			AudioCost:         outputAudioCost,
			SearchQueriesCost: searchCost,
		}
	}
	return cost
}

// computeBatchTextCost handles token usage returned by batch result retrieval.
// When the catalog has an explicit batch rate, that rate is used. When it does
// not, the rate defaults to defaultBatchPricingRatio of the synchronous rate.
// A model with neither rate is left unpriced.
func computeBatchTextCost(pricing *configstoreTables.TableModelPricing, usage *schemas.BifrostLLMUsage, tier serviceTier) *schemas.BifrostCost {
	return computeBatchTokenCost(pricing, usage, tier, false)
}

// computeBatchImageCost prices an image line of a batch (fork, TXE-7354): computeBatchTextCost,
// with the image tokens the line reports on either side at the image batch rates, as the
// synchronous image path prices them at the image token rates.
func computeBatchImageCost(pricing *configstoreTables.TableModelPricing, usage *schemas.BifrostLLMUsage, tier serviceTier) *schemas.BifrostCost {
	return computeBatchTokenCost(pricing, usage, tier, true)
}

// computeBatchTokenCost is computeBatchTextCost and computeBatchImageCost: imageLine prices the
// image tokens a line reports apart at the image rates. A chat line's image tokens stay at the
// text rate, as the synchronous chat path leaves them.
func computeBatchTokenCost(pricing *configstoreTables.TableModelPricing, usage *schemas.BifrostLLMUsage, tier serviceTier, imageLine bool) *schemas.BifrostCost {
	if usage == nil {
		return nil
	}
	// Falls back to defaultBatchPricingRatio of the standard rate when the
	// catalog has no batch-specific rate; nil only when neither rate exists.
	resolvedInputRate := resolveBatchRate(pricing.InputCostPerToken, pricing.InputCostPerTokenBatches)
	resolvedOutputRate := resolveBatchRate(pricing.OutputCostPerToken, pricing.OutputCostPerTokenBatches)
	if usage.PromptTokens > 0 && resolvedInputRate == nil {
		return nil
	}
	if usage.CompletionTokens > 0 && resolvedOutputRate == nil {
		return nil
	}

	inputCost := 0.0
	if usage.PromptTokens > 0 {
		promptTokens := usage.PromptTokens
		cachedReadTokens := 0
		cachedWriteTokens := 0
		cachedWriteTokens1h, cachedWriteTokens12h := 0, 0
		if usage.PromptTokensDetails != nil {
			cachedReadTokens = usage.PromptTokensDetails.CachedReadTokens
			cachedWriteTokens = usage.PromptTokensDetails.CachedWriteTokens
			cachedWriteTokens1h, cachedWriteTokens12h = longLivedCacheWriteTokens(usage.PromptTokensDetails.CachedWriteTokenDetails)
		}
		cachedReadTokens = min(max(cachedReadTokens, 0), promptTokens)
		cachedWriteTokens = min(max(cachedWriteTokens, 0), promptTokens-cachedReadTokens)
		cachedWriteTokens12h = min(cachedWriteTokens12h, cachedWriteTokens)
		cachedWriteTokens1h = min(cachedWriteTokens1h, cachedWriteTokens-cachedWriteTokens12h)

		// Each category is priced at its explicit batch rate when the row publishes one (fork,
		// TXE-7354), else at its synchronous rate scaled by the batch/input ratio: catalog
		// long-context tiers and cache rates describe synchronous pricing, and the batch discount
		// stacks with them. A row without a standard input rate has no ratio, so a category
		// without an explicit batch rate falls back to the flat batch input rate.
		in := batchRates{ratio: batchRatio(pricing.InputCostPerToken, *resolvedInputRate), prompt: promptTokens}
		inputRate := in.pick(*resolvedInputRate,
			batchTier{TokenTierAbove512K, nil, pricing.InputCostPerTokenAbove512kTokens},
			batchTier{TokenTierAbove272K, pricing.InputCostPerTokenAbove272kTokensBatches, pricing.InputCostPerTokenAbove272kTokens},
			batchTier{TokenTierAbove256K, nil, pricing.InputCostPerTokenAbove256kTokens},
			batchTier{TokenTierAbove200K, pricing.InputCostPerTokenAbove200kTokensBatches, pricing.InputCostPerTokenAbove200kTokens},
			batchTier{TokenTierAbove128K, nil, pricing.InputCostPerTokenAbove128kTokens},
			batchTier{TokenTierAbove100K, pricing.InputCostPerTokenAbove100kTokensBatches, pricing.InputCostPerTokenAbove100kTokens},
			batchTier{TokenTierAbove32K, nil, pricing.InputCostPerTokenAbove32kTokens},
		)
		cacheReadRate := in.pick(in.rateOr(*resolvedInputRate, pricing.CacheReadInputTokenCostBatches, pricing.CacheReadInputTokenCost),
			batchTier{TokenTierAbove512K, nil, pricing.CacheReadInputTokenCostAbove512kTokens},
			batchTier{TokenTierAbove272K, pricing.CacheReadInputTokenCostAbove272kTokensBatches, pricing.CacheReadInputTokenCostAbove272kTokens},
			batchTier{TokenTierAbove256K, nil, pricing.CacheReadInputTokenCostAbove256kTokens},
			batchTier{TokenTierAbove200K, pricing.CacheReadInputTokenCostAbove200kTokensBatches, pricing.CacheReadInputTokenCostAbove200kTokens},
			batchTier{TokenTierAbove128K, nil, pricing.CacheReadInputTokenCostAbove128kTokens},
			batchTier{TokenTierAbove100K, pricing.CacheReadInputTokenCostAbove100kTokensBatches, pricing.CacheReadInputTokenCostAbove100kTokens},
			batchTier{TokenTierAbove32K, nil, pricing.CacheReadInputTokenCostAbove32kTokens},
		)
		cacheWriteRate := in.pick(in.rateOr(*resolvedInputRate, pricing.CacheCreationInputTokenCostBatches, pricing.CacheCreationInputTokenCost),
			batchTier{TokenTierAbove272K, pricing.CacheCreationInputTokenCostAbove272kTokensBatches, pricing.CacheCreationInputTokenCostAbove272kTokens},
			batchTier{TokenTierAbove200K, nil, pricing.CacheCreationInputTokenCostAbove200kTokens},
			batchTier{TokenTierAbove100K, pricing.CacheCreationInputTokenCostAbove100kTokensBatches, pricing.CacheCreationInputTokenCostAbove100kTokens},
		)
		// Anthropic's 1h writes (Vertex publishes cache_creation_input_token_cost_batches_1h);
		// the base write rate without a 1h rate.
		cacheWriteAbove1hrRate := in.pick(in.rateOr(cacheWriteRate, pricing.CacheCreationInputTokenCostBatches1h, pricing.CacheCreationInputTokenCostAbove1hr),
			batchTier{TokenTierAbove200K, nil, pricing.CacheCreationInputTokenCostAbove1hrAbove200kTokens},
			batchTier{TokenTierAbove100K, nil, pricing.CacheCreationInputTokenCostAbove1hrAbove100kTokens},
		)
		// OpenAI 12h writes (TXE-7353); the above-1hr rate without a 12h rate.
		cacheWriteAbove12hrRate := in.pick(in.rateOr(cacheWriteAbove1hrRate, pricing.CacheCreationInputTokenCostAbove12hrBatches, pricing.CacheCreationInputTokenCostAbove12hr),
			batchTier{TokenTierAbove272K, pricing.CacheCreationInputTokenCostAbove12hrAbove272kTokensBatches, pricing.CacheCreationInputTokenCostAbove12hrAbove272kTokens},
		)

		nonCachedPrompt := promptTokens - cachedReadTokens - cachedWriteTokens
		inputCost = float64(nonCachedPrompt)*inputRate +
			float64(cachedReadTokens)*cacheReadRate +
			float64(cachedWriteTokens-cachedWriteTokens1h-cachedWriteTokens12h)*cacheWriteRate +
			float64(cachedWriteTokens1h)*cacheWriteAbove1hrRate +
			float64(cachedWriteTokens12h)*cacheWriteAbove12hrRate

		// Audio input tokens a row reports apart move from the text rate to the audio batch rate
		// (TXE-7354: Gemini publishes input_cost_per_audio_token_batches), as the synchronous path
		// moves them to the audio rate; on an image line, image input tokens move to the image
		// batch rate, and video input tokens move to the video token batch rate. A row with no audio or image rate keeps them at the text rate.
		if d := usage.PromptTokensDetails; d != nil {
			// Cached audio takes the cached-audio batch rate (TXE-7361), and leaves the uncached
			// audio count, which includes it.
			cachedAudio := min(max(d.CachedReadTokenDetails.CachedAudioTokens(), 0), cachedReadTokens)
			if rate, ok := in.rate(pricing.CacheReadInputAudioTokenCostBatches, pricing.CacheReadInputAudioTokenCost); ok && cachedAudio > 0 {
				inputCost += float64(cachedAudio) * (rate - cacheReadRate)
			}
			imageTokens := 0
			if imageLine {
				imageTokens = d.ImageTokens
			}
			remaining := nonCachedPrompt
			for _, m := range []struct {
				tokens          int
				explicit, synch *float64
			}{
				{d.AudioTokens - cachedAudio, pricing.InputCostPerAudioTokenBatches, pricing.InputCostPerAudioToken},
				{imageTokens, pricing.InputCostPerImageTokenBatches, pricing.InputCostPerImageToken},
				// Fresh video tokens at the video token batch rate (fork, TXE-7357); cached video is
				// in CachedReadTokens and already priced at the cache-read batch rate.
				{d.VideoTokens - d.CachedVideoTokens, pricing.InputCostPerVideoTokenBatches, pricing.InputCostPerVideoToken},
			} {
				tokens := min(max(m.tokens, 0), remaining)
				if rate, ok := in.rate(m.explicit, m.synch); ok && tokens > 0 {
					inputCost += float64(tokens) * (rate - inputRate)
					remaining -= tokens
				}
			}
		}
	}

	outputCost := 0.0
	if usage.CompletionTokens > 0 {
		// Tier is selected by prompt/context size, mirroring computeTextCost's
		// tieredOutputRate — output pricing tiers key off input context length,
		// not completion length.
		out := batchRates{ratio: batchRatio(pricing.OutputCostPerToken, *resolvedOutputRate), prompt: usage.PromptTokens}
		outputRate := out.pick(*resolvedOutputRate,
			batchTier{TokenTierAbove512K, nil, pricing.OutputCostPerTokenAbove512kTokens},
			batchTier{TokenTierAbove272K, pricing.OutputCostPerTokenAbove272kTokensBatches, pricing.OutputCostPerTokenAbove272kTokens},
			batchTier{TokenTierAbove256K, nil, pricing.OutputCostPerTokenAbove256kTokens},
			batchTier{TokenTierAbove200K, pricing.OutputCostPerTokenAbove200kTokensBatches, pricing.OutputCostPerTokenAbove200kTokens},
			batchTier{TokenTierAbove128K, nil, pricing.OutputCostPerTokenAbove128kTokens},
			batchTier{TokenTierAbove100K, pricing.OutputCostPerTokenAbove100kTokensBatches, pricing.OutputCostPerTokenAbove100kTokens},
			batchTier{TokenTierAbove32K, nil, pricing.OutputCostPerTokenAbove32kTokens},
		)
		outputCost = float64(usage.CompletionTokens) * outputRate
		// Image output tokens on an image line take the image batch rate (TXE-7354:
		// gemini/gemini-2.5-flash-image publishes output_cost_per_image_token_batches 1.5e-05,
		// twelve times its text batch rate).
		if imageLine {
			tokens := min(max(usage.ImageLineOutputTokens(), 0), usage.CompletionTokens)
			if rate, ok := out.rate(pricing.OutputCostPerImageTokenBatches, pricing.OutputCostPerImageToken); ok && tokens > 0 {
				outputCost += float64(tokens) * (rate - outputRate)
			}
		}
	}

	// Data residency (Anthropic inference_geo:"us") scales all token or cache costs
	// by a flat multiplier, mirroring computeTextCost — batch and data residency
	// are independent axes, so a batch request can still carry it. Scale each side
	// so the input/output split is preserved.
	if tier.inferenceGeoUS && pricing.InferenceGeoUSMultiplier != nil {
		inputCost *= *pricing.InferenceGeoUSMultiplier
		outputCost *= *pricing.InferenceGeoUSMultiplier
	}
	return newInputOutputCost(inputCost, outputCost)
}

// batchRatio is the batch discount a row applies to its synchronous rates: the resolved batch
// rate over the standard one, or 0 (no ratio) when the row has no positive standard rate.
func batchRatio(standard *float64, batch float64) float64 {
	if standard == nil || *standard <= 0 {
		return 0
	}
	return batch / *standard
}

// batchTier is one context tier of a batch category: above threshold prompt tokens it takes the
// explicit batch rate, or the synchronous rate scaled by the batch ratio.
type batchTier struct {
	threshold      int
	explicit, sync *float64
}

// batchRates resolves batch rates for one side (input or output) of a batch row.
type batchRates struct {
	ratio  float64 // 0 when the row has no standard rate to scale from
	prompt int
}

// rate returns the explicit batch rate, else the synchronous rate scaled by the batch ratio.
func (b batchRates) rate(explicit, sync *float64) (float64, bool) {
	if explicit != nil {
		return *explicit, true
	}
	if sync != nil && b.ratio > 0 {
		return *sync * b.ratio, true
	}
	return 0, false
}

// rateOr is rate with a fallback for a category the row prices neither way.
func (b batchRates) rateOr(fallback float64, explicit, sync *float64) float64 {
	if r, ok := b.rate(explicit, sync); ok {
		return r
	}
	return fallback
}

// pick returns the rate of the largest tier the prompt is past that the row prices, else base.
// Tiers are given largest threshold first.
func (b batchRates) pick(base float64, tiers ...batchTier) float64 {
	for _, t := range tiers {
		if b.prompt > t.threshold {
			if r, ok := b.rate(t.explicit, t.sync); ok {
				return r
			}
		}
	}
	return base
}

// computeEmbeddingCost handles embedding requests (input-only).
//
// A vendor that bills embeddings by character (Vertex text models report
// metadata.billableCharacterCount, carried as usage.billed_characters) is priced by
// character when the model has an input_cost_per_character rate: characters times that
// rate, and the token rate is not added on top, because the vendor bills one unit, not
// both. Without a per-character rate, or without a reported character count, the token
// path applies as before. Bifrost never estimates characters from tokens or the reverse
// (contract C5), so a response that reports characters and a model priced only per token
// costs what its token count costs (TXE-7081).
func computeEmbeddingCost(pricing *configstoreTables.TableModelPricing, usage *schemas.BifrostLLMUsage, tier serviceTier) *schemas.BifrostCost {
	if usage == nil {
		return nil
	}
	if pricing.InputCostPerCharacter != nil && usage.BilledCharacters != nil && *usage.BilledCharacters > 0 {
		c := float64(*usage.BilledCharacters) * *pricing.InputCostPerCharacter
		if c == 0 {
			return nil
		}
		return &schemas.BifrostCost{
			InputCost:        c,
			InputCostDetails: &schemas.InputCostDetails{TextCost: c},
			TotalCost:        c,
		}
	}
	rate := tieredInputRate(pricing, usage.PromptTokens, tier)
	text := float64(usage.PromptTokens) * rate
	// Gemini Embedding 2 prices input video tokens apart (TXE-7357), reported as VideoCost (TXE-7373).
	video, videoTextShare := videoTokenInputSplit(pricing, usage, usage.PromptTokens, rate)
	text -= videoTextShare
	c := text + video
	if c == 0 {
		return nil
	}
	return &schemas.BifrostCost{
		InputCost:        c,
		InputCostDetails: &schemas.InputCostDetails{TextCost: text, VideoCost: video},
		TotalCost:        c,
	}
}

// pricedInputAudioTokens is how many input audio tokens computeTextCost moved off the text
// rate: all it was handed, when the model has an audio token rate, and none otherwise.
func pricedInputAudioTokens(pricing *configstoreTables.TableModelPricing, inputAudioTokens int) int {
	if pricing.InputCostPerAudioToken == nil {
		return 0
	}
	return inputAudioTokens
}

// videoTokenInputSplit prices the usage's input video tokens at the model's video token rate
// (fork, TXE-7357): videoCost is what they cost there, reported as VideoCost (TXE-7373), and
// textShare is what they had cost at textRate, which the caller takes out of its text cost. Both
// are 0 for a model with no video token rate or usage that reports none. At most available
// tokens move, the prompt tokens still at the text rate, so a vendor over-reporting video tokens
// cannot price more of the prompt than it sent.
func videoTokenInputSplit(pricing *configstoreTables.TableModelPricing, usage *schemas.BifrostLLMUsage, available int, textRate float64) (videoCost, textShare float64) {
	if pricing.InputCostPerVideoToken == nil || usage == nil || usage.PromptTokensDetails == nil {
		return 0, 0
	}
	// Cached video tokens are in the video count but billed at the cache-read rate, which
	// available already excludes; only the fresh video takes the video rate.
	tokens := min(usage.PromptTokensDetails.VideoTokens-usage.PromptTokensDetails.CachedVideoTokens, available)
	if tokens <= 0 {
		return 0, 0
	}
	return float64(tokens) * *pricing.InputCostPerVideoToken, float64(tokens) * textRate
}

// embeddingHasVideoSegments reports whether an embedding response embedded a video.
func embeddingHasVideoSegments(resp *schemas.BifrostEmbeddingResponse) bool {
	for i := range resp.Data {
		if resp.Data[i].VideoSegment != nil {
			return true
		}
	}
	return false
}

// vertexDefaultVideoIntervalSec is the embedding interval Vertex multimodalembedding uses when
// the request names none (its "Plus" tier; core/providers/vertex/types.go VertexVideoSegmentConfig).
const vertexDefaultVideoIntervalSec = 16

// embeddingVideoSegments returns the seconds of video an embedding response embedded (the sum of
// its segments) and the interval it was embedded at: the interval the request named, else
// Vertex's default of 16 seconds. A segment shows the interval only when the video is longer
// than it, so a 6 second video at the default interval returns one [0, 6] segment and is still
// priced at the 16 second interval. When the request named none, or the response was rebuilt
// without the request (a reprice from logs), several segments show the interval exactly (every
// one but the last is one interval long), and a single segment, which only says the interval is
// at least the video's length, takes the default.
func embeddingVideoSegments(resp *schemas.BifrostEmbeddingResponse) (seconds, interval int) {
	longest, segments := 0, 0
	for i := range resp.Data {
		segment := resp.Data[i].VideoSegment
		if segment == nil || segment.EndOffsetSec <= segment.StartOffsetSec {
			continue
		}
		length := segment.EndOffsetSec - segment.StartOffsetSec
		seconds += length
		longest = max(longest, length)
		segments++
	}
	switch {
	case resp.VideoIntervalSec > 0:
		interval = resp.VideoIntervalSec
	case segments > 1:
		interval = longest
	default:
		interval = max(longest, vertexDefaultVideoIntervalSec)
	}
	return seconds, interval
}

// embeddingVideoCost prices the seconds of video a multimodal embedding embedded (fork,
// TXE-7357). Vertex multimodalembedding prices a second of video by the embedding interval:
// input_cost_per_video_per_second_above_15s_interval for an interval longer than 15 seconds,
// _above_8s_interval for one longer than 8, and input_cost_per_video_per_second otherwise. An
// interval tier the model does not publish takes the next shorter one.
func embeddingVideoCost(pricing *configstoreTables.TableModelPricing, seconds, interval int) float64 {
	if seconds <= 0 {
		return 0
	}
	rate := pricing.InputCostPerVideoPerSecond
	switch {
	case interval > 15 && pricing.InputCostPerVideoPerSecondAbove15sInterval != nil:
		rate = pricing.InputCostPerVideoPerSecondAbove15sInterval
	case interval > 8 && pricing.InputCostPerVideoPerSecondAbove8sInterval != nil:
		rate = pricing.InputCostPerVideoPerSecondAbove8sInterval
	}
	if rate == nil {
		return 0
	}
	return float64(seconds) * *rate
}

// withInputVideoCost adds the cost of the seconds of video an embedding embedded to cost's input
// side as VideoCost (TXE-7373). A cost whose input side had no breakdown keeps none, since one
// holding only the video would not sum to the side.
func withInputVideoCost(cost *schemas.BifrostCost, c float64) *schemas.BifrostCost {
	out := &schemas.BifrostCost{}
	if cost != nil {
		*out = *cost
	}
	hadInput := out.InputCost != 0
	out.InputCost += c
	out.TotalCost += c
	switch {
	case out.InputCostDetails != nil:
		details := *out.InputCostDetails
		details.VideoCost += c
		out.InputCostDetails = &details
	case !hadInput:
		out.InputCostDetails = &schemas.InputCostDetails{VideoCost: c}
	}
	return out
}

// computeRerankCost handles rerank requests.
//
// Rerank is priced two different ways depending on the model. Cohere, Bedrock and Azure bill per
// query - one query covers up to 100 document chunks, so a larger request bills as several - while
// hosted rerankers such as Voyage and Jina bill per token. Both terms are summed because a given
// pricing row only ever carries one of them.
//
// Per-query pricing needs no usage at all, so a nil usage still bills one query rather than
// returning zero: Vertex reports no usage on rerank, and dropping the charge there would silently
// under-report every one of its calls.
func computeRerankCost(pricing *configstoreTables.TableModelPricing, usage *schemas.BifrostLLMUsage, tier serviceTier) *schemas.BifrostCost {
	queryCost := 0.0
	if pricing.InputCostPerQuery != nil {
		// Providers that report their own billed unit count win: Cohere's search_units already
		// accounts for long documents being chunked past the 100-per-query boundary.
		queries := 1
		if usage != nil && usage.SearchUnits != nil && *usage.SearchUnits > 0 {
			queries = *usage.SearchUnits
		}
		queryCost = float64(queries) * *pricing.InputCostPerQuery
	}

	// Token terms stay zero when the response reports no usage; the per-query charge above
	// still applies.
	inputCost, outputCost, searchCost := 0.0, 0.0, 0.0
	if usage != nil {
		tierTokens := usage.PromptTokens
		inputCost = float64(usage.PromptTokens) * tieredInputRate(pricing, tierTokens, tier)
		outputCost = float64(usage.CompletionTokens) * tieredOutputRate(pricing, tierTokens, tier)

		if pricing.WebSearchCostPerRequest != nil && usage.ToolUsage != nil && usage.ToolUsage.WebSearch != nil {
			searchCost = float64(usage.ToolUsage.WebSearch.NumRequests) * *pricing.WebSearchCostPerRequest
		}
	}

	// Search queries are billed on the output side, matching computeTextCost. The flat
	// per-query rerank charge maps to no token category, so it folds into the input side
	// as RequestCost, matching CostPerRequest.
	inputTokensCost := inputCost + queryCost
	outputTokensCost := outputCost + searchCost

	var inputDetails *schemas.InputCostDetails
	if inputTokensCost != 0 {
		inputDetails = &schemas.InputCostDetails{TextCost: inputCost, RequestCost: queryCost}
	}
	var outputDetails *schemas.OutputCostDetails
	if outputTokensCost != 0 {
		outputDetails = &schemas.OutputCostDetails{TextCost: outputCost, SearchQueriesCost: searchCost}
	}
	return newInputOutputCostWithDetails(inputTokensCost, outputTokensCost, inputDetails, outputDetails)
}

// computeDecisionCost prices a decision request on token usage. Typesafe bills
// input tokens only, so the output rate is normally zero, but both sides are
// honored from the datasheet so a provider that later charges output stays
// correct without a code change.
//
// A model served natively on a decisions endpoint carries its own rates on its
// chat row (input_cost_per_token_decisions / output_cost_per_token_decisions).
// Each side uses its decision rate when the row has one, flat across the context
// window, wherever it came from (the datasheet or an override), and the row's
// normal rate otherwise, which is also what a decision answered through a chat
// model costs.
//
// A negative rate is the datasheet's marker for a model with no fixed price
// (e.g. openrouter/typesafe/jev-router at -1), so it is left unpriced rather
// than billed as a negative cost.
func computeDecisionCost(pricing *configstoreTables.TableModelPricing, usage *schemas.BifrostLLMUsage, tier serviceTier) *schemas.BifrostCost {
	if usage == nil {
		return nil
	}
	tierTokens := usage.PromptTokens
	above272k := tierTokens > TokenTierAbove272K
	// decisionRate picks a native decision rate: the above-272k rate when the context is past
	// it and the row has one (fork, TXE-7353), else the flat decision rate.
	decisionRate := func(above272kRate, rate *float64) *float64 {
		if above272k && above272kRate != nil {
			return above272kRate
		}
		return rate
	}
	inputRate := tieredInputRate(pricing, tierTokens, tier)
	if r := decisionRate(pricing.InputCostPerTokenAbove272kTokensDecisions, pricing.InputCostPerTokenDecisions); r != nil {
		inputRate = *r
	}
	outputRate := tieredOutputRate(pricing, tierTokens, tier)
	if r := decisionRate(pricing.OutputCostPerTokenAbove272kTokensDecisions, pricing.OutputCostPerTokenDecisions); r != nil {
		outputRate = *r
	}
	if inputRate < 0 || outputRate < 0 {
		return nil
	}
	// A chat or responses row without decision rates answered the decision by emulation,
	// the text call it made, so it is priced as that call, cache reads and writes included.
	if pricing.InputCostPerTokenDecisions == nil && pricing.OutputCostPerTokenDecisions == nil &&
		pricing.Mode != "" && pricing.Mode != normalizeRequestType(schemas.DecisionRequest) {
		return computeTextCost(pricing, usage, tier)
	}
	// Native decision rates. Cached reads and writes take the decision cache rates when the
	// row has them (fork, TXE-7353: gpt-6-luna reads at a tenth of its input rate); without
	// them every prompt token is priced at the decision input rate, as before.
	cachedReadTokens, cachedWriteTokens := 0, 0
	if usage.PromptTokensDetails != nil {
		cachedReadTokens = min(max(usage.PromptTokensDetails.CachedReadTokens, 0), usage.PromptTokens)
		cachedWriteTokens = min(max(usage.PromptTokensDetails.CachedWriteTokens, 0), usage.PromptTokens-cachedReadTokens)
	}
	cacheReadRate := decisionRate(pricing.CacheReadInputTokenCostAbove272kTokensDecisions, pricing.CacheReadInputTokenCostDecisions)
	cacheWriteRate := decisionRate(pricing.CacheCreationInputTokenCostAbove272kTokensDecisions, pricing.CacheCreationInputTokenCostDecisions)
	if (cacheReadRate != nil && *cacheReadRate < 0) || (cacheWriteRate != nil && *cacheWriteRate < 0) {
		return nil
	}
	inputCost := 0.0
	uncached := usage.PromptTokens
	if cacheReadRate != nil {
		inputCost += float64(cachedReadTokens) * *cacheReadRate
		uncached -= cachedReadTokens
	}
	if cacheWriteRate != nil {
		inputCost += float64(cachedWriteTokens) * *cacheWriteRate
		uncached -= cachedWriteTokens
	}
	inputCost += float64(uncached) * inputRate
	outputCost := float64(usage.CompletionTokens) * outputRate
	return newInputOutputCost(inputCost, outputCost)
}

// newInputOutputCost builds a BifrostCost from separate input and output costs,
// or returns nil when both are zero (nothing to record).
func newInputOutputCost(inputCost, outputCost float64) *schemas.BifrostCost {
	return newInputOutputCostWithDetails(inputCost, outputCost, nil, nil)
}

// newInputOutputCostWithDetails is newInputOutputCost with the nested per-category
// breakdowns attached to each side. Details are passed through as-is (callers guard
// them the same way computeTextCost does), so a nil side stays absent.
func newInputOutputCostWithDetails(inputCost, outputCost float64, inputDetails *schemas.InputCostDetails, outputDetails *schemas.OutputCostDetails) *schemas.BifrostCost {
	total := inputCost + outputCost
	if total == 0 {
		return nil
	}
	return &schemas.BifrostCost{
		InputCost:         inputCost,
		InputCostDetails:  inputDetails,
		OutputCost:        outputCost,
		OutputCostDetails: outputDetails,
		TotalCost:         total,
	}
}

// computeSpeechCost handles speech (TTS) requests.
// Input is text (PromptTokens), output is audio (CompletionTokens).
//
// Per-character pricing (InputCostPerCharacter) is used as first-class support for TTS/audio
// models — providers such as OpenAI TTS, ElevenLabs, and AWS Polly bill per character of
// input text rather than per token. PromptTokens from usage is treated as the character count
// since TTS providers report their billable unit in that field.
// Output falls back to per-second duration when no audio token rate is configured.
func computeSpeechCost(pricing *configstoreTables.TableModelPricing, usage *schemas.BifrostLLMUsage, audioSeconds *float64, audioTextInputChars int, tier serviceTier) *schemas.BifrostCost {
	tierTokens := inputTierTokens(usage)

	// Input: per-character rate takes precedence for TTS/audio models
	inputCost := 0.0
	if audioTextInputChars > 0 {
		if pricing.InputCostPerCharacter != nil {
			inputCost = float64(audioTextInputChars) * *pricing.InputCostPerCharacter
		} else {
			inputCost = float64(audioTextInputChars) * tieredInputRate(pricing, tierTokens, tier)
		}
	} else if usage != nil && usage.PromptTokens > 0 {
		inputCost = float64(usage.PromptTokens) * tieredInputRate(pricing, tierTokens, tier)
	}

	// Output: audio tokens first, then per-second fallback
	outputCost := computeAudioOutputCost(pricing, usage, audioSeconds, tierTokens, tier)

	// Input is text (chars/tokens), output is audio.
	var inputDetails *schemas.InputCostDetails
	if inputCost != 0 {
		inputDetails = &schemas.InputCostDetails{TextCost: inputCost}
	}
	var outputDetails *schemas.OutputCostDetails
	if outputCost != 0 {
		outputDetails = &schemas.OutputCostDetails{AudioCost: outputCost}
	}
	return newInputOutputCostWithDetails(inputCost, outputCost, inputDetails, outputDetails)
}

// computeTranscriptionCost handles transcription (STT) requests.
// Input is audio, output is text (CompletionTokens).
// Input and output are calculated independently — tokens first, then per-second fallback.
func computeTranscriptionCost(pricing *configstoreTables.TableModelPricing, usage *schemas.BifrostLLMUsage, audioSeconds *float64, audioTokenDetails *schemas.TranscriptionUsageInputTokenDetails, tier serviceTier) *schemas.BifrostCost {
	tierTokens := inputTierTokens(usage)

	// Input: audio tokens/details first, then per-second fallback
	inputCost := computeAudioInputCost(pricing, usage, audioSeconds, audioTokenDetails, tierTokens, tier)

	// Output: text tokens
	outputCost := 0.0
	if usage != nil && usage.CompletionTokens > 0 {
		outputCost = float64(usage.CompletionTokens) * tieredOutputRate(pricing, tierTokens, tier)
	}

	// Input is audio, output is text. When audio-token details carry a text-token
	// portion (see computeAudioInputCost), split it out so AudioCost + TextCost
	// reconcile with the authoritative input total.
	var inputDetails *schemas.InputCostDetails
	if inputCost != 0 {
		textPortion := 0.0
		if audioTokenDetails != nil && audioTokenDetails.TextTokens > 0 {
			textPortion = float64(audioTokenDetails.TextTokens) * tieredInputRate(pricing, tierTokens, tier)
		}
		inputDetails = &schemas.InputCostDetails{AudioCost: inputCost - textPortion, TextCost: textPortion}
	}
	var outputDetails *schemas.OutputCostDetails
	if outputCost != 0 {
		outputDetails = &schemas.OutputCostDetails{TextCost: outputCost}
	}
	return newInputOutputCostWithDetails(inputCost, outputCost, inputDetails, outputDetails)
}

// computeAudioInputCost calculates input cost for audio: audio token details first,
// then generic input tokens, then per-second duration fallback.
func computeAudioInputCost(pricing *configstoreTables.TableModelPricing, usage *schemas.BifrostLLMUsage, audioSeconds *float64, audioTokenDetails *schemas.TranscriptionUsageInputTokenDetails, totalTokens int, tier serviceTier) float64 {
	// Audio token detail pricing (audio + text token breakdown)
	if audioTokenDetails != nil && (audioTokenDetails.AudioTokens > 0 || audioTokenDetails.TextTokens > 0) {
		return float64(audioTokenDetails.AudioTokens)*tieredAudioTokenInputRate(pricing, totalTokens, tier) +
			float64(audioTokenDetails.TextTokens)*tieredInputRate(pricing, totalTokens, tier)
	}

	// Generic input tokens
	if usage != nil && usage.PromptTokens > 0 {
		return float64(usage.PromptTokens) * tieredInputRate(pricing, totalTokens, tier)
	}

	// Per-second duration fallback
	if audioSeconds != nil && *audioSeconds > 0 {
		if rate := tieredAudioInputPerSecondRate(pricing, totalTokens); rate > 0 {
			return *audioSeconds * rate
		}
	}

	return 0
}

// computeAudioOutputCost calculates output cost for audio: audio tokens first,
// then generic output tokens, then per-second duration fallback.
func computeAudioOutputCost(pricing *configstoreTables.TableModelPricing, usage *schemas.BifrostLLMUsage, audioSeconds *float64, totalTokens int, tier serviceTier) float64 {
	// Audio-specific output tokens
	if usage != nil && usage.CompletionTokens > 0 {
		return float64(usage.CompletionTokens) * tieredAudioTokenOutputRate(pricing, totalTokens, tier)
	}

	// Per-second duration fallback
	if audioSeconds != nil && *audioSeconds > 0 {
		if pricing.OutputCostPerSecond != nil {
			return *audioSeconds * *pricing.OutputCostPerSecond
		}
	}

	return 0
}

// computeImageCost handles image generation requests.
// Input and output are calculated independently — each tries token-based pricing first,
// then per-pixel pricing, falling back to per-image count pricing.
// shape.quality must be one of "low", "medium", "high", "standard", "hd", "xhigh", "max",
// "auto" to use quality-specific rates; other values use base rates.
func computeImageCost(pricing *configstoreTables.TableModelPricing, imageUsage *schemas.ImageUsage, shape imageRequestShape, tier serviceTier) *schemas.BifrostCost {
	if imageUsage == nil {
		return nil
	}

	tierTokens := imageInputTierTokens(imageUsage)
	width, height := parseImageDimensions(shape.size)
	pixels := width * height
	inputCost := computeImageInputCost(pricing, imageUsage, tierTokens, pixels, tier)
	outputCost := computeImageOutputCost(pricing, imageUsage, tierTokens, width, height, pixels, shape, tier)

	return newInputOutputCost(inputCost, outputCost)
}

// imageRequestShape is what the response says about the image that was asked for: its pixel
// size, quality, resolution tier and inference steps. Each selects a per-image rate.
type imageRequestShape struct {
	size       string
	quality    string
	resolution string // fork (TXE-7356): "1K", "2K", "0.5K", "512", ...
	steps      *int   // fork (TXE-7356)
	longSkill  string // fork (TXE-9319): a long image's skill, "ecommerce" or "webpage"; "" for any other image
	longLength string // fork (TXE-9319): an ecommerce long image's length
}

// longImageRate returns the per-image rate of a long image (fork, TXE-9319, Kling Image 4.0) for
// its skill, ecommerce length and resolution tier ("1K" when the request named none, Kling's
// default), or nil for an image that is not a long image or a shape the row does not price.
func longImageRate(pricing *configstoreTables.TableModelPricing, shape imageRequestShape) *float64 {
	twoK := strings.EqualFold(strings.TrimSpace(shape.resolution), "2K")
	pick := func(oneKRate, twoKRate *float64) *float64 {
		if twoK {
			return twoKRate
		}
		return oneKRate
	}
	switch shape.longSkill {
	case "webpage":
		return pick(pricing.OutputCostPerImageWebpage1K, pricing.OutputCostPerImageWebpage2K)
	case "ecommerce":
		switch shape.longLength {
		case "short":
			return pick(pricing.OutputCostPerImageEcommerceShort1K, pricing.OutputCostPerImageEcommerceShort2K)
		case "medium":
			return pick(pricing.OutputCostPerImageEcommerceMedium1K, pricing.OutputCostPerImageEcommerceMedium2K)
		case "long":
			return pick(pricing.OutputCostPerImageEcommerceLong1K, pricing.OutputCostPerImageEcommerceLong2K)
		}
	}
	return nil
}

// computeImageInputCost calculates input cost: tokens first, then per-pixel, then per-image count fallback.
func computeImageInputCost(pricing *configstoreTables.TableModelPricing, imageUsage *schemas.ImageUsage, totalTokens int, pixels int, tier serviceTier) float64 {
	// Try token-based pricing first
	var inputTextTokens, inputImageTokens int
	if imageUsage.InputTokensDetails != nil {
		inputImageTokens = imageUsage.InputTokensDetails.ImageTokens
		inputTextTokens = imageUsage.InputTokensDetails.TextTokens
	} else {
		inputTextTokens = imageUsage.InputTokens
	}

	if inputTextTokens > 0 || inputImageTokens > 0 {
		return float64(inputTextTokens)*tieredInputRate(pricing, totalTokens, tier) +
			float64(inputImageTokens)*tieredImageInputRate(pricing, totalTokens, tier)
	}

	// Per-pixel pricing fallback
	if pricing.InputCostPerPixel != nil && pixels > 0 && imageUsage.NumInputImages > 0 {
		return float64(pixels*imageUsage.NumInputImages) * *pricing.InputCostPerPixel
	}

	// Fall back to per-image count pricing, after the row's free input images
	return inputImageCost(pricing, imageUsage.NumInputImages)
}

// computeImageOutputCost calculates output cost: tokens first, then per-pixel, then per-image count fallback.
// shape.quality: "low", "medium", "high", "standard", "hd", "xhigh", "max", "auto" use quality-specific rates when available; other values use base/size-tier rates.
func computeImageOutputCost(pricing *configstoreTables.TableModelPricing, imageUsage *schemas.ImageUsage, totalTokens int, width, height, pixels int, shape imageRequestShape, tier serviceTier) float64 {
	// Try token-based pricing first
	var outputTextTokens, outputImageTokens int
	if imageUsage.OutputTokensDetails != nil {
		outputImageTokens = imageUsage.OutputTokensDetails.ImageTokens
		outputTextTokens = imageUsage.OutputTokensDetails.TextTokens
		// Details that carry only reasoning tokens (a vendor that reports thinking but no
		// modality breakdown, TXE-6526), or only the cost path's own no-images mark, say
		// nothing about the output tokens: price the aggregate as when there are no details,
		// so it is not left unpriced.
		// Only when the model has a token rate for it: a model priced per image or per pixel
		// keeps reaching those fallbacks below.
		if outputImageTokens == 0 && outputTextTokens == 0 &&
			(imageUsage.OutputTokensDetails.ReasoningTokens != nil || imageUsage.OutputTokensDetails.NImages == noOutputImages) &&
			tieredImageOutputRate(pricing, totalTokens, tier) > 0 {
			outputImageTokens = imageUsage.OutputTokens
		}
	} else {
		outputImageTokens = imageUsage.OutputTokens
	}

	// Reported tokens are priced only on a row with a token rate for them. A row priced per image
	// or per pixel prices the image below even when the vendor also reports tokens (fork,
	// TXE-10000: Ark's Seedream answer reports output_tokens, and was priced $0 on its per-image row).
	textRate, imageRate := tieredOutputRate(pricing, totalTokens, tier), tieredImageOutputRate(pricing, totalTokens, tier)
	if (outputTextTokens > 0 || outputImageTokens > 0) && (textRate > 0 || imageRate > 0) {
		return float64(outputTextTokens)*textRate + float64(outputImageTokens)*imageRate
	}

	// The vendor blocked every image (a 200 with content_filter and no data, TXE-6526): nothing
	// was delivered, so neither per-pixel nor per-image pricing applies. Reported tokens were
	// priced above.
	if imageUsage.OutputTokensDetails != nil && imageUsage.OutputTokensDetails.NImages == noOutputImages {
		return 0
	}

	// Per-pixel pricing fallback
	if pricing.OutputCostPerPixel != nil && pixels > 0 {
		numOutputImages := 1
		if imageUsage.OutputTokensDetails != nil && imageUsage.OutputTokensDetails.NImages > 0 {
			numOutputImages = imageUsage.OutputTokensDetails.NImages
		}
		return float64(pixels*numOutputImages) * *pricing.OutputCostPerPixel
	}

	// Fall back to per-image count pricing with size-tier selection
	// TODO: handle premium image flag when it becomes available in imageUsage
	numOutputImages := 1
	if imageUsage.OutputTokensDetails != nil && imageUsage.OutputTokensDetails.NImages > 0 {
		numOutputImages = imageUsage.OutputTokensDetails.NImages
	}
	q := shape.quality
	if q == "" {
		q = "auto"
	}
	// Most specific rate wins: size and inference steps, then joint size+quality, then the
	// resolution tier the request named, then quality-only, then size-only, then the flat
	// per-image rate. A row with none of them leaves the image unpriced, never $0 priced. Ahead
	// of them all, an image made from input images on a row that prices those apart (fork,
	// TXE-9122: Kling Image 2.1 bills image-to-image at twice its text-to-image rate).
	// An image made from two or more input images takes its own rate first (Kling Image 2.1's
	// multi-image route).
	// A long image is priced by its skill and length alone (TXE-9319).
	var perImageRate *float64
	if shape.longSkill != "" {
		perImageRate = longImageRate(pricing, shape)
	}
	if perImageRate == nil && imageUsage.NumInputImages >= 2 {
		perImageRate = pricing.OutputCostPerImageWithMultipleInputImages
	}
	if perImageRate == nil && imageUsage.NumInputImages > 0 {
		perImageRate = pricing.OutputCostPerImageWithInputImages
	}
	if perImageRate == nil {
		perImageRate = imageStepsRate(pricing, shape.steps, pixels)
	}
	if perImageRate == nil {
		perImageRate = imageSizeRatesForQuality(pricing, q).rateForSize(width, height, pixels)
	}
	if perImageRate == nil {
		perImageRate = imageResolutionRate(pricing, shape.resolution)
	}
	if perImageRate == nil {
		perImageRate = imageQualityRate(pricing, q)
	}
	if perImageRate == nil {
		perImageRate = baseImageSizeRates(pricing).rateForSize(width, height, pixels)
	}
	// A size on a row priced by tier and not by size: the tier that size falls in, which is the
	// tier Gemini and Replicate send for it. Reached only when no named tier priced the image.
	if perImageRate == nil {
		perImageRate = imageResolutionRate(pricing, schemas.ImageResolutionTierForSize(shape.size))
	}
	if perImageRate == nil {
		perImageRate = pricing.OutputCostPerImage
	}
	// The vendor's default tier, 1K, on a row priced only by tier (xAI's
	// grok-imagine-image-quality publishes 1K and 2K and nothing else; xAI, Gemini and
	// Replicate's nano-banana all default to 1K): for a request that named no tier, a value
	// that is not one, or a tier of the other family than the row prices. An image the row has
	// any per-image rate for is never left unpriced.
	if perImageRate == nil {
		perImageRate = pricing.OutputCostPerImage1K
	}
	if perImageRate != nil {
		return float64(numOutputImages) * *perImageRate
	}

	return 0
}

// imageResolutionRate returns the per-image rate for the resolution tier the request named
// (fork, TXE-7356), or nil when it named no known tier (schemas.ImageResolutionTier) or the row
// prices no tier of that family. Tiers match case-insensitively, so xAI's "2k" and Gemini's "2K"
// select the same rate. A tier the row does not price takes the next larger tier it does (xAI's
// "1.5k" bills at 2K), never a smaller one, and a tier above every priced one takes the largest:
// a named tier is never left unpriced on a row that prices its family. The K tiers and the pixel
// tiers are separate families and never round into each other.
func imageResolutionRate(pricing *configstoreTables.TableModelPricing, resolution string) *float64 {
	family, size := schemas.ImageResolutionTier(resolution)
	if family == "" {
		return nil
	}
	// Each family's tiers in ascending order, with the rate the row publishes for each.
	sizes := []float64{0.5, 1, 2, 4, 8}
	rates := []*float64{pricing.OutputCostPerImageHalfK, pricing.OutputCostPerImage1K, pricing.OutputCostPerImage2K, pricing.OutputCostPerImage4K, pricing.OutputCostPerImage8K}
	if family == schemas.ImageResolutionTierPixels {
		sizes = []float64{512, 1024, 1536}
		rates = []*float64{pricing.OutputCostPerImageRes512, pricing.OutputCostPerImageRes1024, pricing.OutputCostPerImageRes1536}
	}
	var largest *float64
	for i, rate := range rates {
		if rate == nil {
			continue
		}
		if sizes[i] >= size {
			return rate
		}
		largest = rate
	}
	return largest
}

// imageStepsRate returns the per-image rate for a model priced by inference steps (fork,
// TXE-7356), or nil for a model that is not. Bedrock's Stable Diffusion XL prices 50 or fewer
// steps (_50_steps) apart from more (_max_steps); a request that names no steps runs the
// vendor default of 30, so it takes the 50-step rate. Within that, SDXL 0.9 prices 512x512 or
// smaller (above_512_and_512) apart from anything larger (above_max_and_max), and SDXL 1.0
// publishes one size (above_1024_and_1024) that prices every image it makes. An unknown size
// (the request named none) is the vendor default, 512x512 on SDXL 0.9, so it takes the
// smaller rate.
func imageStepsRate(pricing *configstoreTables.TableModelPricing, steps *int, pixels int) *float64 {
	small, square1024, larger := pricing.OutputCostPerImageAbove512x512Pixels50Steps,
		pricing.OutputCostPerImageAbove1024x1024Pixels50Steps, pricing.OutputCostPerImageAboveMaxPixels50Steps
	if steps != nil && *steps > 50 {
		small, square1024, larger = pricing.OutputCostPerImageAbove512x512PixelsMaxSteps,
			pricing.OutputCostPerImageAbove1024x1024PixelsMaxSteps, pricing.OutputCostPerImageAboveMaxPixelsMaxSteps
	}
	switch {
	case pixels > 512*512 && larger != nil:
		return larger
	case square1024 != nil:
		return square1024
	}
	return small
}

// imageSizeRates holds the per-image output rates for each size threshold:
// either the base set or the set belonging to one image quality.
type imageSizeRates struct {
	above512x512   *float64
	above1024x1024 *float64
	above1024x1536 *float64
	above1536x1024 *float64
	above2048x2048 *float64
	above4096x4096 *float64
	above4MP       *float64
	above8MP       *float64
	above16MP      *float64
	above32MP      *float64
	above64MP      *float64
	// Fork (TXE-7356): the thresholds the quality grids add.
	above1024x768  *float64
	above1024x1792 *float64
	above1792x1024 *float64
	above1920x1080 *float64
	above2560x1440 *float64
	above3840x2160 *float64
}

// rateForSize returns the rate for the largest size threshold the generated
// image meets, or nil when no matching threshold is configured.
//
// Two independent tier families exist because providers publish resolution-based
// pricing in different units: some tier by exact width×height threshold
// (output_cost_per_image_above_<N>x<N>_pixels), others (e.g. Replicate's upscaler
// models) tier by total output megapixels (output_cost_per_image_above_<N>_megapixels).
// A given model is expected to populate only one family; both are checked here,
// interleaved strictly by their actual pixel threshold largest-first — NOT by field
// family — since 4096x4096 (16,777,216px) falls between the 16MP and 32MP megapixel
// thresholds, and 2048x2048 (4,194,304px) falls just above the 4MP threshold.
//
// 1536x1024 and 1024x1536 have identical pixel counts, so they are matched on
// width and height rather than on the total, and are checked ahead of the
// square 1024x1024 threshold that both of them exceed. 1792x1024 and 1024x1792
// are matched the same way (fork, TXE-7356). When a row prices only one
// orientation of such a pair, the other orientation takes that rate: the two
// are the same number of pixels.
//
// The 1920x1080, 2560x1440, 3840x2160 and 1024x768 thresholds (fork, TXE-7356)
// are published for the landscape orientation only and are matched on the
// pixel total, so a portrait image of the same size takes the same rate.
func (r imageSizeRates) rateForSize(width, height, pixels int) *float64 {
	const (
		pixels512x512      = 512 * 512
		pixels1024x768     = 1024 * 768
		pixels1024x1024    = 1024 * 1024
		pixels1920x1080    = 1920 * 1080
		pixels2560x1440    = 2560 * 1440
		pixels2048x2048    = 2048 * 2048
		pixels3840x2160    = 3840 * 2160
		pixels4Megapixels  = 4_000_000
		pixels4096x4096    = 4096 * 4096
		pixels8Megapixels  = 8_000_000
		pixels16Megapixels = 16_000_000
		pixels32Megapixels = 32_000_000
		pixels64Megapixels = 64_000_000
	)
	switch {
	case pixels >= pixels64Megapixels && r.above64MP != nil:
		return r.above64MP
	case pixels >= pixels32Megapixels && r.above32MP != nil:
		return r.above32MP
	case pixels >= pixels4096x4096 && r.above4096x4096 != nil:
		return r.above4096x4096
	case pixels >= pixels16Megapixels && r.above16MP != nil:
		return r.above16MP
	case pixels >= pixels3840x2160 && r.above3840x2160 != nil:
		return r.above3840x2160
	case pixels >= pixels8Megapixels && r.above8MP != nil:
		return r.above8MP
	case pixels >= pixels2048x2048 && r.above2048x2048 != nil:
		return r.above2048x2048
	case pixels >= pixels4Megapixels && r.above4MP != nil:
		return r.above4MP
	case pixels >= pixels2560x1440 && r.above2560x1440 != nil:
		return r.above2560x1440
	case pixels >= pixels1920x1080 && r.above1920x1080 != nil:
		return r.above1920x1080
	}
	if rate := orientedSizeRate(width, height, 1792, 1024, r.above1792x1024, r.above1024x1792); rate != nil {
		return rate
	}
	if rate := orientedSizeRate(width, height, 1536, 1024, r.above1536x1024, r.above1024x1536); rate != nil {
		return rate
	}
	switch {
	case pixels >= pixels1024x1024 && r.above1024x1024 != nil:
		return r.above1024x1024
	case pixels >= pixels1024x768 && r.above1024x768 != nil:
		return r.above1024x768
	case pixels >= pixels512x512 && r.above512x512 != nil:
		return r.above512x512
	}
	return nil
}

// orientedSizeRate returns the rate for an image at or above long x short in either
// orientation: the landscape rate for a landscape image and the portrait rate for a portrait
// one, or the one orientation the row prices when it prices only one. Nil when the image is
// below the threshold in both orientations or the row prices neither.
func orientedSizeRate(width, height, long, short int, landscape, portrait *float64) *float64 {
	landscapeFits := width >= long && height >= short
	portraitFits := width >= short && height >= long
	switch {
	case landscapeFits && landscape != nil:
		return landscape
	case portraitFits && portrait != nil:
		return portrait
	case !landscapeFits && !portraitFits:
		return nil
	case landscape != nil:
		return landscape
	}
	return portrait
}

// baseImageSizeRates collects the size-threshold rates that apply regardless of
// the requested image quality.
func baseImageSizeRates(pricing *configstoreTables.TableModelPricing) imageSizeRates {
	return imageSizeRates{
		above512x512:   pricing.OutputCostPerImageAbove512x512Pixels,
		above1024x1024: pricing.OutputCostPerImageAbove1024x1024Pixels,
		above1024x1536: pricing.OutputCostPerImageAbove1024x1536Pixels,
		above1536x1024: pricing.OutputCostPerImageAbove1536x1024Pixels,
		above2048x2048: pricing.OutputCostPerImageAbove2048x2048Pixels,
		above4096x4096: pricing.OutputCostPerImageAbove4096x4096Pixels,
		above4MP:       pricing.OutputCostPerImageAbove4Megapixels,
		above8MP:       pricing.OutputCostPerImageAbove8Megapixels,
		above16MP:      pricing.OutputCostPerImageAbove16Megapixels,
		above32MP:      pricing.OutputCostPerImageAbove32Megapixels,
		above64MP:      pricing.OutputCostPerImageAbove64Megapixels,
	}
}

// imageSizeRatesForQuality collects the size-threshold rates that apply only to
// the given image quality. Returns the zero set for a quality that has no
// size-specific rates.
func imageSizeRatesForQuality(pricing *configstoreTables.TableModelPricing, quality string) imageSizeRates {
	switch quality {
	case "low":
		return imageSizeRates{
			above1024x768:  pricing.OutputCostPerImageAbove1024x768PixelsLowQuality,
			above1024x1024: pricing.OutputCostPerImageAbove1024x1024PixelsLowQuality,
			above1024x1536: pricing.OutputCostPerImageAbove1024x1536PixelsLowQuality,
			above1536x1024: pricing.OutputCostPerImageAbove1536x1024PixelsLowQuality,
			above1920x1080: pricing.OutputCostPerImageAbove1920x1080PixelsLowQuality,
			above2560x1440: pricing.OutputCostPerImageAbove2560x1440PixelsLowQuality,
			above3840x2160: pricing.OutputCostPerImageAbove3840x2160PixelsLowQuality,
		}
	case "medium":
		return imageSizeRates{
			above1024x768:  pricing.OutputCostPerImageAbove1024x768PixelsMediumQuality,
			above1024x1024: pricing.OutputCostPerImageAbove1024x1024PixelsMediumQuality,
			above1024x1536: pricing.OutputCostPerImageAbove1024x1536PixelsMediumQuality,
			above1536x1024: pricing.OutputCostPerImageAbove1536x1024PixelsMediumQuality,
			above1920x1080: pricing.OutputCostPerImageAbove1920x1080PixelsMediumQuality,
			above2560x1440: pricing.OutputCostPerImageAbove2560x1440PixelsMediumQuality,
			above3840x2160: pricing.OutputCostPerImageAbove3840x2160PixelsMediumQuality,
		}
	case "high":
		return imageSizeRates{
			above1024x768:  pricing.OutputCostPerImageAbove1024x768PixelsHighQuality,
			above1024x1024: pricing.OutputCostPerImageAbove1024x1024PixelsHighQuality,
			above1024x1536: pricing.OutputCostPerImageAbove1024x1536PixelsHighQuality,
			above1536x1024: pricing.OutputCostPerImageAbove1536x1024PixelsHighQuality,
			above1920x1080: pricing.OutputCostPerImageAbove1920x1080PixelsHighQuality,
			above2560x1440: pricing.OutputCostPerImageAbove2560x1440PixelsHighQuality,
			above3840x2160: pricing.OutputCostPerImageAbove3840x2160PixelsHighQuality,
		}
	case "standard":
		return imageSizeRates{
			above1024x1024: pricing.OutputCostPerImageAbove1024x1024PixelsStandardQuality,
			above1024x1536: pricing.OutputCostPerImageAbove1024x1536PixelsStandardQuality,
			above1536x1024: pricing.OutputCostPerImageAbove1536x1024PixelsStandardQuality,
			above1024x1792: pricing.OutputCostPerImageAbove1024x1792PixelsStandardQuality,
			above1792x1024: pricing.OutputCostPerImageAbove1792x1024PixelsStandardQuality,
		}
	case "hd":
		return imageSizeRates{
			above1024x1024: pricing.OutputCostPerImageAbove1024x1024PixelsHDQuality,
			above1024x1792: pricing.OutputCostPerImageAbove1024x1792PixelsHDQuality,
			above1792x1024: pricing.OutputCostPerImageAbove1792x1024PixelsHDQuality,
		}
	case "xhigh":
		return imageSizeRates{
			above1024x768:  pricing.OutputCostPerImageAbove1024x768PixelsXHighQuality,
			above1024x1024: pricing.OutputCostPerImageAbove1024x1024PixelsXHighQuality,
			above1024x1536: pricing.OutputCostPerImageAbove1024x1536PixelsXHighQuality,
			above1920x1080: pricing.OutputCostPerImageAbove1920x1080PixelsXHighQuality,
			above2560x1440: pricing.OutputCostPerImageAbove2560x1440PixelsXHighQuality,
			above3840x2160: pricing.OutputCostPerImageAbove3840x2160PixelsXHighQuality,
		}
	case "max":
		return imageSizeRates{
			above1024x768:  pricing.OutputCostPerImageAbove1024x768PixelsMaxQuality,
			above1024x1024: pricing.OutputCostPerImageAbove1024x1024PixelsMaxQuality,
			above1024x1536: pricing.OutputCostPerImageAbove1024x1536PixelsMaxQuality,
			above1920x1080: pricing.OutputCostPerImageAbove1920x1080PixelsMaxQuality,
			above2560x1440: pricing.OutputCostPerImageAbove2560x1440PixelsMaxQuality,
			above3840x2160: pricing.OutputCostPerImageAbove3840x2160PixelsMaxQuality,
		}
	}
	return imageSizeRates{}
}

// imageQualityRate returns the quality-only per-image rate, independent of the
// generated image's size. "standard" has no quality-only rate upstream.
func imageQualityRate(pricing *configstoreTables.TableModelPricing, quality string) *float64 {
	switch quality {
	case "low":
		return pricing.OutputCostPerImageLowQuality
	case "medium":
		return pricing.OutputCostPerImageMediumQuality
	case "high":
		return pricing.OutputCostPerImageHighQuality
	case "auto":
		return pricing.OutputCostPerImageAutoQuality
	}
	return nil
}

// videoJob is what a video job says about itself beyond its size, length and audio, that a
// rate is chosen by (fork, TXE-7357).
type videoJob struct {
	mode         string // Kling's generation mode: "pro", or "standard" ("std")
	videoInput   bool   // the job took a video as input
	outputTokens *int   // output video tokens the vendor reported
	inputTokens  *int   // input tokens the vendor reported, all modalities (Gemini Omni; fork, TXE-9111)
	// inputVideoRateExempt is true for a generation on a provider whose vendor takes no video
	// input (videoInputRateApplies): it owes no input_cost_per_video_per_second (fork, TXE-7351).
	// The zero value charges the rate.
	inputVideoRateExempt bool
	// inputImages is how many images the job sent the vendor as input (first frame, last frame,
	// reference images). Those beyond the row's free_input_images are billed at
	// input_cost_per_image (fork, TXE-7409).
	inputImages int
	// hdr, voice and inputSeconds choose Kling's price variants (fork, TXE-9110): the job renders
	// HDR, cites a voice reference, and the input video seconds the vendor reported.
	hdr          bool
	voice        bool
	inputSeconds float64
}

// computeVideoCost handles video generation, remix and edit requests.
// Input and output are calculated independently, tokens first, then a per-second fallback.
//
// The per-second input fallback (input_cost_per_video_per_second) is charged on videoSeconds
// unless job.inputVideoRateExempt (fork, TXE-7351).
//
// Input, most specific first: the prompt tokens of the usage; the input tokens the vendor
// reported on the job, on a row with an input token rate (Gemini Omni counts its text, image and
// video inputs in tokens; fork, TXE-9111); otherwise the per-second input-video rate and the
// input images. A job priced by tokens has its input images in those tokens. Any other job pays
// input_cost_per_image for each input image beyond the row's free_input_images (fork, TXE-7409):
// MiniMax-H3 charges 0.04 per image beyond the first five.
//
// Output, most specific first (fork, TXE-7357): the output video tokens the vendor reported,
// on a model priced per video token (Seedance, Gemini Omni); completion tokens; a per-clip
// price for the clip's resolution and length (MiniMax Hailuo 768p 6s); the per-second rate
// (see videoJobOutputPerSecondRate), plus the band's HDR surcharge for a job that renders HDR;
// a flat price per clip. A job with no length is priced only by tokens or a clip price, and is
// unpriced otherwise.
//
// A row with input_video_minimum_billed_seconds_per_output_second also bills a job with a video
// input for its input seconds (videoInputSecondsCost, fork, TXE-9110).
func computeVideoCost(pricing *configstoreTables.TableModelPricing, usage *schemas.BifrostLLMUsage, videoSeconds *int, videoSize string, videoCount int, audio bool, job videoJob, tier serviceTier) *schemas.BifrostCost {
	tierTokens := inputTierTokens(usage)
	band := videoResolutionBand(videoSize)

	inputCost := 0.0
	switch {
	case usage != nil && usage.PromptTokens > 0:
		inputCost = float64(usage.PromptTokens) * tieredInputRate(pricing, tierTokens, tier)
	case job.inputTokens != nil && *job.inputTokens > 0 && tieredInputRate(pricing, *job.inputTokens, tier) > 0:
		inputCost = float64(*job.inputTokens) * tieredInputRate(pricing, *job.inputTokens, tier)
	default:
		if !job.inputVideoRateExempt && videoSeconds != nil && *videoSeconds > 0 {
			if rate := tieredVideoInputPerSecondRate(pricing, tierTokens); rate > 0 {
				inputCost = float64(*videoSeconds) * rate
			}
		}
		inputCost += inputImageCost(pricing, job.inputImages)
		inputCost += videoInputSecondsCost(pricing, band, videoSeconds, job)
	}

	// Output: video tokens, then completion tokens, then a clip price or the per-second rate.
	// Seconds is one clip's duration, and a single job can return several clips (Veo's
	// sampleCount). Count is 0 on a job that has not produced its outputs yet, which still
	// owes one clip's worth rather than nothing.
	clips := float64(max(1, videoCount))
	outputCost := 0.0
	switch {
	case job.outputTokens != nil && *job.outputTokens > 0 && pricing.OutputCostPerVideoToken != nil:
		// The vendor's token count covers the whole job, every clip included.
		outputCost = float64(*job.outputTokens) * *pricing.OutputCostPerVideoToken
	case usage != nil && usage.CompletionTokens > 0:
		outputCost = float64(usage.CompletionTokens) * tieredOutputRate(pricing, tierTokens, tier)
	default:
		if rate := videoClipRate(pricing, band, videoSeconds); rate != nil {
			outputCost = *rate * clips
		} else if perSecond := videoJobOutputPerSecondRate(pricing, band, audio, job); videoSeconds != nil && *videoSeconds > 0 && perSecond > 0 {
			outputCost = float64(*videoSeconds) * (perSecond + videoHDRRate(pricing, band, job)) * clips
		} else if pricing.OutputCostPerVideo != nil {
			outputCost = *pricing.OutputCostPerVideo * clips
		}
	}

	return newInputOutputCost(inputCost, outputCost)
}

// videoInputSecondsCost is the charge for a job's input video on a row that bills it by
// input_video_minimum_billed_seconds_per_output_second (fork, TXE-9110): the band's video-input
// rate for the input seconds the vendor reported, counted as no fewer than that many per output
// second. Kling 4.0 sets 1: an input no longer than the output is billed as long as the output, so
// the job pays for output × 2; a longer input is billed as it is, for input + output. A job whose
// input seconds are not reported yet is held to that minimum. Any other row, and a job with no
// video input, owes nothing here.
func videoInputSecondsCost(pricing *configstoreTables.TableModelPricing, band int, videoSeconds *int, job videoJob) float64 {
	minimum := pricing.InputVideoMinimumBilledSecondsPerOutputSecond
	if minimum == nil || !job.videoInput || videoSeconds == nil || *videoSeconds <= 0 {
		return 0
	}
	rate := videoInputBandRate(pricing, band)
	if rate == nil {
		return 0
	}
	return max(job.inputSeconds, *minimum*float64(*videoSeconds)) * *rate
}

// videoHDRRate is the per-second HDR surcharge of a job that renders HDR at the band, or 0 (fork,
// TXE-9110; Kling 4.0 at 1080p and 4K).
func videoHDRRate(pricing *configstoreTables.TableModelPricing, band int, job videoJob) float64 {
	if !job.hdr {
		return 0
	}
	var rate *float64
	switch band {
	case 1080:
		rate = pricing.OutputCostPerVideoPerSecond1080pHDR
	case 2160:
		rate = pricing.OutputCostPerVideoPerSecond4kHDR
	}
	if rate == nil {
		return 0
	}
	return *rate
}

// inputImageCost is the charge for the input images of a video job (fork, TXE-7409) or an image
// request priced per input image (fork, TXE-9111: Seedream 5.0 Pro's first reference image is
// free): input_cost_per_image for each image beyond free_input_images. A row with no free
// allowance charges every image; a row with no image rate charges none.
func inputImageCost(pricing *configstoreTables.TableModelPricing, images int) float64 {
	if images <= 0 || pricing.InputCostPerImage == nil || *pricing.InputCostPerImage <= 0 {
		return 0
	}
	free := 0
	if pricing.FreeInputImages != nil && *pricing.FreeInputImages > 0 {
		free = int(math.Floor(*pricing.FreeInputImages))
	}
	if images <= free {
		return 0
	}
	return float64(images-free) * *pricing.InputCostPerImage
}

// videoClipRate returns the price of one clip of the given resolution band and length
// (fork, TXE-7357), or nil when the model publishes none for it. MiniMax Hailuo prices a clip,
// not a second: 768p 6s, 768p 10s and 1080p 6s, the only combinations it renders. A length
// or band it does not publish takes no clip price, so it falls through to the per-second and
// flat rates rather than to the nearest clip.
func videoClipRate(pricing *configstoreTables.TableModelPricing, band int, seconds *int) *float64 {
	if seconds == nil {
		return nil
	}
	switch {
	case band == 768 && *seconds == 6:
		return pricing.OutputCostPerVideo768p6s
	case band == 768 && *seconds == 10:
		return pricing.OutputCostPerVideo768p10s
	case band == 1080 && *seconds == 6:
		return pricing.OutputCostPerVideo1080p6s
	}
	return nil
}

// videoJobOutputPerSecondRate is videoOutputPerSecondRate for a job with a mode or a video
// input (fork, TXE-7357), most specific first:
//   - a job with a video input takes its band's video-input rate (Seedance 2.0 720p is 0.18
//     without and 0.22 with a video input);
//   - then the band's rate, with audio or not, as videoOutputPerSecondRate chooses it;
//   - then the mode's rate (Kling v3 pro is 0.224, standard 0.168), with audio or not;
//   - then the unbanded rate.
//
// A band rate wins over the mode's because the band is the rendered resolution, which upstream
// prices on its own (Kling v3 4K is 0.42 in either mode).
func videoJobOutputPerSecondRate(pricing *configstoreTables.TableModelPricing, band int, audio bool, job videoJob) float64 {
	// Kling 2.6 prices a 1080p job with audio that cites a voice reference above one that does not
	// (fork, TXE-9110).
	if job.voice && audio && band == 1080 && pricing.OutputCostPerVideoPerSecond1080pAudioVoice != nil {
		return *pricing.OutputCostPerVideoPerSecond1080pAudioVoice
	}
	if job.videoInput {
		if rate := videoInputBandRate(pricing, band); rate != nil {
			return *rate
		}
	}
	if rate := videoBandRate(pricing, band, audio); rate != nil {
		return *rate
	}
	if rate := videoModeRate(pricing, job.mode, audio); rate != nil {
		return *rate
	}
	return videoOutputPerSecondRate(pricing, "", audio)
}

// videoInputBandRate is a band's per-second rate for a job with a video input, or nil.
func videoInputBandRate(pricing *configstoreTables.TableModelPricing, band int) *float64 {
	switch band {
	case 480:
		return pricing.OutputCostPerVideoPerSecond480pVideoIn
	case 720:
		return pricing.OutputCostPerVideoPerSecond720pVideoIn
	case 1080:
		return pricing.OutputCostPerVideoPerSecond1080pVideoIn
	case 2160:
		return pricing.OutputCostPerVideoPerSecond4kVideoIn
	}
	return nil
}

// videoModeRate is a generation mode's per-second rate, with audio when the job has it and the
// model publishes one, or nil. Kling names its modes "pro" and "std"; Replicate's Kling takes
// "standard". A job that names no mode takes the unbanded rate, which upstream publishes at the
// default mode's price (Kling v3: standard, 0.168). A mode named but not recognized fails
// closed: it takes the dearer of the two mode rates, never the cheaper one.
func videoModeRate(pricing *configstoreTables.TableModelPricing, mode string, audio bool) *float64 {
	pick := func(silent, withAudio *float64) *float64 {
		if audio && withAudio != nil {
			return withAudio
		}
		return silent
	}
	pro := pick(pricing.OutputCostPerVideoPerSecondPro, pricing.OutputCostPerVideoPerSecondProAudio)
	standard := pick(pricing.OutputCostPerVideoPerSecondStandard, pricing.OutputCostPerVideoPerSecondStandardAudio)
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "":
		return nil
	case "pro":
		return pro
	case "standard", "std":
		return standard
	}
	switch {
	case pro == nil:
		return standard
	case standard == nil || *pro >= *standard:
		return pro
	}
	return standard
}

// videoOutputPerSecondRate returns the per-second output rate for a generated video,
// preferring the band matching its resolution.
//
// Providers publish a distinct rate per output resolution — sora-2-pro is $0.30/s at
// 720p but $0.70/s at 1080p, Veo 3.1 is $0.40/s at 720p/1080p and $0.60/s at 4K — which
// the single unbanded rate cannot express.
//
// Bands match exactly on the short edge rather than at-or-above: an unlisted resolution
// falls back to the unbanded rate instead of rounding up into a more expensive band, so a
// 480p clip is never billed at the 720p rate.
//
// A job with generated audio takes its band's audio rate first (fork, TXE-7306): upstream
// publishes one where the vendor bills audio on top (pixverse-v6 720p is 0.09 silent and 0.12
// with audio). Upstream has no unbanded audio rate, so a band with no audio rate, or a size
// that names no band, falls back to the silent rates below.
//
// Each silent band has up to two keys. The fork's output_cost_per_video_per_second_<band> is
// read first, then upstream's output_cost_per_second_<band> (TXE-7349); either beats both
// unbanded rates, so a model is billed at its unbanded rate only when it publishes no band for
// the resolution.
func videoOutputPerSecondRate(pricing *configstoreTables.TableModelPricing, size string, audio bool) float64 {
	if rate := videoBandRate(pricing, videoResolutionBand(size), audio); rate != nil {
		return *rate
	}
	if pricing.OutputCostPerVideoPerSecond != nil {
		return *pricing.OutputCostPerVideoPerSecond
	}
	if pricing.OutputCostPerSecond != nil {
		return *pricing.OutputCostPerSecond
	}
	return 0
}

// videoBandRate is a resolution band's per-second rate, its with-audio rate first for a job
// with audio, or nil when the model publishes neither for the band (or the size names none).
func videoBandRate(pricing *configstoreTables.TableModelPricing, band int, audio bool) *float64 {
	if audio {
		if rate := videoAudioBandRate(pricing, band); rate != nil {
			return rate
		}
	}
	// Each silent band has up to two keys: the fork's output_cost_per_video_per_second_<band>
	// first, then upstream's output_cost_per_second_<band> (TXE-7349).
	var bandRates []*float64
	switch band {
	case 360:
		bandRates = []*float64{pricing.OutputCostPerVideoPerSecond360p}
	case 540:
		bandRates = []*float64{pricing.OutputCostPerVideoPerSecond540p}
	case 480:
		bandRates = []*float64{pricing.OutputCostPerVideoPerSecond480p, pricing.OutputCostPerSecond480p}
	case 720:
		bandRates = []*float64{pricing.OutputCostPerVideoPerSecond720p, pricing.OutputCostPerSecond720p}
	case 768:
		bandRates = []*float64{pricing.OutputCostPerSecond768p}
	case 1024:
		bandRates = []*float64{pricing.OutputCostPerVideoPerSecond1024p}
	case 1080:
		bandRates = []*float64{pricing.OutputCostPerVideoPerSecond1080p, pricing.OutputCostPerSecond1080p}
	case 1440:
		bandRates = []*float64{pricing.OutputCostPerSecond2k}
	case 2160:
		bandRates = []*float64{pricing.OutputCostPerVideoPerSecond4k, pricing.OutputCostPerSecond4k}
	}
	for _, rate := range bandRates {
		if rate != nil {
			return rate
		}
	}
	return nil
}

// videoAudioBandRate is the with-audio per-second rate of a resolution band, or nil when the
// model publishes none for it.
func videoAudioBandRate(pricing *configstoreTables.TableModelPricing, band int) *float64 {
	switch band {
	case 360:
		return pricing.OutputCostPerVideoPerSecond360pAudio
	case 540:
		return pricing.OutputCostPerVideoPerSecond540pAudio
	case 720:
		return pricing.OutputCostPerVideoPerSecond720pAudio
	case 1080:
		return pricing.OutputCostPerVideoPerSecond1080pAudio
	case 2160:
		return pricing.OutputCostPerVideoPerSecond4kAudio
	}
	return nil
}

// VideoAudioDefault is what a video provider does when a create does not say whether to
// generate audio, and the vendor page that says so.
type VideoAudioDefault struct {
	On     bool
	Source string
}

// VideoAudioDefaults is each video provider's audio default (fork, TXE-7306). A job whose create
// does not say is priced at the with-audio rate when its vendor renders audio by default, since
// that is what the vendor bills. Where a vendor documents no default, the entry is on: pricing a
// default-audio job at the silent rate would charge the key less than the vendor bills.
// TestEveryVideoProviderHasAnAudioDefault (framework/jobaccounting) fails when a provider in
// videoProviders has no entry. Sources were read on 14 Nov 2026.
var VideoAudioDefaults = map[schemas.ModelProvider]VideoAudioDefault{
	schemas.Runway:     {On: true, Source: "docs.dev.runwayml.com/guides/pricing: \"audio defaults to true\"; veo3.1 is $0.20/s silent and $0.40/s with audio"},
	schemas.Replicate:  {On: true, Source: "the converter sends no audio flag, so the model's default applies; replicate.com/google/veo-3.1 generate_audio defaults to true"},
	schemas.OpenAI:     {On: true, Source: "developers.openai.com/api/docs/models/sora-2: every Sora video has synced audio, and there is no silent price"},
	schemas.Gemini:     {On: true, Source: "aistudio.google.com/docs/pricing: Gemini Omni video has native audio at one price; Veo on the Gemini API is shut down (aistudio.google.com/docs/deprecations)"},
	schemas.Vertex:     {On: true, Source: "no default documented on the Vertex Veo pages; Veo 3 renders sound, so an unstated flag is priced with audio"},
	schemas.Kling:      {On: false, Source: "kling.ai/document-api/api/video/* (read 2026-11-30): settings.audio \"Default to off\" on Kling 3.0, 3.0 Omni, O1 and 2.6, the models priced apart with and without audio; 4.0, 4.0 Flash, 3.0 Turbo and 2.5 Turbo have one price whatever the audio"},
	schemas.DashScope:  {On: true, Source: "no default documented (alibabacloud.com/help/en/model-studio/model-pricing: wan2.6-i2v-flash 720P $0.025/s silent, $0.05/s with audio); priced with audio"},
	schemas.MiniMax:    {On: true, Source: "platform.minimax.io/docs/guides/pricing: one price whatever the audio setting"},
	schemas.BytePlus:   {On: true, Source: "ai.byteplus.com/ark/region:ap-southeast-1/docs/model-pricing: Seedance 2.x is priced per video token with no audio split"},
	schemas.Volcengine: {On: true, Source: "ai.byteplus.com/ark/region:ap-southeast-1/docs/model-pricing: VolcEngine Ark serves the same Seedance models, read through byteplus's converter (TXE-7493); VolcEngine's own pricing page not yet checked"},
	schemas.ModelArk:   {On: true, Source: "ai.byteplus.com/ark/region:ap-southeast-1/docs/model-pricing: ModelArk serves BytePlus's Seedance, priced per video token with no audio split"},
	schemas.XAI:        {On: true, Source: "the retrieve reports the bill itself (usage.cost_in_usd_ticks), which covers audio"},
	schemas.BFL:        {On: true, Source: "the query reports BFL's settled cost (usage.cost, TXE-7297), which covers generate_audio"},
	schemas.Runware:    {On: true, Source: "the task reports its own cost, which covers audio"},
	schemas.Azure:      {On: true, Source: "Azure serves OpenAI's Sora 2 (developers.openai.com/api/docs/models/sora-2: every Sora 2 video has synced audio, with no silent price); first-generation sora renders no audio and has no with-audio rate, so the flag never selects one for it (TXE-7054)"},
}

// VideoPricedWithAudio reports whether a video job is priced at a with-audio rate: the create's
// audio flag when it gave one, otherwise its provider's default (VideoAudioDefaults). A provider
// with no entry is priced with audio, never below what a default-audio vendor bills.
func VideoPricedWithAudio(provider schemas.ModelProvider, audio *bool) bool {
	if audio != nil {
		return *audio
	}
	if def, ok := VideoAudioDefaults[provider]; ok {
		return def.On
	}
	return true
}

// videoResolutionBand returns the short edge of a "WxH" size, which is the number
// providers name their resolution tiers after ("1920x1080" and "1080x1920" are both
// 1080p). It also reads a tier label ("480p", "768P", "2K", "4k"), which is how Veo,
// Wan 2.7+ and MiniMax take a resolution instead of a size (TXE-7349). Returns 0 when
// the size is absent or malformed.
func videoResolutionBand(size string) int {
	if width, height := parseImageDimensions(size); width > 0 && height > 0 {
		return min(width, height)
	}
	if size == "" {
		return 0
	}
	// The spellings providers document are in the map as written, so the common case
	// neither trims nor lowercases (each would allocate on a hit).
	if edge, ok := videoResolutionTierEdges[size]; ok {
		return edge
	}
	return videoResolutionTierEdges[strings.ToLower(strings.TrimSpace(size))]
}

// videoResolutionTierEdges maps a resolution tier label to the short edge its band is
// keyed on. 2K is 2560x1440, the short edge MiniMax documents for its 2K tier
// (core/providers/minimax miniMaxVideoShortEdges); 4K is 3840x2160.
var videoResolutionTierEdges = map[string]int{
	"360p": 360, "360P": 360,
	"480p": 480, "480P": 480,
	"540p": 540, "540P": 540,
	"720p": 720, "720P": 720,
	"768p": 768, "768P": 768,
	"1024p": 1024, "1024P": 1024,
	"1080p": 1080, "1080P": 1080,
	"2k": 1440, "2K": 1440, "1440p": 1440, "1440P": 1440,
	"4k": 2160, "4K": 2160, "2160p": 2160, "2160P": 2160,
}

// guardrailRateSet is the eight per-unit rates of a provider-side guardrail (fork, TXE-7365).
type guardrailRateSet struct {
	content, contentImage, topic, word, sensitive, sensitiveFree, grounding, reasoning *float64
}

func guardrailRatesOf(p *configstoreTables.TableModelPricing) (guardrailRateSet, bool) {
	r := guardrailRateSet{
		p.GuardrailCostPerContentPolicyUnit, p.GuardrailCostPerContentPolicyImageUnit,
		p.GuardrailCostPerTopicPolicyUnit, p.GuardrailCostPerWordPolicyUnit,
		p.GuardrailCostPerSensitiveInformationPolicyUnit, p.GuardrailCostPerSensitiveInformationPolicyFreeUnit,
		p.GuardrailCostPerContextualGroundingPolicyUnit, p.GuardrailCostPerAutomatedReasoningPolicyUnit,
	}
	return r, r != guardrailRateSet{}
}

// orElse returns r with every rate it leaves unset taken from fallback. A rate r sets, an explicit
// zero included, is kept.
func (r guardrailRateSet) orElse(fallback guardrailRateSet) guardrailRateSet {
	pick := func(own, other *float64) *float64 {
		if own != nil {
			return own
		}
		return other
	}
	return guardrailRateSet{
		pick(r.content, fallback.content), pick(r.contentImage, fallback.contentImage),
		pick(r.topic, fallback.topic), pick(r.word, fallback.word),
		pick(r.sensitive, fallback.sensitive), pick(r.sensitiveFree, fallback.sensitiveFree),
		pick(r.grounding, fallback.grounding), pick(r.reasoning, fallback.reasoning),
	}
}

// guardrailUnitRates returns the per-unit rates of a provider-side guardrail for a request, rate by
// rate: the request model's own row where it sets one (a pricing override, which may set only some
// of the eight), else the provider's guardrails row, which upstream publishes as bedrock/guardrails
// (mode "guardrail"). A partial override therefore changes only the rates it names; every unit
// kind it leaves out is still charged at the provider's rate, never at nothing. Only the eight rate
// pointers are copied out of the store, under its read lock.
func (s *Store) guardrailUnitRates(pricing *configstoreTables.TableModelPricing, provider string) (guardrailRateSet, bool) {
	var own guardrailRateSet
	if pricing != nil {
		own, _ = guardrailRatesOf(pricing)
	}
	s.mu.RLock()
	row, ok := s.pricingData[makeKey("guardrails", normalizeProvider(provider), "guardrail")]
	var providerRates guardrailRateSet
	if ok {
		providerRates, _ = guardrailRatesOf(&row)
	}
	s.mu.RUnlock()
	rates := own.orElse(providerRates)
	return rates, rates != guardrailRateSet{}
}

// addProviderGuardrailCost adds the charge for the policy units a provider-side guardrail consumed
// (usage.guardrail_units; Bedrock Guardrails, fork TXE-7365), each kind of unit at its own rate. It is
// a separate charge from the request's tokens, so it lands on the additional side as guardrail cost.
func (s *Store) addProviderGuardrailCost(cost *schemas.BifrostCost, pricing *configstoreTables.TableModelPricing, provider string, usage *schemas.BifrostLLMUsage) *schemas.BifrostCost {
	if usage == nil || usage.GuardrailUnits == nil {
		return cost
	}
	rates, ok := s.guardrailUnitRates(pricing, provider)
	if !ok {
		return cost
	}
	u := usage.GuardrailUnits
	charge := 0.0
	for _, term := range [...]struct {
		units int64
		rate  *float64
	}{
		{u.ContentPolicyUnits, rates.content},
		{u.ContentPolicyImageUnits, rates.contentImage},
		{u.TopicPolicyUnits, rates.topic},
		{u.WordPolicyUnits, rates.word},
		{u.SensitiveInformationPolicyUnits, rates.sensitive},
		{u.SensitiveInformationPolicyFreeUnits, rates.sensitiveFree},
		{u.ContextualGroundingPolicyUnits, rates.grounding},
		{u.AutomatedReasoningPolicyUnits, rates.reasoning},
	} {
		if term.rate != nil && term.units > 0 {
			charge += float64(term.units) * *term.rate
		}
	}
	if charge <= 0 {
		return cost
	}
	if cost == nil {
		cost = &schemas.BifrostCost{}
	}
	if cost.AdditionalCostDetails == nil {
		cost.AdditionalCostDetails = &schemas.AdditionalCostDetails{}
	}
	cost.AdditionalCost += charge
	cost.AdditionalCostDetails.GuardrailCost += charge
	cost.TotalCost += charge
	return cost
}

// realtimeDurationOnly reports a realtime turn whose usage is a duration and no token counts
// (fork, TXE-7367).
func realtimeDurationOnly(input costInput) bool {
	if input.audioSeconds == nil || *input.audioSeconds <= 0 {
		return false
	}
	return input.usage == nil || (input.usage.PromptTokens == 0 && input.usage.CompletionTokens == 0)
}

// computeLiveCost bills GPT Live voice duration: session seconds × input_cost_per_second.
// Backend model tokens are priced separately as Responses usage.
func computeLiveCost(pricing *configstoreTables.TableModelPricing, seconds *float64) *schemas.BifrostCost {
	if seconds == nil || *seconds <= 0 || pricing.InputCostPerSecond == nil {
		return nil
	}
	cost := *seconds * *pricing.InputCostPerSecond
	return newInputOutputCostWithDetails(cost, 0, &schemas.InputCostDetails{AudioCost: cost}, nil)
}

// computeOCRCost handles OCR requests, billing per page processed.
// ocr_cost_per_page covers base processing; annotation_cost_per_page is added when set.
func computeOCRCost(pricing *configstoreTables.TableModelPricing, ocrProcessedPages *int, ocrIsAnnotated *bool) *schemas.BifrostCost {
	if ocrProcessedPages == nil {
		return nil
	}
	pages := float64(*ocrProcessedPages)
	cost := 0.0
	if pricing.OCRCostPerPage != nil {
		cost += pages * *pricing.OCRCostPerPage
	}
	if ocrIsAnnotated != nil && *ocrIsAnnotated && pricing.AnnotationCostPerPage != nil {
		cost += pages * *pricing.AnnotationCostPerPage
	}
	// OCR is billed per page, not per input/output token, so the flat charge
	// folds onto the input side as a request cost.
	return totalOnlyCost(cost)
}

// totalOnlyCost wraps a non-token-based cost (per-page, per-session) into a
// BifrostCost, folding it onto the input side as a flat request cost, or nil
// when there is nothing to record.
func totalOnlyCost(c float64) *schemas.BifrostCost {
	if c == 0 {
		return nil
	}
	return &schemas.BifrostCost{
		InputCost:        c,
		InputCostDetails: &schemas.InputCostDetails{RequestCost: c},
		TotalCost:        c,
	}
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// tierFromResponse builds a serviceTier from a response's billing-relevant
// fields: the OpenAI service_tier (priority/fast/flex/ultrafast) and the Anthropic
// speed (fast mode). Both are served values: OpenAI echoes service_tier "default"
// when it downgrades a Fast request to standard speed, and Anthropic echoes
// speed "standard" when fast mode was stripped or fell back, so either way a
// downgraded request bills at standard rates.
//
// OpenAI service_tier "fast" is the Priority tier renamed on 2026-07-30; the two
// values are interchangeable on the wire and share the priority pricing columns.
// It is unrelated to the Anthropic speed "fast" flag (isFast), which selects the
// flat *Fast columns.
func tierFromResponse(s *schemas.BifrostServiceTier, speed *string, inferenceGeo *string) serviceTier {
	var tier serviceTier
	if s != nil {
		switch *s {
		case schemas.BifrostServiceTierPriority, schemas.BifrostServiceTierFast:
			tier.isPriority = true
		case schemas.BifrostServiceTierFlex:
			tier.isFlex = true
		case schemas.BifrostServiceTierUltrafast:
			tier.isUltrafast = true
		}
	}
	tier.isFast = speed != nil && *speed == "fast"
	tier.inferenceGeoUS = inferenceGeo != nil && strings.EqualFold(*inferenceGeo, "us")
	return tier
}

// tieredInputRate returns the effective per-token input rate based on total token count.
// Flex and ultrafast have their own >272k rates. Priority-specific tier rates are preferred where available.
func tieredInputRate(pricing *configstoreTables.TableModelPricing, totalTokens int, tier serviceTier) float64 {
	// Fast mode (Anthropic) is a flat rate across the full context window — it
	// takes precedence over the token-count tiers below.
	if tier.isFast && pricing.InputCostPerTokenFast != nil {
		return *pricing.InputCostPerTokenFast
	}
	if tier.isUltrafast {
		if totalTokens > TokenTierAbove272K && pricing.InputCostPerTokenAbove272kTokensUltrafast != nil {
			return *pricing.InputCostPerTokenAbove272kTokensUltrafast
		}
		if pricing.InputCostPerTokenUltrafast != nil {
			return *pricing.InputCostPerTokenUltrafast
		}
	}
	if tier.isFlex {
		if totalTokens > TokenTierAbove272K && pricing.InputCostPerTokenFlexAbove272kTokens != nil {
			return *pricing.InputCostPerTokenFlexAbove272kTokens
		}
		if totalTokens > TokenTierAbove200K && pricing.InputCostPerTokenAbove200kTokensFlex != nil {
			return *pricing.InputCostPerTokenAbove200kTokensFlex
		}
		if pricing.InputCostPerTokenFlex != nil {
			return *pricing.InputCostPerTokenFlex
		}
	}
	if totalTokens > TokenTierAbove512K && pricing.InputCostPerTokenAbove512kTokens != nil {
		return *pricing.InputCostPerTokenAbove512kTokens
	}
	if totalTokens > TokenTierAbove272K {
		if tier.isPriority && pricing.InputCostPerTokenAbove272kTokensPriority != nil {
			return *pricing.InputCostPerTokenAbove272kTokensPriority
		}
		if pricing.InputCostPerTokenAbove272kTokens != nil {
			return *pricing.InputCostPerTokenAbove272kTokens
		}
	}
	if totalTokens > TokenTierAbove256K && pricing.InputCostPerTokenAbove256kTokens != nil {
		return *pricing.InputCostPerTokenAbove256kTokens
	}
	if totalTokens > TokenTierAbove200K {
		if tier.isPriority && pricing.InputCostPerTokenAbove200kTokensPriority != nil {
			return *pricing.InputCostPerTokenAbove200kTokensPriority
		}
		if pricing.InputCostPerTokenAbove200kTokens != nil {
			return *pricing.InputCostPerTokenAbove200kTokens
		}
	}
	if totalTokens > TokenTierAbove128K && pricing.InputCostPerTokenAbove128kTokens != nil {
		return *pricing.InputCostPerTokenAbove128kTokens
	}
	if totalTokens > TokenTierAbove100K && pricing.InputCostPerTokenAbove100kTokens != nil {
		return *pricing.InputCostPerTokenAbove100kTokens
	}
	if totalTokens > TokenTierAbove32K && pricing.InputCostPerTokenAbove32kTokens != nil {
		return *pricing.InputCostPerTokenAbove32kTokens
	}
	if tier.isPriority && pricing.InputCostPerTokenPriority != nil {
		return *pricing.InputCostPerTokenPriority
	}
	if pricing.InputCostPerToken != nil {
		return *pricing.InputCostPerToken
	}
	return 0
}

// tieredOutputRate returns the effective per-token output rate based on total token count.
// Flex and ultrafast have their own >272k rates. Priority-specific tier rates are preferred where available.
func tieredOutputRate(pricing *configstoreTables.TableModelPricing, totalTokens int, tier serviceTier) float64 {
	// Fast mode (Anthropic) is a flat rate across the full context window — it
	// takes precedence over the token-count tiers below.
	if tier.isFast && pricing.OutputCostPerTokenFast != nil {
		return *pricing.OutputCostPerTokenFast
	}
	if tier.isUltrafast {
		if totalTokens > TokenTierAbove272K && pricing.OutputCostPerTokenAbove272kTokensUltrafast != nil {
			return *pricing.OutputCostPerTokenAbove272kTokensUltrafast
		}
		if pricing.OutputCostPerTokenUltrafast != nil {
			return *pricing.OutputCostPerTokenUltrafast
		}
	}
	if tier.isFlex {
		if totalTokens > TokenTierAbove272K && pricing.OutputCostPerTokenFlexAbove272kTokens != nil {
			return *pricing.OutputCostPerTokenFlexAbove272kTokens
		}
		if totalTokens > TokenTierAbove200K && pricing.OutputCostPerTokenAbove200kTokensFlex != nil {
			return *pricing.OutputCostPerTokenAbove200kTokensFlex
		}
		if pricing.OutputCostPerTokenFlex != nil {
			return *pricing.OutputCostPerTokenFlex
		}
	}
	if totalTokens > TokenTierAbove512K && pricing.OutputCostPerTokenAbove512kTokens != nil {
		return *pricing.OutputCostPerTokenAbove512kTokens
	}
	if totalTokens > TokenTierAbove272K {
		if tier.isPriority && pricing.OutputCostPerTokenAbove272kTokensPriority != nil {
			return *pricing.OutputCostPerTokenAbove272kTokensPriority
		}
		if pricing.OutputCostPerTokenAbove272kTokens != nil {
			return *pricing.OutputCostPerTokenAbove272kTokens
		}
	}
	if totalTokens > TokenTierAbove256K && pricing.OutputCostPerTokenAbove256kTokens != nil {
		return *pricing.OutputCostPerTokenAbove256kTokens
	}
	if totalTokens > TokenTierAbove200K {
		if tier.isPriority && pricing.OutputCostPerTokenAbove200kTokensPriority != nil {
			return *pricing.OutputCostPerTokenAbove200kTokensPriority
		}
		if pricing.OutputCostPerTokenAbove200kTokens != nil {
			return *pricing.OutputCostPerTokenAbove200kTokens
		}
	}
	if totalTokens > TokenTierAbove128K && pricing.OutputCostPerTokenAbove128kTokens != nil {
		return *pricing.OutputCostPerTokenAbove128kTokens
	}
	if totalTokens > TokenTierAbove100K && pricing.OutputCostPerTokenAbove100kTokens != nil {
		return *pricing.OutputCostPerTokenAbove100kTokens
	}
	if totalTokens > TokenTierAbove32K && pricing.OutputCostPerTokenAbove32kTokens != nil {
		return *pricing.OutputCostPerTokenAbove32kTokens
	}

	if tier.isPriority && pricing.OutputCostPerTokenPriority != nil {
		return *pricing.OutputCostPerTokenPriority
	}

	if pricing.OutputCostPerToken != nil {
		return *pricing.OutputCostPerToken
	}

	return 0
}

// tieredImageInputRate returns the effective rate for image tokens on the input side.
// Falls back to the general tieredInputRate when no image-specific rate is configured.
func tieredImageInputRate(pricing *configstoreTables.TableModelPricing, totalTokens int, tier serviceTier) float64 {
	if totalTokens > TokenTierAbove128K && pricing.InputCostPerImageAbove128kTokens != nil {
		return *pricing.InputCostPerImageAbove128kTokens
	}
	if pricing.InputCostPerImageToken != nil {
		return *pricing.InputCostPerImageToken
	}
	return tieredInputRate(pricing, totalTokens, tier)
}

// tieredImageOutputRate returns the effective rate for image tokens on the output side.
// Falls back to the general tieredOutputRate when no image-specific rate is configured.
func tieredImageOutputRate(pricing *configstoreTables.TableModelPricing, totalTokens int, tier serviceTier) float64 {
	if tier.isPriority && pricing.OutputCostPerImageTokenPriority != nil {
		return *pricing.OutputCostPerImageTokenPriority
	}
	if pricing.OutputCostPerImageToken != nil {
		return *pricing.OutputCostPerImageToken
	}
	return tieredOutputRate(pricing, totalTokens, tier)
}

// tieredAudioInputPerSecondRate returns the effective per-second rate for audio input.
func tieredAudioInputPerSecondRate(pricing *configstoreTables.TableModelPricing, totalTokens int) float64 {
	if totalTokens > TokenTierAbove128K && pricing.InputCostPerAudioPerSecondAbove128kTokens != nil {
		return *pricing.InputCostPerAudioPerSecondAbove128kTokens
	}
	if pricing.InputCostPerAudioPerSecond != nil {
		return *pricing.InputCostPerAudioPerSecond
	}
	if pricing.InputCostPerSecond != nil {
		return *pricing.InputCostPerSecond
	}
	return 0
}

// videoGenerationTakesNoVideoInput lists the providers whose vendor accepts no video input on a
// generation, each with the evidence (fork, TXE-7351). A generation on one of them can carry no
// source video, so it owes no input_cost_per_video_per_second, whatever the row publishes. Every
// other provider is charged that rate on the job's seconds as before: a caller can reach a vendor's
// video input through fields the gateway does not model, so the charge is never dropped on a guess.
// TestVideoGenerationTakesNoVideoInput_ConvertersRefuseVideoInput checks each entry's converter.
var videoGenerationTakesNoVideoInput = map[schemas.ModelProvider]string{
	schemas.MiniMax: "the datasheet lists reference-video input as rejected for MiniMax-H3, -Max and -Regeneration, whose input_cost_per_video_per_second (0.08) was billed on the output seconds; ToMiniMaxVideoGenerationRequest refuses video_uri",
}

// videoInputRateApplies reports whether a video job owes input_cost_per_video_per_second on its
// seconds: always, except a generation on a provider in videoGenerationTakesNoVideoInput. An edit
// or remix carries a source video on any provider. provider is the one that rendered the job, the
// base provider for a custom one where the caller knows it; an unknown custom provider keeps the
// charge.
func videoInputRateApplies(requestType schemas.RequestType, provider schemas.ModelProvider) bool {
	if requestType != "" && requestType != schemas.VideoGenerationRequest {
		return true
	}
	_, none := videoGenerationTakesNoVideoInput[provider]
	return !none
}

// tieredVideoInputPerSecondRate returns the effective per-second rate for video input.
func tieredVideoInputPerSecondRate(pricing *configstoreTables.TableModelPricing, totalTokens int) float64 {
	if totalTokens > TokenTierAbove128K && pricing.InputCostPerVideoPerSecondAbove128kTokens != nil {
		return *pricing.InputCostPerVideoPerSecondAbove128kTokens
	}
	if pricing.InputCostPerVideoPerSecond != nil {
		return *pricing.InputCostPerVideoPerSecond
	}
	return 0
}

// tieredAudioTokenInputRate returns the effective per-token rate for audio input tokens.
// Falls back to the general tieredInputRate when no audio-specific rate is configured.
func tieredAudioTokenInputRate(pricing *configstoreTables.TableModelPricing, totalTokens int, tier serviceTier) float64 {
	if rate := audioInputTokenRate(pricing, tier); rate != nil {
		return *rate
	}
	return tieredInputRate(pricing, totalTokens, tier)
}

// cachedAudioReadRate returns the cached audio input rate for the served tier (fork, TXE-7361):
// the flex or priority rate when the row has one, else the standard rate, else nil, which leaves
// cached audio at the text cache-read rate.
func cachedAudioReadRate(pricing *configstoreTables.TableModelPricing, tier serviceTier) *float64 {
	if tier.isFlex && pricing.CacheReadInputAudioTokenCostFlex != nil {
		return pricing.CacheReadInputAudioTokenCostFlex
	}
	if tier.isPriority && pricing.CacheReadInputAudioTokenCostPriority != nil {
		return pricing.CacheReadInputAudioTokenCostPriority
	}
	return pricing.CacheReadInputAudioTokenCost
}

// audioInputTokenRate returns the audio input token rate for the served tier: the flex or
// priority audio rate when the row has one (Gemini and Vertex publish both; fork, TXE-7353),
// else the standard audio rate, else nil when the row prices audio as text.
func audioInputTokenRate(pricing *configstoreTables.TableModelPricing, tier serviceTier) *float64 {
	if tier.isFlex && pricing.InputCostPerAudioTokenFlex != nil {
		return pricing.InputCostPerAudioTokenFlex
	}
	if tier.isPriority && pricing.InputCostPerAudioTokenPriority != nil {
		return pricing.InputCostPerAudioTokenPriority
	}
	return pricing.InputCostPerAudioToken
}

// tieredAudioTokenOutputRate returns the effective per-token rate for audio output tokens.
// Falls back to the general tieredOutputRate when no audio-specific rate is configured.
func tieredAudioTokenOutputRate(pricing *configstoreTables.TableModelPricing, totalTokens int, tier serviceTier) float64 {
	if pricing.OutputCostPerAudioToken != nil {
		return *pricing.OutputCostPerAudioToken
	}
	return tieredOutputRate(pricing, totalTokens, tier)
}

// tieredCacheReadInputTokenRate returns the configured cache-read rate for the request tier.
func tieredCacheReadInputTokenRate(pricing *configstoreTables.TableModelPricing, totalTokens int, tier serviceTier) float64 {
	// Fast mode (Anthropic) is a flat rate across the full context window.
	if tier.isFast && pricing.CacheReadInputTokenCostFast != nil {
		return *pricing.CacheReadInputTokenCostFast
	}
	if tier.isUltrafast {
		if totalTokens > TokenTierAbove272K && pricing.CacheReadInputTokenCostAbove272kTokensUltrafast != nil {
			return *pricing.CacheReadInputTokenCostAbove272kTokensUltrafast
		}
		if pricing.CacheReadInputTokenCostUltrafast != nil {
			return *pricing.CacheReadInputTokenCostUltrafast
		}
	}
	if tier.isFlex {
		if totalTokens > TokenTierAbove272K && pricing.CacheReadInputTokenCostFlexAbove272kTokens != nil {
			return *pricing.CacheReadInputTokenCostFlexAbove272kTokens
		}
		if totalTokens > TokenTierAbove200K && pricing.CacheReadInputTokenCostAbove200kTokensFlex != nil {
			return *pricing.CacheReadInputTokenCostAbove200kTokensFlex
		}
		if pricing.CacheReadInputTokenCostFlex != nil {
			return *pricing.CacheReadInputTokenCostFlex
		}
	}
	if totalTokens > TokenTierAbove512K && pricing.CacheReadInputTokenCostAbove512kTokens != nil {
		return *pricing.CacheReadInputTokenCostAbove512kTokens
	}
	if totalTokens > TokenTierAbove272K {
		if tier.isPriority && pricing.CacheReadInputTokenCostAbove272kTokensPriority != nil {
			return *pricing.CacheReadInputTokenCostAbove272kTokensPriority
		}
		if pricing.CacheReadInputTokenCostAbove272kTokens != nil {
			return *pricing.CacheReadInputTokenCostAbove272kTokens
		}
	}
	if totalTokens > TokenTierAbove256K && pricing.CacheReadInputTokenCostAbove256kTokens != nil {
		return *pricing.CacheReadInputTokenCostAbove256kTokens
	}
	if totalTokens > TokenTierAbove200K {
		if tier.isPriority && pricing.CacheReadInputTokenCostAbove200kTokensPriority != nil {
			return *pricing.CacheReadInputTokenCostAbove200kTokensPriority
		}
		if pricing.CacheReadInputTokenCostAbove200kTokens != nil {
			return *pricing.CacheReadInputTokenCostAbove200kTokens
		}
	}
	if totalTokens > TokenTierAbove128K && pricing.CacheReadInputTokenCostAbove128kTokens != nil {
		return *pricing.CacheReadInputTokenCostAbove128kTokens
	}
	if totalTokens > TokenTierAbove100K && pricing.CacheReadInputTokenCostAbove100kTokens != nil {
		return *pricing.CacheReadInputTokenCostAbove100kTokens
	}
	if totalTokens > TokenTierAbove32K && pricing.CacheReadInputTokenCostAbove32kTokens != nil {
		return *pricing.CacheReadInputTokenCostAbove32kTokens
	}
	if tier.isPriority && pricing.CacheReadInputTokenCostPriority != nil {
		return *pricing.CacheReadInputTokenCostPriority
	}
	if pricing.CacheReadInputTokenCost != nil {
		return *pricing.CacheReadInputTokenCost
	}
	return tieredInputRate(pricing, totalTokens, tier)
}

// OpenAI introduced cache-write (cache-creation) pricing with gpt-5.6, tiered by
// service tier (flex/priority/ultrafast) and by the 272k context window; Anthropic uses the
// flat fast rate. Precedence mirrors tieredCacheReadInputTokenRate.
func tieredCacheCreationInputTokenRate(pricing *configstoreTables.TableModelPricing, totalTokens int, tier serviceTier) float64 {
	// Fast mode (Anthropic) is a flat rate across the full context window.
	if tier.isFast && pricing.CacheCreationInputTokenCostFast != nil {
		return *pricing.CacheCreationInputTokenCostFast
	}
	if tier.isUltrafast {
		if totalTokens > TokenTierAbove272K && pricing.CacheCreationInputTokenCostAbove272kTokensUltrafast != nil {
			return *pricing.CacheCreationInputTokenCostAbove272kTokensUltrafast
		}
		if pricing.CacheCreationInputTokenCostUltrafast != nil {
			return *pricing.CacheCreationInputTokenCostUltrafast
		}
	}
	if tier.isFlex {
		if totalTokens > TokenTierAbove272K && pricing.CacheCreationInputTokenCostFlexAbove272kTokens != nil {
			return *pricing.CacheCreationInputTokenCostFlexAbove272kTokens
		}
		if pricing.CacheCreationInputTokenCostFlex != nil {
			return *pricing.CacheCreationInputTokenCostFlex
		}
	}
	// Priority (and Fast, its renamed form) has a long-context cache-write rate
	// above 272k; below that the rate is flat, so it takes precedence over the
	// standard context tiers (which would otherwise capture the 200k-272k band).
	if tier.isPriority {
		if totalTokens > TokenTierAbove272K && pricing.CacheCreationInputTokenCostAbove272kTokensPriority != nil {
			return *pricing.CacheCreationInputTokenCostAbove272kTokensPriority
		}
		if pricing.CacheCreationInputTokenCostPriority != nil {
			return *pricing.CacheCreationInputTokenCostPriority
		}
	}
	if totalTokens > TokenTierAbove272K && pricing.CacheCreationInputTokenCostAbove272kTokens != nil {
		return *pricing.CacheCreationInputTokenCostAbove272kTokens
	}
	if totalTokens > TokenTierAbove200K && pricing.CacheCreationInputTokenCostAbove200kTokens != nil {
		return *pricing.CacheCreationInputTokenCostAbove200kTokens
	}
	if totalTokens > TokenTierAbove100K && pricing.CacheCreationInputTokenCostAbove100kTokens != nil {
		return *pricing.CacheCreationInputTokenCostAbove100kTokens
	}
	if pricing.CacheCreationInputTokenCost != nil {
		return *pricing.CacheCreationInputTokenCost
	}
	return tieredInputRate(pricing, totalTokens, tier)
}

// tieredCacheCreationInputAbove1hrTokenRate returns the configured long-lived cache-write rate.
func tieredCacheCreationInputAbove1hrTokenRate(pricing *configstoreTables.TableModelPricing, totalTokens int, tier serviceTier) float64 {
	// Fast mode (Anthropic) is a flat rate across the full context window.
	if tier.isFast && pricing.CacheCreationInputTokenCostAbove1hrFast != nil {
		return *pricing.CacheCreationInputTokenCostAbove1hrFast
	}
	if totalTokens > TokenTierAbove200K && pricing.CacheCreationInputTokenCostAbove1hrAbove200kTokens != nil {
		return *pricing.CacheCreationInputTokenCostAbove1hrAbove200kTokens
	}
	if totalTokens > TokenTierAbove100K && pricing.CacheCreationInputTokenCostAbove1hrAbove100kTokens != nil {
		return *pricing.CacheCreationInputTokenCostAbove1hrAbove100kTokens
	}
	if pricing.CacheCreationInputTokenCostAbove1hr != nil {
		return *pricing.CacheCreationInputTokenCostAbove1hr
	}
	return tieredCacheCreationInputTokenRate(pricing, totalTokens, tier)
}

// tieredCacheCreationInputAbove12hrTokenRate returns the rate for an OpenAI 12h cache write
// (ttl_12h_tokens; fork, TXE-7353): the served tier's 12h rate, above 272k when the context is,
// then the standard 12h rate, then, on a row without 12h rates, the above-1hr rate, which was
// how every 12h write was priced before. Precedence mirrors tieredCacheCreationInputTokenRate.
func tieredCacheCreationInputAbove12hrTokenRate(pricing *configstoreTables.TableModelPricing, totalTokens int, tier serviceTier) float64 {
	above272k := totalTokens > TokenTierAbove272K
	pick := func(above272kRate, rate *float64) *float64 {
		if above272k && above272kRate != nil {
			return above272kRate
		}
		return rate
	}
	if tier.isUltrafast {
		if r := pick(pricing.CacheCreationInputTokenCostAbove12hrAbove272kTokensUltrafast, pricing.CacheCreationInputTokenCostAbove12hrUltrafast); r != nil {
			return *r
		}
	}
	if tier.isFlex {
		if r := pick(pricing.CacheCreationInputTokenCostAbove12hrAbove272kTokensFlex, pricing.CacheCreationInputTokenCostAbove12hrFlex); r != nil {
			return *r
		}
	}
	if tier.isPriority {
		if r := pick(pricing.CacheCreationInputTokenCostAbove12hrAbove272kTokensPriority, pricing.CacheCreationInputTokenCostAbove12hrPriority); r != nil {
			return *r
		}
	}
	if r := pick(pricing.CacheCreationInputTokenCostAbove12hrAbove272kTokens, pricing.CacheCreationInputTokenCostAbove12hr); r != nil {
		return *r
	}
	return tieredCacheCreationInputAbove1hrTokenRate(pricing, totalTokens, tier)
}

// RequestTTLPricedCacheWrites is schemas.RequestTTLPricedCacheWrites: the providers whose vendor
// prices a cache write by the requested TTL. The list lives in core so the request path reads the
// TTL from the body only for them (fork, TXE-7996); pricing and the request path share one list.
// TestRequestTTLPricedCacheWritesCostTheRequestedTier runs every entry.
var RequestTTLPricedCacheWrites = schemas.RequestTTLPricedCacheWrites

// CacheControlTTLPricedCacheWrites is schemas.CacheControlTTLPricedCacheWrites: the providers whose
// vendor bills a cache write at a block's cache_control.ttl and reports one figure (fork,
// TXE-8086). It is priced exactly like RequestTTLPricedCacheWrites, from the longest
// cache_control.ttl the body sent. TestCacheControlTTLPricedCacheWritesCostTheRequestedTier runs
// every entry.
var CacheControlTTLPricedCacheWrites = schemas.CacheControlTTLPricedCacheWrites

// requestTTLPricingProvider returns the provider whose entry in table applies to a request on
// provider: provider itself, or, for a custom provider configured on a listed base
// (base_provider_type: moonshot), that base, since the vendor behind it bills the same way (fork,
// TXE-7996). TestCustomProviderOnARequestTTLPricedBaseCostsTheRequestedTier runs every entry.
func (s *Store) requestTTLPricingProvider(table map[schemas.ModelProvider]schemas.RequestTTLPricedCacheWrite, provider schemas.ModelProvider) schemas.ModelProvider {
	if _, ok := table[provider]; ok {
		return provider
	}
	if base, ok := s.CustomProviderBase(provider); ok {
		return base
	}
	return provider
}

// requestTTLEntryCoversAttempt reports whether entry applies to the attempt: under the key
// alias's canonical model name, its wire model id, or the model the attempt was made for. An
// Azure wire id is an opaque deployment name while the alias's model name is the real one, and an
// OpenRouter wire id is the vendor-prefixed name the entry is scoped by (fork, TXE-7946).
func requestTTLEntryCoversAttempt(entry schemas.RequestTTLPricedCacheWrite, routingInfo schemas.RoutingInfo) bool {
	if entry.Models == nil {
		return true
	}
	if rka := routingInfo.ResolvedKeyAlias; rka != nil {
		if rka.ModelName != nil && *rka.ModelName != "" && entry.Covers(*rka.ModelName) {
			return true
		}
		if rka.ModelID != "" && entry.Covers(rka.ModelID) {
			return true
		}
	}
	return routingInfo.Model != "" && entry.Covers(routingInfo.Model)
}

// usageWithRequestedCacheWriteTier returns the usage to price. For a provider in table
// (RequestTTLPricedCacheWrites for a prompt_cache_options.ttl, CacheControlTTLPricedCacheWrites
// for a cache_control.ttl) whose entry covers the attempt's model, whose usage reports cache
// writes with no tier, and a requested TTL of an hour or more, it returns a copy whose writes sit
// in the tier asked for: 12 hours or more in the 12h tier, otherwise the 1h tier. The copy is
// local to pricing; the response's usage is never changed (contract C5). Any other case returns
// usage itself, with no allocation. A TTL that is not a Go duration ("1h", "5m", "30m", "24h") is
// priced at the base write rate.
func usageWithRequestedCacheWriteTier(usage *schemas.BifrostLLMUsage, table map[schemas.ModelProvider]schemas.RequestTTLPricedCacheWrite, provider schemas.ModelProvider, routingInfo schemas.RoutingInfo, requestedTTL string) *schemas.BifrostLLMUsage {
	if requestedTTL == "" || usage == nil || usage.PromptTokensDetails == nil ||
		usage.PromptTokensDetails.CachedWriteTokens <= 0 || usage.PromptTokensDetails.CachedWriteTokenDetails != nil {
		return usage
	}
	if entry, ok := table[provider]; !ok || !requestTTLEntryCoversAttempt(entry, routingInfo) {
		return usage
	}
	ttl, err := time.ParseDuration(requestedTTL)
	if err != nil || ttl < time.Hour {
		return usage
	}
	writes := usage.PromptTokensDetails.CachedWriteTokens
	details := &schemas.ChatCachedWriteTokenDetails{}
	if ttl >= 12*time.Hour {
		details.CachedWriteTokens12h = writes
	} else {
		details.CachedWriteTokens1h = writes
	}
	priced := *usage
	promptDetails := *usage.PromptTokensDetails
	promptDetails.CachedWriteTokenDetails = details
	priced.PromptTokensDetails = &promptDetails
	return &priced
}

// longLivedCacheWriteTokens splits the cache writes priced above the base write rate into
// Anthropic's 1h tier and OpenAI's 12h tier, each clamped at zero.
func longLivedCacheWriteTokens(d *schemas.ChatCachedWriteTokenDetails) (tokens1h, tokens12h int) {
	if d == nil {
		return 0, 0
	}
	return max(d.CachedWriteTokens1h, 0), max(d.CachedWriteTokens12h, 0)
}

// inputTierTokens returns prompt tokens used to select a pricing tier.
func inputTierTokens(usage *schemas.BifrostLLMUsage) int {
	if usage == nil {
		return 0
	}
	return usage.PromptTokens
}

// imageInputTierTokens derives input tokens used to select an image pricing tier.
func imageInputTierTokens(usage *schemas.ImageUsage) int {
	if usage == nil {
		return 0
	}
	if usage.InputTokensDetails != nil {
		return usage.InputTokensDetails.TextTokens + usage.InputTokensDetails.ImageTokens
	}
	if usage.InputTokens > 0 {
		return usage.InputTokens
	}

	// Some older/provider-specific image adapters only report TotalTokens.
	// Derive input from total-output when output is known, but do not treat a
	// bare total as input: total includes generated output tokens.
	outputTokens := imageOutputTokens(usage)
	if usage.TotalTokens > outputTokens {
		return usage.TotalTokens - outputTokens
	}
	return 0
}

// imageOutputTokens returns the reported text and image output tokens.
func imageOutputTokens(usage *schemas.ImageUsage) int {
	if usage == nil {
		return 0
	}
	if usage.OutputTokensDetails != nil {
		return usage.OutputTokensDetails.TextTokens + usage.OutputTokensDetails.ImageTokens
	}
	return usage.OutputTokens
}

// parseImageDimensions parses a size string like "1024x1024" into its width and
// height. Returns 0, 0 if the size string is empty or malformed.
func parseImageDimensions(size string) (int, int) {
	if size == "" {
		return 0, 0
	}
	// Cut splits at the first "x" as SplitN(size, "x", 2) did, without allocating the slice.
	wPart, hPart, ok := strings.Cut(size, "x")
	if !ok {
		return 0, 0
	}
	w, err := strconv.Atoi(wPart)
	if err != nil || w <= 0 {
		return 0, 0
	}
	h, err := strconv.Atoi(hPart)
	if err != nil || h <= 0 {
		return 0, 0
	}
	return w, h
}

// parseImagePixels parses a size string like "1024x1024" into total pixel count.
// Returns 0 if the size string is empty or malformed.
func parseImagePixels(size string) int {
	w, h := parseImageDimensions(size)
	return w * h
}

// populateOutputImageCount sets the output image count on ImageUsage from len(Data)
// when OutputTokensDetails.NImages is not already populated.
func populateOutputImageCount(imageUsage *schemas.ImageUsage, dataLen int) {
	if imageUsage == nil || dataLen == 0 {
		return
	}
	if imageUsage.OutputTokensDetails == nil {
		imageUsage.OutputTokensDetails = &schemas.ImageTokenDetails{}
	}
	if imageUsage.OutputTokensDetails.NImages == 0 {
		imageUsage.OutputTokensDetails.NImages = dataLen
	}
}

// noOutputImages is the NImages value markNoOutputImages writes on the cost path's own copy of
// the usage. NImages 0 means "not counted" and prices as one image, so a response whose every
// image the vendor blocked needs a value of its own.
const noOutputImages = -1

// markNoOutputImages records on imageUsage (the cost path's copy, never the response's) that
// the vendor delivered no image because it blocked them all, so computeImageOutputCost charges
// no per-image or per-pixel output.
func markNoOutputImages(imageUsage *schemas.ImageUsage) {
	if imageUsage == nil {
		return
	}
	if imageUsage.OutputTokensDetails == nil {
		imageUsage.OutputTokensDetails = &schemas.ImageTokenDetails{}
	}
	imageUsage.OutputTokensDetails.NImages = noOutputImages
}

// ---------------------------------------------------------------------------
// Pricing resolution
// ---------------------------------------------------------------------------

// resolvePricing resolves the pricing entry for a request directly from the
// RoutingInfo populated on the response/error by core.bifrost at request time.
//
// Lookup precedence — ServerSideFallbackModel → AliasModelName → AliasModelID →
// ModelName. Each non-empty candidate is tried against the base catalog in
// order; the first hit wins.
//
//   - ServerSideFallbackModel is the model that produced the response when the
//     provider swapped models inside one call (Anthropic server-side fallback).
//     Ranked first: the tokens being priced are its own. Nil on ordinary responses.
//   - AliasModelName (RoutingInfo.ResolvedKeyAlias.ModelName) is the canonical
//     model name the admin tagged on the matched alias. Catches the
//     opaque-deployment-ID case where the wire model wouldn't hit the catalog
//     on its own.
//   - AliasModelID (RoutingInfo.ResolvedKeyAlias.ModelID) is the wire model
//     when an alias matched. nil/empty otherwise.
//   - ModelName (RoutingInfo.Model) is the model string the caller sent — the
//     alias key when an alias matched, or the raw user input when none did.
//
// Overrides are applied keyed by the wire model (ServerSideFallbackModel when the
// provider handed off mid-call, else AliasModelID when an alias matched, otherwise
// ModelName) so per-deployment override pricing stays addressable in either flow.
// A fallback-served turn keys on the serving model so base rates and overrides
// agree: an override negotiated for the model that actually ran is the one that
// applies.
func (s *Store) resolvePricing(routingInfo schemas.RoutingInfo, requestType schemas.RequestType, scopes LookupScopes) *configstoreTables.TableModelPricing {
	row := s.resolvePricingRow(routingInfo, requestType, scopes)
	if row != nil && scopes.zeroRatesAs > 0 {
		zeroRatesAs(row, scopes.zeroRatesAs)
	}
	return row
}

// resolvePricingRow is resolvePricing before any zeroRatesAs stand-in; see resolvePricing.
func (s *Store) resolvePricingRow(routingInfo schemas.RoutingInfo, requestType schemas.RequestType, scopes LookupScopes) *configstoreTables.TableModelPricing {
	provider := string(routingInfo.Provider)
	var aliasModelID, aliasModelName string
	if rka := routingInfo.ResolvedKeyAlias; rka != nil {
		aliasModelID = rka.ModelID
		if rka.ModelName != nil {
			aliasModelName = *rka.ModelName
		}
	}
	var serverSideFallbackModel string
	if routingInfo.ServerSideFallbackModel != nil {
		serverSideFallbackModel = *routingInfo.ServerSideFallbackModel
	}
	overrideKey := serverSideFallbackModel
	if overrideKey == "" {
		overrideKey = aliasModelID
	}
	if overrideKey == "" {
		overrideKey = routingInfo.Model
	}
	s.logger.Debug("looking up pricing for wire model %s and provider %s of request type %s", overrideKey, provider, normalizeRequestType(requestType))

	if scopes.Provider == "" {
		scopes.Provider = provider
	}

	// Rows filed under the provider's own name win. That lookup is the whole path for an ordinary
	// request and allocates nothing beyond the result; only when it misses are the fallback names
	// built: the datasheet's name for the provider, then, for a custom provider, its base
	// provider's (fork, TXE-7406, see pricingProviders).
	candidates := [4]string{serverSideFallbackModel, aliasModelName, aliasModelID, routingInfo.Model}
	catalogProvider := normalizeProvider(provider)
	if result := s.priceUnder(catalogProvider, candidates, overrideKey, requestType, scopes); result != nil {
		return result
	}
	for _, fallback := range s.pricingProviders(provider) {
		if fallback == catalogProvider {
			continue
		}
		if result := s.priceUnder(fallback, candidates, overrideKey, requestType, scopes); result != nil {
			return result
		}
	}

	// No base catalog entry found; still try overrides in case the user defined
	// override-only pricing for a model not in the built-in catalog.
	s.logger.Debug("pricing not found for any candidate (provider %s), trying override-only pricing keyed by %s", provider, overrideKey)
	result, applied := s.applyPricingOverrides(overrideKey, requestType, configstoreTables.TableModelPricing{}, scopes)
	if applied {
		return &result
	}
	s.warnUnpriced(provider, overrideKey, requestType)
	return nil
}

// priceUnder prices the first of candidates that has a base row under catalogProvider, with the
// overrides keyed by overrideKey applied, or returns nil when none has one.
func (s *Store) priceUnder(catalogProvider string, candidates [4]string, overrideKey string, requestType schemas.RequestType, scopes LookupScopes) *configstoreTables.TableModelPricing {
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		base, exists := s.getBasePricing(candidate, catalogProvider, requestType)
		if exists && base != nil {
			result, matched := s.applyPricingOverrides(overrideKey, requestType, *base, scopes)
			// A decision priced from a text row was answered by emulation, one Responses
			// call, so an override written for that call applies when no decision-specific
			// one does.
			if !matched && requestType == schemas.DecisionRequest && base.Mode != normalizeRequestType(schemas.DecisionRequest) {
				result, _ = s.applyPricingOverrides(overrideKey, schemas.ResponsesRequest, *base, scopes)
			}
			return &result
		}
		s.logger.Debug("pricing not found for %s, trying next candidate", candidate)
	}
	return nil
}

// getBasePricing looks up catalog pricing for the given model, provider, and request type.
// It applies a provider-specific fallback chain when an exact match is not found:
//
//   - Gemini: retries under the "vertex" provider, then falls back to the counterpart chat/responses mode.
//   - Vertex: strips the "provider/model" prefix and retries, then falls back to the counterpart chat/responses mode.
//   - Bedrock: prepends the vendor namespace ("anthropic.", "openai.", "google.", "xai.") inferred from the model family, then falls back to the counterpart chat/responses mode.
//   - Bedrock Mantle: folded onto the "bedrock" provider up front (datasheet rows for all Bedrock variants are stored there), so it shares every Bedrock fallback.
//   - All providers: chat and responses requests retry in each other's mode, since a model served over both APIs often has a datasheet row under only one of them.
//   - All providers: decision requests retry in chat mode, since a decision served natively or by emulation is priced from the model's chat row.
//   - All providers: for ImageEdit/ImageVariation requests, retries the lookup in image-generation mode.
//   - All providers: realtime requests prefer "realtime" rows before the responses/chat lookups; live requests retry in "realtime" mode.
//
// The method acquires a read lock for the duration of the lookup.
//
// Input:  model       — exact model name to look up.
//
//	provider    — provider identifier (e.g. "openai", "anthropic").
//	requestType — the request type used to derive the pricing mode.
//
// Output: TableModelPricing — the matched pricing row (zero value when not found).
//
//	bool              — true when a pricing entry was found, false otherwise.
func (s *Store) getBasePricing(model, provider string, requestType schemas.RequestType) (*configstoreTables.TableModelPricing, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	pricing, ok := s.getBasePricingLocked(model, provider, requestType)
	// A model with no decisions row answers a decision by emulation, which is a
	// Responses call: price it from the model's chat row, or its responses row,
	// rather than at zero (see computeDecisionCost).
	if !ok && requestType == schemas.DecisionRequest {
		pricing, ok = s.getBasePricingLocked(model, provider, schemas.ChatCompletionRequest)
		if !ok {
			pricing, ok = s.getBasePricingLocked(model, provider, schemas.ResponsesRequest)
		}
	}
	return pricing, ok
}

// getBasePricingLocked is getBasePricing's lookup for one request type; the caller
// holds s.mu for reading.
func (s *Store) getBasePricingLocked(model, provider string, requestType schemas.RequestType) (*configstoreTables.TableModelPricing, bool) {
	mode := normalizeRequestType(requestType)
	fallbackMode, hasFallbackMode := chatResponsesFallbackMode(requestType)

	// Datasheet rows for all Bedrock variants are stored under the "bedrock"
	// provider (normalizeProvider folds bedrock_* onto "bedrock"), so
	// bedrock_mantle lookups run entirely against "bedrock".
	if provider == string(schemas.BedrockMantle) {
		provider = string(schemas.Bedrock)
	}

	// Realtime voice rates take precedence over responses/chat rates for the
	// same model. Retain those existing lookups when no realtime row exists.
	if requestType == schemas.RealtimeRequest {
		for _, candidate := range []string{model, strings.ToLower(model)} {
			if pricing, ok := s.pricingData[makeKey(candidate, provider, "realtime")]; ok {
				return &pricing, true
			}
		}
	}

	pricing, ok := s.pricingData[makeKey(model, provider, mode)]
	if ok {
		return &pricing, true
	}

	// Deployment names are case-sensitive on the wire but the feed does not always
	// carry every casing, so retry with the lowercase name in the same mode.
	if lower := strings.ToLower(model); lower != model {
		pricing, ok = s.pricingData[makeKey(lower, provider, mode)]
		if ok {
			return &pricing, true
		}
	}

	// Lookup in vertex if gemini not found
	if provider == string(schemas.Gemini) {
		s.logger.Debug("primary lookup failed, trying vertex provider for the same model")
		pricing, ok = s.pricingData[makeKey(model, "vertex", mode)]
		if ok {
			return &pricing, true
		}

		// Lookup in the counterpart chat/responses mode if this model's row is filed under the other one
		if hasFallbackMode {
			s.logger.Debug("secondary lookup failed, trying vertex provider for the same model in %s mode", fallbackMode)
			pricing, ok = s.pricingData[makeKey(model, "vertex", fallbackMode)]
			if ok {
				return &pricing, true
			}
		}
	}

	if provider == string(schemas.Vertex) {
		// Vertex models can be of the form "provider/model", so try to lookup the model without the provider prefix and keep the original provider
		if strings.Contains(model, "/") {
			modelWithoutProvider := strings.SplitN(model, "/", 2)[1]
			s.logger.Debug("primary lookup failed, trying vertex provider for the same model with provider/model format %s", modelWithoutProvider)
			pricing, ok = s.pricingData[makeKey(modelWithoutProvider, "vertex", mode)]
			if ok {
				return &pricing, true
			}

			// Lookup in the counterpart chat/responses mode if this model's row is filed under the other one
			if hasFallbackMode {
				s.logger.Debug("secondary lookup failed, trying vertex provider for the same model in %s mode", fallbackMode)
				pricing, ok = s.pricingData[makeKey(modelWithoutProvider, "vertex", fallbackMode)]
				if ok {
					return &pricing, true
				}
			}
		}
	}

	if provider == string(schemas.Bedrock) {
		// Bedrock model IDs carry a vendor namespace ("anthropic.claude-*",
		// "openai.gpt-oss-*", "google.gemma-*", "xai.grok-*"). When the caller
		// sends the bare model name, retry with the namespace inferred from
		// the model family.
		var vendorPrefix string
		switch {
		case !strings.Contains(model, "anthropic.") && schemas.IsAnthropicModel(model):
			vendorPrefix = "anthropic."
		case !strings.Contains(model, "openai.") && schemas.IsOpenAIModel(model):
			vendorPrefix = "openai."
		case !strings.Contains(model, "google.") && (schemas.IsGemmaModel(model) || schemas.IsGeminiModel(model)):
			vendorPrefix = "google."
		case !strings.Contains(model, "xai.") && schemas.IsGrokModel(model):
			vendorPrefix = "xai."
		}
		if vendorPrefix != "" {
			s.logger.Debug("primary lookup failed, trying with %s prefix for the same model", vendorPrefix)
			pricing, ok = s.pricingData[makeKey(vendorPrefix+model, provider, mode)]
			if ok {
				return &pricing, true
			}

			// Lookup in the counterpart chat/responses mode if this model's row is filed under the other one
			if hasFallbackMode {
				s.logger.Debug("secondary lookup failed, trying the same prefixed model in %s mode", fallbackMode)
				pricing, ok = s.pricingData[makeKey(vendorPrefix+model, provider, fallbackMode)]
				if ok {
					return &pricing, true
				}
			}
		}
	}

	// Lookup in the counterpart chat/responses mode if this model's row is filed under the other one
	if hasFallbackMode {
		s.logger.Debug("primary lookup failed, trying the same model in %s mode", fallbackMode)
		pricing, ok = s.pricingData[makeKey(model, provider, fallbackMode)]
		if ok {
			return &pricing, true
		}
	}

	// The feed files GPT Live models under the Realtime API's mode.
	if requestType == schemas.LiveRequest {
		s.logger.Debug("primary lookup failed, trying realtime mode for the same voice model")
		pricing, ok = s.pricingData[makeKey(model, provider, "realtime")]
		if ok {
			return &pricing, true
		}
	}

	// Lookup in image generation if image edit not found
	if requestType == schemas.ImageEditRequest ||
		requestType == schemas.ImageEditStreamRequest ||
		requestType == schemas.ImageEditTaskRequest ||
		requestType == schemas.ImageVariationRequest {
		s.logger.Debug("primary lookup failed, trying image generation provider for the same model")
		pricing, ok = s.pricingData[makeKey(model, provider, normalizeRequestType(schemas.ImageGenerationRequest))]
		if ok {
			return &pricing, true
		}
	}

	// Lookup fallback chain for container_create:
	// 1. Try chat mode for the same model (e.g. "container-1g" in chat mode)
	// 2. Try the base "container" model in chat mode (default rate when no memory-specific entry exists)
	if requestType == schemas.ContainerCreateRequest {
		s.logger.Debug("primary lookup failed, trying chat mode for container create pricing")
		pricing, ok = s.pricingData[makeKey(model, provider, normalizeRequestType(schemas.ChatCompletionRequest))]
		if ok {
			return &pricing, true
		}
		if model != "container" {
			s.logger.Debug("memory-specific container pricing not found, falling back to base container entry")
			pricing, ok = s.pricingData[makeKey("container", provider, normalizeRequestType(schemas.ChatCompletionRequest))]
			if ok {
				return &pricing, true
			}
		}
	}

	return nil, false
}

// UpsertModelPricingAttributes writes the additional_attributes column for
// every pricing row that matches (model, provider), then reloads the pricing
// cache so the new values are immediately visible to list-models. Returns
// the number of rows updated (0 = no such pricing row, which callers must
// surface as a validation error). An empty/nil attrs map clears the column.
func (s *Store) UpsertModelPricingAttributes(ctx context.Context, model string, provider schemas.ModelProvider, attrs map[string]string) (int64, error) {
	if s.configStore == nil {
		return 0, fmt.Errorf("model catalog requires a config store")
	}
	rows, err := s.configStore.UpsertModelPricingAttributes(ctx, model, string(provider), attrs)
	if err != nil {
		return 0, err
	}
	if rows == 0 {
		return 0, nil
	}
	if err := s.LoadFromDB(ctx); err != nil {
		return rows, fmt.Errorf("failed to reload pricing cache after attribute write: %w", err)
	}
	return rows, nil
}

// ---------------------------------------------------------------------------
// Passthrough pricing helpers
// ---------------------------------------------------------------------------

// detectPassthroughRequestType maps a provider + stripped path to a RequestType.
func detectPassthroughRequestType(provider schemas.ModelProvider, path string) schemas.RequestType {
	if idx := strings.IndexByte(path, '?'); idx >= 0 {
		path = path[:idx]
	}
	path = strings.TrimRight(path, "/")
	switch provider {
	case schemas.OpenAI, schemas.Azure:
		switch {
		case strings.HasSuffix(path, "/chat/completions"):
			return schemas.ChatCompletionRequest
		case strings.HasSuffix(path, "/completions"):
			return schemas.TextCompletionRequest
		case strings.HasSuffix(path, "/embeddings"):
			return schemas.EmbeddingRequest
		case strings.HasSuffix(path, "/responses/compact"):
			return schemas.CompactionRequest
		case strings.HasSuffix(path, "/responses"):
			return schemas.ResponsesRequest
		case strings.HasSuffix(path, "/images/generations"):
			return schemas.ImageGenerationRequest
		case strings.HasSuffix(path, "/images/edits"):
			return schemas.ImageEditRequest
		case strings.HasSuffix(path, "/images/variations"):
			return schemas.ImageVariationRequest
		case strings.HasSuffix(path, "/audio/speech"):
			return schemas.SpeechRequest
		case strings.HasSuffix(path, "/audio/transcriptions"),
			strings.HasSuffix(path, "/audio/translations"):
			return schemas.TranscriptionRequest
		case strings.HasSuffix(path, "/containers"):
			return schemas.ContainerCreateRequest
		case strings.Contains(path, "/video"):
			return schemas.VideoGenerationRequest
		default:
			return schemas.ChatCompletionRequest
		}
	case schemas.Gemini, schemas.Vertex:
		// Interactions API paths carry no colon action suffix.
		if strings.Contains(path, "/interactions") {
			return schemas.ResponsesRequest
		}
		colonIdx := strings.LastIndexByte(path, ':')
		if colonIdx < 0 {
			return schemas.ChatCompletionRequest
		}
		switch path[colonIdx+1:] {
		case "generateContent", "streamGenerateContent":
			return schemas.ResponsesRequest
		case "embedContent", "batchEmbedContents":
			return schemas.EmbeddingRequest
		case "generateImages":
			return schemas.ImageGenerationRequest
		case "predict":
			return schemas.EmbeddingRequest
		case "predictLongRunning":
			return schemas.VideoGenerationRequest
		default:
			return schemas.ChatCompletionRequest
		}
	case schemas.Anthropic:
		switch {
		case strings.HasSuffix(path, "/messages"):
			return schemas.ResponsesRequest
		case strings.HasSuffix(path, "/complete"):
			return schemas.TextCompletionRequest
		default:
			return schemas.ResponsesRequest
		}
	default:
		return schemas.ChatCompletionRequest
	}
}

// inferPassthroughRequestType determines the request type from usage fields (primary)
// and falls back to path detection for text/embedding/responses where LLMUsage is ambiguous.
func inferPassthroughRequestType(provider schemas.ModelProvider, path string, su *schemas.BifrostPassthroughUsage) schemas.RequestType {
	if su != nil {
		if su.ContainerIdentifier != "" {
			return schemas.ContainerCreateRequest
		}
		if su.ImageUsage != nil {
			return schemas.ImageGenerationRequest
		}
		if su.AudioInputChars > 0 {
			return schemas.SpeechRequest
		}
		if su.AudioTokenDetails != nil || su.AudioSeconds != nil {
			return schemas.TranscriptionRequest
		}
		if su.VideoSeconds != nil {
			return schemas.VideoGenerationRequest
		}
	}
	return detectPassthroughRequestType(provider, path)
}

// passthroughUsageToCostInput converts BifrostPassthroughUsage into costInput.
func passthroughUsageToCostInput(su *schemas.BifrostPassthroughUsage) costInput {
	var input costInput
	if su.LLMUsage != nil {
		input.usage = su.LLMUsage
	}
	input.tier = tierFromResponse(su.ServiceTier, su.Speed, su.InferenceGeo)
	if su.ImageUsage != nil {
		input.imageUsage = su.ImageUsage
		input.imageSize = su.ImageSize
		input.imageQuality = su.ImageQuality
	}
	if su.AudioInputChars > 0 {
		input.audioTextInputChars = su.AudioInputChars
	}
	if su.AudioSeconds != nil {
		seconds := float64(*su.AudioSeconds)
		input.audioSeconds = &seconds
	}
	if su.AudioTokenDetails != nil {
		input.audioTokenDetails = su.AudioTokenDetails
	}
	if su.VideoSeconds != nil {
		input.videoSeconds = su.VideoSeconds
	}
	if su.ContainerIdentifier != "" {
		input.containerIdentifierString = su.ContainerIdentifier
	}
	// A video embedding is priced by the seconds it embedded at its interval tier, by the same
	// rule as an /v1/embeddings response (TXE-7408).
	if len(su.EmbeddingVideoSegments) > 0 {
		data := make([]schemas.EmbeddingData, len(su.EmbeddingVideoSegments))
		for i := range su.EmbeddingVideoSegments {
			data[i].VideoSegment = &su.EmbeddingVideoSegments[i]
		}
		input.embeddingVideoSeconds, input.embeddingVideoInterval = embeddingVideoSegments(&schemas.BifrostEmbeddingResponse{Data: data, VideoIntervalSec: su.EmbeddingVideoIntervalSec})
		// The interval read off a passthrough body is the caller's, not one Bifrost wrote, so it
		// never prices below what Vertex returned: no segment is longer than the interval used.
		for i := range su.EmbeddingVideoSegments {
			seg := su.EmbeddingVideoSegments[i]
			input.embeddingVideoInterval = max(input.embeddingVideoInterval, seg.EndOffsetSec-seg.StartOffsetSec)
		}
	}
	// Provider-reported exact cost wins over datasheet estimation; attach it to usage.Cost so the
	// provider-cost short-circuit in computeCost returns it verbatim. input.usage may alias the
	// caller's su.LLMUsage, so copy before assigning Cost to preserve the pure-read invariant (see
	// the DeepCopy in the ImageGenerationResponse branch above).
	if su.Cost != nil {
		if input.usage == nil {
			input.usage = &schemas.BifrostLLMUsage{Cost: su.Cost}
		} else {
			usageCopy := *input.usage
			usageCopy.Cost = su.Cost
			input.usage = &usageCopy
		}
	}
	return input
}

// ---------------------------------------------------------------------------
// Time-of-day (peak / off-peak) pricing
// ---------------------------------------------------------------------------

// peakHoursLocations caches resolved IANA locations. time.LoadLocation hits the
// filesystem (or the embedded tzdata) on every call, which is far too expensive
// to repeat per priced request. A nil value memoizes a failed lookup so a bad
// timezone string is not retried forever.
var peakHoursLocations sync.Map // string -> *time.Location

// peakHoursLocation resolves a schedule's timezone. An empty name means UTC.
// An unknown name returns nil, which callers must treat as "cannot evaluate".
func peakHoursLocation(name string) *time.Location {
	if name == "" {
		return time.UTC
	}
	if cached, ok := peakHoursLocations.Load(name); ok {
		loc, _ := cached.(*time.Location)
		return loc
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		peakHoursLocations.Store(name, (*time.Location)(nil))
		return nil
	}
	peakHoursLocations.Store(name, loc)
	return loc
}

// parseClockMinutes parses an "HH:MM" wall-clock string into minutes since
// midnight. Returns false for anything malformed or out of range. "24:00" is
// accepted as an end-of-day marker so a window can span a full day.
func parseClockMinutes(v string) (int, bool) {
	hh, mm, ok := strings.Cut(v, ":")
	if !ok {
		return 0, false
	}
	h, err := strconv.Atoi(hh)
	if err != nil || h < 0 || h > 24 {
		return 0, false
	}
	m, err := strconv.Atoi(mm)
	if err != nil || m < 0 || m > 59 {
		return 0, false
	}
	if h == 24 && m != 0 {
		return 0, false
	}
	return h*60 + m, true
}

// isWithinPeakWindows reports whether at falls inside any window of sched, and
// whether the schedule could be evaluated at all. A schedule that cannot be
// evaluated — no windows, unknown timezone, every window malformed — returns
// ok=false, and callers bill at peak. That direction matters: base rates are
// the peak (higher) prices, so failing closed over-bills rather than handing
// out a discount that was never configured.
func isWithinPeakWindows(sched *PeakHoursSchedule, at time.Time) (peak bool, ok bool) {
	if sched == nil || len(sched.Windows) == 0 {
		return false, false
	}
	loc := peakHoursLocation(sched.Timezone)
	if loc == nil {
		return false, false
	}

	local := at.In(loc)
	weekday := int(local.Weekday())
	minutes := local.Hour()*60 + local.Minute()

	// A window that wraps past midnight is also matched against the previous
	// day: 22:00-02:00 on Monday still covers Tuesday 01:00.
	prevWeekday := (weekday + 6) % 7
	prevMinutes := minutes + 24*60

	valid := false
	for _, w := range sched.Windows {
		start, startOK := parseClockMinutes(w.Start)
		end, endOK := parseClockMinutes(w.End)
		if !startOK || !endOK || len(w.Days) == 0 {
			continue
		}
		wrapped := end <= start
		if wrapped {
			end += 24 * 60
		}

		for _, d := range w.Days {
			if d < 0 || d > 6 {
				continue
			}
			// Only a weekday inside 0..6 makes the window usable. Marking the
			// schedule valid before this point let a window whose every Days
			// entry is out of range (say []int{7}) report "evaluated, not
			// peak", which hands out the off-peak discount on garbage input.
			// Base rates are the peak prices, so an unusable schedule has to
			// bill at peak.
			valid = true
			// Half-open [start, end): a window ending at 04:00 does not cover
			// 04:00:00 itself, so adjacent windows never double-count.
			if d == weekday && minutes >= start && minutes < end {
				return true, true
			}
			if wrapped && d == prevWeekday && prevMinutes >= start && prevMinutes < end {
				return true, true
			}
		}
	}
	if !valid {
		return false, false
	}
	return false, true
}

// offPeakMultiplier returns the multiplier to scale usage-based costs by when
// at falls outside pricing's declared peak windows, and whether a discount
// applies at all.
//
// Both off_peak_cost_multiplier and peak_hours must be present: a multiplier
// with no schedule has no way to know when to apply, and a schedule with no
// multiplier has nothing to apply. Either alone bills at peak. A multiplier
// outside (0, 1] is rejected for the same reason — every base rate on the row
// is the peak price, so a discount can only ever scale downward, and a bogus
// value must not silently zero out or inflate a bill.
//
// A zero at means the caller never learned the request's start time; fall back
// to the wall clock rather than mispricing everything as peak.
func offPeakMultiplier(pricing *configstoreTables.TableModelPricing, at time.Time) (float64, bool) {
	if pricing == nil || pricing.OffPeakCostMultiplier == nil || pricing.PeakHours == nil {
		return 0, false
	}
	m := *pricing.OffPeakCostMultiplier
	if !(m > 0 && m <= 1) {
		return 0, false
	}
	if at.IsZero() {
		at = time.Now()
	}
	peak, ok := isWithinPeakWindows(pricing.PeakHours, at)
	if !ok || peak {
		return 0, false
	}
	return m, true
}

// scaleUsageCost multiplies every usage-based charge on cost by m, in place.
//
// RequestCost and SearchQueriesCost are deliberately excluded: they are flat
// per-request and per-query fees rather than usage categories, matching how the
// inference_geo multiplier in computeTextCost already treats the search fee.
// AdditionalCost is excluded too — guardrail and MCP sidecar costs are priced
// through their own computeCostFromInput call and are discounted there on
// their own pricing rows.
func scaleUsageCost(cost *schemas.BifrostCost, m float64) {
	if cost == nil {
		return
	}

	if cost.InputCostDetails != nil {
		d := cost.InputCostDetails
		cost.InputCost -= d.RequestCost
		d.TextCost *= m
		d.AudioCost *= m
		d.ImageCost *= m
		d.VideoCost *= m
		d.CachedReadCost *= m
		d.CachedWriteCost *= m
		cost.InputCost *= m
		cost.InputCost += d.RequestCost
	} else {
		cost.InputCost *= m
	}

	if cost.OutputCostDetails != nil {
		d := cost.OutputCostDetails
		cost.OutputCost -= d.SearchQueriesCost
		d.TextCost *= m
		d.AudioCost *= m
		d.ImageCost *= m
		d.ReasoningCost *= m
		d.CitationCost *= m
		cost.OutputCost *= m
		cost.OutputCost += d.SearchQueriesCost
	} else {
		cost.OutputCost *= m
	}

	// Recompute rather than scaling: TotalCost also carries AdditionalCost,
	// which is not discounted here.
	cost.TotalCost = cost.InputCost + cost.OutputCost + cost.AdditionalCost
}
