package datasheet

import (
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/capsohq/bifrost/core/schemas"
	configstoreTables "github.com/capsohq/bifrost/framework/configstore/tables"
)

// VideoPricingDimensions is every factor that can move the price of one video job.
//
// It exists because a video is billed long after it is asked for. The request says
// what was ordered, the terminal response says what was actually produced, and
// neither alone is enough: most providers' retrieve response reports little beyond
// "done", so a dimension not captured at submission is usually unrecoverable by the
// time settlement runs.
//
// Adding a dimension is deliberately cheap. The whole struct is persisted as JSON
// in a single TEXT column, so a new field needs no migration and no capture-side
// change beyond setting it — which is the point: the provider rate cards are not
// fully mapped yet, and a factor worth capturing should not have to wait for one.
// Fields that no rate reads yet are still worth recording.
type VideoPricingDimensions struct {
	// Model is the resolved model, which matters because several providers never
	// echo it back on retrieve.
	Model string `json:"model,omitempty"`
	// RequestType distinguishes generation from remix and edit. They can price on
	// different bases even for the same model.
	RequestType schemas.RequestType `json:"request_type,omitempty"`

	// Seconds and Size are the two dimensions every published video rate card uses
	// today. Size is "WxH"; the rate is banded on its short edge.
	Seconds *int   `json:"seconds,omitempty"`
	Size    string `json:"size,omitempty"`
	// Resolution is the tier label ("480p", "2K", "4k") a request names instead of a size.
	// Veo, Wan 2.7+ and MiniMax take one; it selects the rate band when Size names none
	// (TXE-7349).
	Resolution string `json:"resolution,omitempty"`
	// SizeReported is true when Size came from the provider's response rather than the
	// request. A requested size is not always what was rendered: Veo reads it only for the
	// aspect ratio and renders at the requested tier, so only a reported size outranks the
	// tier. It is set by VideoDimensionsFromResponse and MergedWith and never persisted.
	SizeReported bool `json:"-"`
	// ResolutionSettled is true when Resolution is the tier a settlement recorded as the one that
	// set the band (VideoCostDetails.PricedResolution, or TierOnlyResolution on an unpriced job).
	// That choice was made with the request's sources and the custom provider's base in hand,
	// neither of which a reprice has, so the tier prices the job as recorded instead of being
	// judged again against schemas.VideoTierReaderFor. Only RepriceFromLog sets it; it is never persisted.
	ResolutionSettled bool `json:"-"`
	// BaseProvider is the base provider of a custom provider, set by the caller that can
	// resolve it. Pricing reads it only to know which converter rendered the job (see
	// videoProvidersRenderingRequestedTier); the custom name still selects the rates. It is
	// never persisted.
	BaseProvider schemas.ModelProvider `json:"-"`
	// InputVideoRateExempt is true when a settlement recorded the job as exempt from
	// input_cost_per_video_per_second (see InputVideoRateExemptFor). A reprice has no base provider
	// for a custom one, so it takes the recorded answer. Only RepriceFromLog sets it; it is never
	// persisted here.
	InputVideoRateExempt     bool `json:"-"`
	UnmeasuredDefaultSeconds int  `json:"-"` // provider default bound when the length could not be measured (TXE-7401)

	// AspectRatio and OutputFormat are the create's unified aspect_ratio ("16:9") and
	// output_format ("mp4"). No published rate reads them yet; they are recorded because
	// contract C4 counts them as price-affecting, so a rate that does is already on the row
	// (TXE-7122).
	AspectRatio  string  `json:"aspect_ratio,omitempty"`
	OutputFormat *string `json:"output_format,omitempty"`

	// Type is the operation selector ("upscale", "3d"). These do not bill per
	// second of output at all, so a rate keyed only on duration is wrong for them.
	Type *string `json:"type,omitempty"`
	// UpscaleFactor and TargetMegapixels are the upscale operation's own basis;
	// they are mutually exclusive.
	UpscaleFactor    *int `json:"upscale_factor,omitempty"`
	TargetMegapixels *int `json:"target_megapixels,omitempty"`

	// Audio is the create's audio flag. It selects a band's with-audio rate where the model
	// publishes one (TXE-7306); nil takes the provider's audio default (VideoAudioDefaults).
	Audio *bool `json:"audio,omitempty"`

	// Mode is Kling's generation mode ("pro", "standard"), which has its own per-second
	// rate (fork, TXE-7357). Empty reads the "mode" the create carried in Extra.
	Mode string `json:"mode,omitempty"`
	// VideoInput is whether the job took a video as input (a video_uri, Seedance's
	// reference_videos, or input video seconds the vendor billed). Seedance prices such a
	// job at its band's video-input rate (TXE-7357).
	VideoInput *bool `json:"video_input,omitempty"`
	// InputImages is how many images the job sent as input: the first frame, the last frame and
	// the reference images (VideoRequestInputImages), or the count the vendor reported. Those
	// beyond the row's free_input_images are billed at input_cost_per_image (fork, TXE-7409).
	InputImages *int `json:"input_images,omitempty"`
	// InputSeconds is the input video seconds the vendor reported billing (Kling 4.0's
	// usage.input_duration). A row with input_video_minimum_billed_seconds_per_output_second bills
	// them (fork, TXE-9110).
	InputSeconds *float64 `json:"input_seconds,omitempty"`
	// VoiceReference is whether the job cites a voice reference (the "voices" extra param), which
	// Kling 2.6 prices at its own 1080p rate (fork, TXE-9110).
	VoiceReference *bool `json:"voice_reference,omitempty"`
	// OutputTokens is the output video tokens the vendor reported (Seedance's completion
	// tokens, Gemini Omni's video tokens). A model priced per video token is billed by them
	// rather than by seconds (TXE-7357).
	OutputTokens *int `json:"output_tokens,omitempty"`
	// InputTokens is the input tokens the vendor reported over every modality (Gemini Omni's
	// text, image and video inputs). A row with an input token rate bills them (fork, TXE-9111).
	InputTokens *int `json:"input_tokens,omitempty"`

	// OutputCount is how many clips the job actually returned. It is 0 until the
	// job produces them, and a job that has not finished still owes one clip's
	// worth rather than nothing — see computeVideoCost.
	OutputCount int `json:"output_count,omitempty"`

	// ProviderCost is the provider's own figure for the job, when it reports one
	// (Runware does). It wins over every rate below.
	ProviderCost *float64 `json:"provider_cost,omitempty"`

	// Extra carries request knobs that are not modeled above yet. It is the
	// research hatch: capture a provider-specific parameter here as soon as it
	// looks price-relevant, and promote it to a typed field once its rate is
	// actually published. Pricing reads only its "resolution", and only for rows
	// written before Resolution existed (see BandResolution).
	Extra map[string]any `json:"extra,omitempty"`
}

// WithVendorDefaultSeconds fills a missing duration with the one provider renders when a create
// names none (schemas.DefaultVideoSeconds: Veo's 8 seconds on Gemini and Vertex), read for
// d.Model. It is for the accounting row of a create only: the vendor reports no duration back
// and the task object never carries one (contract C5, TXE-6537), so without it the job has
// nothing to price by and is never charged. A duration already known is kept.
func (d VideoPricingDimensions) WithVendorDefaultSeconds(provider schemas.ModelProvider) VideoPricingDimensions {
	if d.Seconds != nil {
		return d
	}
	if seconds, ok := schemas.DefaultVideoSeconds(provider, d.Model); ok {
		d.Seconds = &seconds
	}
	return d
}

// MergedWith layers observed dimensions over captured ones: whatever the argument
// actually knows wins, and the receiver fills every remaining gap.
//
// The direction matters at settlement. The request is a statement of intent — a
// provider may clamp a duration, downscale a resolution, or return fewer clips than
// asked for — so the terminal response is authoritative wherever it says anything
// at all, and the submitted request is the fallback for everything it stays silent
// about (which, for most providers, is nearly everything).
func (d VideoPricingDimensions) MergedWith(observed VideoPricingDimensions) VideoPricingDimensions {
	out := d
	if observed.Model != "" {
		out.Model = observed.Model
	}
	if observed.RequestType != "" {
		out.RequestType = observed.RequestType
	}
	if observed.Seconds != nil {
		out.Seconds = observed.Seconds
	}
	if observed.Size != "" {
		out.Size = observed.Size
		out.SizeReported = observed.SizeReported
	}
	if observed.Resolution != "" {
		out.Resolution = observed.Resolution
	}
	if observed.Type != nil {
		out.Type = observed.Type
	}
	if observed.UpscaleFactor != nil {
		out.UpscaleFactor = observed.UpscaleFactor
	}
	if observed.TargetMegapixels != nil {
		out.TargetMegapixels = observed.TargetMegapixels
	}
	if observed.Audio != nil {
		out.Audio = observed.Audio
	}
	if observed.Mode != "" {
		out.Mode = observed.Mode
	}
	// A video input the request named stays one: a response that reports no input seconds
	// does not mean the job had no video input.
	if observed.VideoInput != nil && (out.VideoInput == nil || *observed.VideoInput) {
		out.VideoInput = observed.VideoInput
	}
	if observed.OutputTokens != nil {
		out.OutputTokens = observed.OutputTokens
	}
	if observed.InputTokens != nil {
		out.InputTokens = observed.InputTokens
	}
	// The vendor's own count of the input images it billed wins over the request's.
	if observed.InputImages != nil {
		out.InputImages = observed.InputImages
	}
	if observed.InputSeconds != nil {
		out.InputSeconds = observed.InputSeconds
	}
	if observed.VoiceReference != nil {
		out.VoiceReference = observed.VoiceReference
	}
	// A finished job reporting zero clips is a job that produced nothing, not a job
	// we lack a count for — but only the response can say that, so it only ever
	// overwrites upward from the request, which never carries a count.
	if observed.OutputCount > 0 {
		out.OutputCount = observed.OutputCount
	}
	if observed.ProviderCost != nil {
		out.ProviderCost = observed.ProviderCost
	}
	if observed.AspectRatio != "" {
		out.AspectRatio = observed.AspectRatio
	}
	if observed.OutputFormat != nil {
		out.OutputFormat = observed.OutputFormat
	}
	if len(observed.Extra) > 0 {
		// A fresh map: the receiver's Extra can be the request's own ExtraParams, which the
		// merge must not write into (TXE-7122).
		merged := make(map[string]any, len(out.Extra)+len(observed.Extra))
		maps.Copy(merged, out.Extra)
		maps.Copy(merged, observed.Extra)
		out.Extra = merged
	}
	return out
}

// VideoCostDetails is the outcome of pricing one video job. Priced separates "this
// costs nothing" from "no rate could be found", which the settlement engine treats
// as entirely different states.
type VideoCostDetails struct {
	Cost             float64
	Priced           bool
	ProviderCostUsed bool
	Breakdown        *schemas.BifrostCost
	// PricedResolution is the resolution tier that selected the rate band, or "" when a size
	// did (or nothing banded the job). The settlement records it, so a reprice prices from
	// the tier alone, or the size alone, exactly as settlement chose (TXE-7349): a reprice
	// cannot resolve a custom provider's base, so it must not rerun that choice.
	PricedResolution         string
	UnmeasuredBoundSeconds   int  // bound an unmeasurable video was charged up to, 0 when measured (TXE-7401)
	UnmeasuredChargedSeconds *int // seconds an unmeasurable video's charge priced, nil when measured (TXE-7401)
}

// unmeasuredVideoSeconds returns the seconds a job is priced on, and the bound applied (fork,
// TXE-7401). A job whose rendered length could not be measured (UnmeasuredDefaultSeconds set) is
// priced on the larger of the seconds its create named and a bound the caller cannot choose: the
// model's unmeasured_video_seconds where its pricing row (or an override) sets one, else the
// provider's default. A job that was measured, or never needed measuring, keeps its seconds and
// reports no bound. The settler sets dims.UnmeasuredDefaultSeconds only for an unmeasurable job; it
// is never persisted. The settlement records the bound it reports, so a later reprice can correct an
// honest output that merely could not be read.
func unmeasuredVideoSeconds(dims VideoPricingDimensions, pricing *configstoreTables.TableModelPricing) (*int, int) {
	if dims.UnmeasuredDefaultSeconds <= 0 {
		return dims.Seconds, 0
	}
	bound := dims.UnmeasuredDefaultSeconds
	if pricing != nil && pricing.UnmeasuredVideoSeconds != nil && *pricing.UnmeasuredVideoSeconds > 0 {
		bound = int(math.Ceil(*pricing.UnmeasuredVideoSeconds))
	}
	if dims.Seconds != nil && *dims.Seconds >= bound {
		return dims.Seconds, bound
	}
	return &bound, bound
}

// CalculateVideoCostDetails prices a video job from its merged dimensions.
//
// Resolution order is provider-reported cost, then the catalog rate, then nothing.
// A provider that hands back an exact figure is always right about its own bill, so
// no estimate is allowed to override it, unless the provider is configured to ignore its reported cost.
func (s *Store) CalculateVideoCostDetails(dims VideoPricingDimensions, provider schemas.ModelProvider, scopes *LookupScopes) VideoCostDetails {
	if dims.ProviderCost != nil && *dims.ProviderCost > 0 && !s.IsProviderCostIgnored(provider) {
		return VideoCostDetails{
			Cost:             *dims.ProviderCost,
			Priced:           true,
			ProviderCostUsed: true,
			Breakdown:        &schemas.BifrostCost{TotalCost: *dims.ProviderCost},
		}
	}

	requestType := dims.RequestType
	if requestType == "" {
		requestType = schemas.VideoGenerationRequest
	}

	var lookupScopes LookupScopes
	if scopes != nil {
		lookupScopes = *scopes
	}
	pricing := s.resolvePricing(schemas.RoutingInfo{Provider: provider, Model: dims.Model}, requestType, lookupScopes)
	if pricing == nil {
		return VideoCostDetails{}
	}
	// A custom provider's defaults are its base provider's. The caller that knows the base sets
	// it; otherwise the store's record of it is read, as the answer's own price reads it (fork,
	// TXE-9110).
	if dims.BaseProvider == "" {
		if base, ok := s.CustomProviderBase(provider); ok {
			dims.BaseProvider = base
		}
	}

	// Duration is the only basis wired today. Operation-selector jobs (upscale, 3d)
	// bill on factor or megapixels instead, and no rate for those is published to
	// the catalog yet — so they resolve to unpriced rather than being silently
	// billed as if they were a per-second generation of the same length.
	// The audio flag the create captured selects a band's with-audio rate where the model has
	// one (TXE-7306); an unstated flag takes the rendering provider's audio default.
	audio := VideoPricedWithAudio(dims.renderer(provider), dims.Audio)
	band := dims.bandSize(provider, pricing, audio)
	job := dims.job()
	job.inputVideoRateExempt = dims.InputVideoRateExemptFor(provider)
	seconds, bound := unmeasuredVideoSeconds(dims, pricing)
	breakdown := computeVideoCost(pricing, nil, seconds, band, dims.OutputCount, audio, job, serviceTier{})
	if seconds != dims.Seconds {
		// The bound raised the seconds, and it may only raise the charge. A model priced per clip
		// prices the requested length's clip, which a longer length misses: MiniMax Hailuo's 768p
		// 10s clip falls to the flat price at 30 s, or to nothing where there is none. The
		// requested length is charged when it costs more.
		requested := computeVideoCost(pricing, nil, dims.Seconds, band, dims.OutputCount, audio, job, serviceTier{})
		if requested != nil && (breakdown == nil || requested.TotalCost > breakdown.TotalCost) {
			breakdown, seconds = requested, dims.Seconds
		}
	}
	if breakdown == nil || breakdown.TotalCost <= 0 {
		return VideoCostDetails{}
	}
	details := VideoCostDetails{Cost: breakdown.TotalCost, Priced: true, Breakdown: breakdown, UnmeasuredBoundSeconds: bound}
	if bound > 0 {
		details.UnmeasuredChargedSeconds = seconds
	}
	if band != dims.Size {
		details.PricedResolution = band
	}
	return details
}

// BandResolution returns the resolution tier label that names a rate band: Resolution,
// else a "resolution" captured in Extra, else "". Extra covers job rows written before
// Resolution existed, which hold the tier only there, so a job in flight across the
// upgrade still settles at its band (TXE-7349).
func (d VideoPricingDimensions) BandResolution() string {
	if videoResolutionBand(d.Resolution) > 0 {
		return d.Resolution
	}
	if resolution, ok := d.Extra["resolution"].(string); ok && videoResolutionBand(resolution) > 0 {
		return resolution
	}
	return ""
}

// Where each provider's create converter reads the resolution tier from is
// schemas.VideoTierReaderFor (TXE-7349, TXE-7101): a tier the provider renders can set the band
// and one it never reads cannot. core's TestVideoTierReadersMatchConverters keeps that table in
// step with the converters.

// requestedTier is the resolution tier the request named and whether the provider that rendered
// the job reads it from where it was named. A tier the provider reads from either source counts
// as rendered.
func (d VideoPricingDimensions) requestedTier(renderer schemas.ModelProvider) (string, bool) {
	reader := schemas.VideoTierReaderFor(renderer)
	typed, typedKnown := tierFor(reader, d.Resolution)
	extraTier, _ := d.Extra["resolution"].(string)
	extra, extraKnown := tierFor(reader, extraTier)
	// Named both ways with different values, neither is trusted (conflictingTiers). Without rates
	// the larger is returned; bandSize compares the two by charge instead.
	if d.conflictingTiers() {
		if videoResolutionBand(extra) > videoResolutionBand(typed) {
			return extra, false
		}
		return typed, false
	}
	switch {
	case typed != "" && reader.Typed && typedKnown:
		return typed, true
	case extra != "" && reader.Extra && extraKnown:
		return extra, true
	case typed != "":
		return typed, false
	default:
		return extra, false
	}
}

// conflictingTiers reports whether the request named its tier both typed and in extra params, with
// different values. The converters disagree on which one is sent then: Gemini reads
// extra_params.resolution first, xAI and BytePlus the typed field, falling back to the extra only
// when the typed field is empty, whatever it holds. So neither can lower the price.
func (d VideoPricingDimensions) conflictingTiers() bool {
	extraTier, _ := d.Extra["resolution"].(string)
	typedRaw, extraRaw := strings.TrimSpace(d.Resolution), strings.TrimSpace(extraTier)
	return typedRaw != "" && extraRaw != "" && !strings.EqualFold(typedRaw, extraRaw)
}

// tierFor is the tier label a requested tier names a rate band by, or "" when it names none,
// and whether it is one the provider documents (VideoTierReader.Tiers; any band tier when the
// provider declares none). A tier the provider does not document is returned with false, so it
// is priced by the rule for a tier the provider may ignore (TXE-7101).
func tierFor(reader schemas.VideoTierReader, requested string) (string, bool) {
	if requested == "" {
		return "", false
	}
	if reader.Tiers != nil {
		if tier, ok := reader.Tiers[strings.ToLower(strings.TrimSpace(requested))]; ok {
			return tier, true
		}
	}
	if videoResolutionBand(requested) > 0 {
		return requested, reader.Tiers == nil
	}
	return "", false
}

func (d VideoPricingDimensions) renderer(provider schemas.ModelProvider) schemas.ModelProvider {
	if d.BaseProvider != "" {
		return d.BaseProvider
	}
	return provider
}

// bandSize returns what the rate band is read from (TXE-7349):
//   - a tier a settlement recorded as the one that set the band (ResolutionSettled), on a
//     reprice;
//   - a size the provider reported, which is what it rendered;
//   - else a requested tier the provider reads (see schemas.VideoTierReaderFor), which is what it
//     rendered whatever size was also asked for (Veo with size 3840x2160 and resolution 1080p
//     renders 1080p);
//   - else the requested size, or the unbanded rate when there is none, unless a tier the
//     provider may ignore costs more. A caller cannot lower the price with a tier the provider
//     never reads: the job is priced at the dearer of that tier and what it would cost without it.
func (d VideoPricingDimensions) bandSize(provider schemas.ModelProvider, pricing *configstoreTables.TableModelPricing, audio bool) string {
	if d.ResolutionSettled && videoResolutionBand(d.Resolution) > 0 {
		return d.Resolution
	}
	if d.SizeReported && videoResolutionBand(d.Size) > 0 {
		return d.Size
	}
	job := d.job()
	if d.conflictingTiers() {
		// Either tier may be the one rendered, so the job is charged the dearest of the two and the
		// size, by what each is charged: an override can price a lower band above a higher one.
		reader := schemas.VideoTierReaderFor(d.renderer(provider))
		extraTier, _ := d.Extra["resolution"].(string)
		best, bestCharge := d.Size, videoBandCharge(pricing, d.Size, audio, d.Seconds, job)
		for _, requested := range []string{d.Resolution, extraTier} {
			if tier, _ := tierFor(reader, requested); tier != "" {
				if charge := videoBandCharge(pricing, tier, audio, d.Seconds, job); charge > bestCharge {
					best, bestCharge = tier, charge
				}
			}
		}
		return best
	}
	tier, rendered := d.requestedTier(d.renderer(provider))
	if tier == "" {
		// A job that named no size and no tier renders its model's default tier, where Bifrost
		// knows one (Kling, whose task object reports no size; fork, TXE-9110).
		if d.Size == "" {
			if fallback, ok := schemas.DefaultVideoResolution(d.renderer(provider), d.Model); ok {
				return fallback
			}
		}
		return d.Size
	}
	if rendered {
		return tier
	}
	if videoBandCharge(pricing, tier, audio, d.Seconds, job) > videoBandCharge(pricing, d.Size, audio, d.Seconds, job) {
		return tier
	}
	return d.Size
}

// videoBandCharge is what a job of this length is charged when its band is read from size: the
// band's per-clip price for the length, else the job's per-second rate at the band (video-input,
// band, mode, unbanded) for its seconds. bandSize compares two sizes by it, so a model priced
// only per clip (MiniMax Hailuo's 768p and 1080p clips, TXE-7357) still prices a requested tier
// the provider may ignore when that tier is dearer.
func videoBandCharge(pricing *configstoreTables.TableModelPricing, size string, audio bool, seconds *int, job videoJob) float64 {
	band := videoResolutionBand(size)
	if clip := videoClipRate(pricing, band, seconds); clip != nil {
		return *clip
	}
	length := 1
	if seconds != nil && *seconds > 0 {
		length = *seconds
	}
	return videoJobOutputPerSecondRate(pricing, band, audio, job) * float64(length)
}

// InputVideoRateExemptFor reports whether the job is priced without input_cost_per_video_per_second:
// a generation rendered by a provider whose vendor takes no video input, judged by the base
// provider of a custom one (TXE-7351). Settlement records it so a reprice prices the same way.
func (d VideoPricingDimensions) InputVideoRateExemptFor(provider schemas.ModelProvider) bool {
	requestType := d.RequestType
	if requestType == "" {
		requestType = schemas.VideoGenerationRequest
	}
	return d.InputVideoRateExempt || !videoInputRateApplies(requestType, d.renderer(provider))
}

// TierOnlyResolution is the tier a settlement that could not be priced records: a tier the
// provider reads, unless the provider reported a size that names a band, and "" otherwise. It
// follows bandSize's first two rules, which need no rates: a reported size is what was rendered,
// and a read tier is rendered whatever size was requested (Veo with size 1280x720 and resolution
// 4k renders 4K). Without rates the dearer of an unread tier and the size cannot be told, so the
// record leaves that choice to the size; a reprice then never takes a cheaper tier the provider
// may ignore.
func (d VideoPricingDimensions) TierOnlyResolution(provider schemas.ModelProvider) string {
	if d.SizeReported && videoResolutionBand(d.Size) > 0 {
		return ""
	}
	if tier, rendered := d.requestedTier(d.renderer(provider)); rendered {
		return tier
	}
	return ""
}

// PricedMode returns the generation mode the job is priced at: Mode, else the "mode" the
// create carried in Extra (Replicate's Kling takes it as an extra param), else "".
func (d VideoPricingDimensions) PricedMode() string {
	if d.Mode != "" {
		return d.Mode
	}
	if mode, ok := d.Extra["mode"].(string); ok {
		return mode
	}
	return ""
}

// PricedHDR reports whether the job renders HDR: the "dynamic_range" the create carried in Extra
// is "hdr" (Kling 4.0, fork, TXE-9110).
func (d VideoPricingDimensions) PricedHDR() bool {
	dynamicRange, _ := d.Extra["dynamic_range"].(string)
	return dynamicRange == "hdr"
}

// job returns the dimensions computeVideoCost chooses a rate by beyond size and length.
func (d VideoPricingDimensions) job() videoJob {
	job := videoJob{
		mode:         d.PricedMode(),
		videoInput:   d.VideoInput != nil && *d.VideoInput,
		outputTokens: d.OutputTokens,
		inputTokens:  d.InputTokens,
		inputImages:  intValue(d.InputImages),
		hdr:          d.PricedHDR(),
		voice:        d.VoiceReference != nil && *d.VoiceReference,
	}
	if d.InputSeconds != nil {
		job.inputSeconds = *d.InputSeconds
	}
	return job
}

func intValue(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

// videoBillingExtraKeys are the extra params video pricing reads from VideoPricingDimensions.Extra:
// Kling's mode (PricedMode), Kling's dynamic range (PricedHDR) and the resolution tier a provider
// reads from extra_params (requestedTier). TestVideoBillingExtraKeysCoverEveryExtraRead parses this
// file and fails when pricing reads another key from Extra without it being listed here.
var videoBillingExtraKeys = []string{"mode", "dynamic_range", "resolution"}

// VideoBillingSelectors returns the extra params of a video create that choose its rate (see
// videoBillingExtraKeys), or nil when it carries none. It is what a job keeps of the extra params
// when the request's content may not be stored (TXE-7357): the rest of extra_params can carry the
// caller's content (prompts, reference URLs), and pricing reads none of it.
func VideoBillingSelectors(extra map[string]any) map[string]any {
	var out map[string]any
	for _, key := range videoBillingExtraKeys {
		if value, ok := extra[key].(string); ok {
			if out == nil {
				out = make(map[string]any, len(videoBillingExtraKeys))
			}
			out[key] = value
		}
	}
	return out
}

// videoInputExtraKeys are the extra params that carry a video create's input media: the last
// frame and the reference images (the copies the handlers keep, schemas.UnifiedVideoGenerationFields),
// Seedance's reference_videos and each provider's own first-frame name (videoNativeFirstFrameNames).
// ReadVideoInputs reads them, and pricing keeps only what it read (InputImages, VideoInput), never
// the media. TestVideoInputExtraKeysCoverEveryReadVideoInputsKey fails when ReadVideoInputs reads a
// key that is not listed here.
var videoInputExtraKeys = func() []string {
	keys := []string{"last_frame", "reference_images", "reference_videos", "voices"}
	for _, native := range videoNativeFirstFrameNames {
		keys = append(keys, native.name)
	}
	return keys
}()

// VideoPricingExtra returns the extra params a video job's pricing row keeps: all of them, less the
// input media (videoInputExtraKeys) and any value that is a data URL. A frame or a reference image
// is a URL or a whole base64 data URL, which has no place in a pricing row and is already counted
// where pricing reads it (TXE-7122). The billing selectors (videoBillingExtraKeys) are always kept,
// and every other knob stays as the research hatch on Extra describes.
//
// It returns extra itself when nothing is dropped, so a create with no media in its extra params
// allocates nothing; the result must then be treated as read-only, which MergedWith honours.
func VideoPricingExtra(extra map[string]any) map[string]any {
	if len(extra) == 0 {
		return nil
	}
	drop := 0
	for key, value := range extra {
		if isVideoMediaExtra(key, value) {
			drop++
		}
	}
	if drop == 0 {
		return extra
	}
	if drop == len(extra) {
		return nil
	}
	out := make(map[string]any, len(extra)-drop)
	for key, value := range extra {
		if !isVideoMediaExtra(key, value) {
			out[key] = value
		}
	}
	return out
}

// isVideoMediaExtra reports whether an extra param is input media a pricing row must not hold.
func isVideoMediaExtra(key string, value any) bool {
	if slices.Contains(videoBillingExtraKeys, key) {
		return false
	}
	if slices.Contains(videoInputExtraKeys, key) {
		return true
	}
	s, ok := value.(string)
	return ok && strings.HasPrefix(strings.TrimSpace(s), "data:")
}

// VideoRequestHasVideoInput reports whether a video create sends the vendor a video as input:
// a video_uri, or the reference_videos extra param that Seedance reads (BytePlus maps it to its
// reference_video content; Replicate passes extra params to the model as they are). provider is
// the one whose converter sends the request (a custom provider's base provider, TXE-7434); the
// answer does not depend on it, since every converter sends a video_uri or refuses the create
// (TXE-7374).
func VideoRequestHasVideoInput(provider schemas.ModelProvider, input *schemas.VideoGenerationInput, extra map[string]any) bool {
	return ReadVideoInputs(input, "", nil, extra).HasVideoInput(provider)
}

// VideoRequestInputImages counts the images a video create sends as input (fork, TXE-7409): the
// first frame (input_reference, else the provider's own name for it, videoNativeFirstFrameNames),
// the last frame and the reference images. The last frame and the
// reference images are read from their typed fields, else from the copy the handlers keep in the
// extra params under the same names. An image is a URL or data URL string, or an object with a
// non-empty "url" (xAI's own form, which its converter passes through from the extra params); a
// list holds reference images, and a bare string is not one. Those are the images the converters
// of the providers that price input images (MiniMax, xAI) send, which
// TestVideoRequestInputImagesMatchWhatTheConvertersSend checks; MiniMax refuses the forms it cannot
// send. A refused request never reaches the vendor, so it is never settled. provider is the one
// whose converter sends the request, as for VideoRequestHasVideoInput.
func VideoRequestInputImages(provider schemas.ModelProvider, input *schemas.VideoGenerationInput, lastFrame string, referenceImages []string, extra map[string]any) int {
	return ReadVideoInputs(input, lastFrame, referenceImages, extra).InputImages(provider)
}

// VideoInputs is what a video create carries as input, read without knowing which converter sends
// it (fork, TXE-7434). Part of it reaches the vendor only through some converters: a provider's
// own first-frame name (videoNativeFirstFrameNames). For a
// custom provider the converter is its base provider's, which core resolves only after the plugin
// pre-hooks run, so a capture made there keeps this and resolves it once the base is known
// (VideoPricingDimensions.ApplyVideoInputs). nativeFirstFrame is nil for nearly every request, so
// reading the inputs allocates nothing.
type VideoInputs struct {
	videoURI         bool                    // a non-empty input video_uri
	referenceVideos  bool                    // Seedance's reference_videos extra param
	firstFrame       bool                    // a non-empty input_reference
	nativeFirstFrame []schemas.ModelProvider // providers whose own first-frame name the extra params carry
	images           int                     // the last frame and the reference images
	voices           bool                    // Kling's voices extra param: the job cites a voice reference
}

// ReadVideoInputs reads a video create's inputs; see VideoRequestInputImages for the forms counted.
func ReadVideoInputs(input *schemas.VideoGenerationInput, lastFrame string, referenceImages []string, extra map[string]any) VideoInputs {
	var v VideoInputs
	if input != nil {
		v.videoURI = input.VideoURI != nil && strings.TrimSpace(*input.VideoURI) != ""
		v.firstFrame = input.InputReference != nil && strings.TrimSpace(*input.InputReference) != ""
	}
	switch refs := extra["reference_videos"].(type) {
	case []string:
		v.referenceVideos = len(refs) > 0
	case []any:
		v.referenceVideos = len(refs) > 0
	case string:
		v.referenceVideos = strings.TrimSpace(refs) != ""
	}
	switch voices := extra["voices"].(type) {
	case []string:
		v.voices = nonEmptyCount(voices) > 0
	case []any:
		v.voices = len(voices) > 0
	}
	if !v.firstFrame && len(extra) > 0 {
		for _, native := range videoNativeFirstFrameNames {
			if presentImage(extra[native.name]) {
				v.nativeFirstFrame = append(v.nativeFirstFrame, native.provider)
			}
		}
	}
	if strings.TrimSpace(lastFrame) != "" || presentImage(extra["last_frame"]) {
		v.images++
	}
	if refs := nonEmptyCount(referenceImages); refs > 0 {
		v.images += refs
	} else {
		switch refs := extra["reference_images"].(type) {
		case []string:
			v.images += nonEmptyCount(refs)
		case []any:
			for _, ref := range refs {
				if presentImage(ref) {
					v.images++
				}
			}
		}
	}
	return v
}

// HasVideoInput reports whether provider's converter sends a video as input. Every converter
// either sends a video_uri or refuses the create (Replicate and the OpenAI create form, which
// OpenAI, Azure's v1 videos and Volcengine send, map it to no vendor input and refuse it,
// TXE-7374), so a recorded job with one received it, whatever the
// provider.
func (v VideoInputs) HasVideoInput(provider schemas.ModelProvider) bool {
	return v.videoURI || v.referenceVideos
}

// InputImages counts the images provider's converter sends as input.
func (v VideoInputs) InputImages(provider schemas.ModelProvider) int {
	n := v.images
	if v.firstFrame || slices.Contains(v.nativeFirstFrame, provider) {
		n++
	}
	return n
}

// ApplyVideoInputs sets VideoInput and InputImages to what provider's converter sends of inputs.
// provider is the base provider of a custom one; the custom name still selects the rates.
func (d *VideoPricingDimensions) ApplyVideoInputs(provider schemas.ModelProvider, inputs VideoInputs) {
	d.VideoInput = nil
	if inputs.HasVideoInput(provider) {
		d.VideoInput = schemas.Ptr(true)
	}
	d.InputImages = nil
	// The count escapes only when there is one, so a text-only create allocates nothing for it.
	if n := inputs.InputImages(provider); n > 0 {
		images := n
		d.InputImages = &images
	}
	d.VoiceReference = nil
	if inputs.voices {
		d.VoiceReference = schemas.Ptr(true)
	}
}

// videoNativeFirstFrameNames are the vendors' own names for the first frame that a converter
// passes through from the extra params when input_reference is not set (fork, TXE-7409): xAI's
// "image", which may carry its {"url": ...} object, which input_reference cannot hold, so
// CheckExtraParamPriceFieldsFor lets it through. Another provider passes the name through as an
// unknown field, not an image, so it is counted only for the provider listed.
// TestVideoRequestInputImagesMatchWhatTheConvertersSend checks the count against each converter.
// A list, not a map: every create scans it, and ranging over a map costs more than the scan.
var videoNativeFirstFrameNames = []struct {
	provider schemas.ModelProvider
	name     string
}{
	{schemas.XAI, "image"},
}

// presentImage reports whether an extra-param value names an image: a non-empty URL or data URL
// string, or an object with a non-empty "url" string (xAI's {"url": ...}).
func presentImage(v any) bool {
	switch v := v.(type) {
	case string:
		return strings.TrimSpace(v) != ""
	case map[string]any:
		url, ok := v["url"].(string)
		return ok && strings.TrimSpace(url) != ""
	}
	return false
}

func nonEmptyCount(values []string) int {
	n := 0
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			n++
		}
	}
	return n
}

// videoClipCount counts the billable clips in outputs, skipping image outputs such as a task's last frame.
func videoClipCount(outputs []schemas.VideoOutput) int {
	n := 0
	for i := range outputs {
		if !strings.HasPrefix(outputs[i].ContentType, "image/") {
			n++
		}
	}
	return n
}

// VideoDimensionsFromResponse reads back everything a terminal video response
// actually reports. What that amounts to varies enormously by provider — OpenAI
// echoes model, duration and size; several others report only a status and a URL —
// which is precisely why the submitted request is kept as the fallback.
// VideoSeconds reads a video duration as the whole seconds a per-second rate is multiplied by.
// Vendors report a rendered clip's length with a fraction (Kling "5.1", xAI 6.04, DashScope
// 5.0), which is rounded to the nearest second, and never below one second for a clip that has
// a length. ok is false for a value that is not a positive number, such as "auto". A fraction
// that was dropped instead left the job with no duration, and it settled unpriced (TXE-7297).
func VideoSeconds(value string) (seconds int, ok bool) {
	value = strings.TrimSpace(value)
	if whole, err := strconv.Atoi(value); err == nil {
		if whole <= 0 {
			return 0, false
		}
		return whole, true
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed <= 0 {
		return 0, false
	}
	return max(1, int(math.Round(parsed))), true
}

// VideoPricedSeconds is the whole seconds a terminal video response is priced by: the output
// seconds the vendor reports billing (usage.output_billed_seconds: Kling 4.0 and 4.0 Flash bill
// the target duration, which the rendered clip can miss by a fraction or more; fork, TXE-9110),
// else the clip's reported seconds. ok is false when the response reports neither.
func VideoPricedSeconds(resp *schemas.BifrostVideoGenerationResponse) (int, bool) {
	if resp.Usage != nil && resp.Usage.OutputBilledSeconds != nil {
		if seconds, ok := VideoSeconds(strconv.FormatFloat(*resp.Usage.OutputBilledSeconds, 'f', -1, 64)); ok {
			return seconds, true
		}
	}
	if resp.Seconds != nil {
		return VideoSeconds(*resp.Seconds)
	}
	return 0, false
}

func VideoDimensionsFromResponse(resp *schemas.BifrostVideoGenerationResponse) VideoPricingDimensions {
	if resp == nil {
		return VideoPricingDimensions{}
	}
	dims := VideoPricingDimensions{
		Model:        resp.Model,
		Size:         resp.Size,
		SizeReported: resp.Size != "",
		OutputCount:  videoClipCount(resp.Videos),
	}
	if seconds, ok := VideoPricedSeconds(resp); ok {
		dims.Seconds = &seconds
	}
	if resp.Usage != nil && resp.Usage.Cost != nil && resp.Usage.Cost.TotalCost > 0 {
		total := resp.Usage.Cost.TotalCost
		dims.ProviderCost = &total
	}
	// Fork (TXE-7357): the output video tokens and the input video seconds the vendor billed.
	if resp.Usage != nil {
		if resp.Usage.OutputTokens != nil && *resp.Usage.OutputTokens > 0 {
			tokens := *resp.Usage.OutputTokens
			dims.OutputTokens = &tokens
		}
		// Fork (TXE-9111): the input tokens, which Gemini Omni reports for every modality.
		if resp.Usage.InputTokens != nil && *resp.Usage.InputTokens > 0 {
			tokens := *resp.Usage.InputTokens
			dims.InputTokens = &tokens
		}
		if resp.Usage.InputSeconds != nil && *resp.Usage.InputSeconds > 0 {
			dims.VideoInput = schemas.Ptr(true)
			seconds := *resp.Usage.InputSeconds
			dims.InputSeconds = &seconds
		}
		// Fork (TXE-7409): the input images the vendor billed, when it reports them.
		if resp.Usage.InputImages != nil && *resp.Usage.InputImages >= 0 {
			images := *resp.Usage.InputImages
			dims.InputImages = &images
		}
	}
	return dims
}
