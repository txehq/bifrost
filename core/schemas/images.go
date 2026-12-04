package schemas

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type ImageEventType string

const (
	ImageGenerationEventTypePartial   ImageEventType = "image_generation.partial_image"
	ImageGenerationEventTypeCompleted ImageEventType = "image_generation.completed"
	ImageGenerationEventTypeError     ImageEventType = "error"
	ImageEditEventTypePartial         ImageEventType = "image_edit.partial_image"
	ImageEditEventTypeCompleted       ImageEventType = "image_edit.completed"
	ImageEditEventTypeError           ImageEventType = "error"
)

// BifrostImageGenerationRequest represents an image generation request in bifrost format
type BifrostImageGenerationRequest struct {
	Provider       ModelProvider              `json:"provider"`
	Model          string                     `json:"model"`
	Input          *ImageGenerationInput      `json:"input"`
	Params         *ImageGenerationParameters `json:"params,omitempty"`
	Fallbacks      []Fallback                 `json:"fallbacks,omitempty"`
	RawRequestBody []byte                     `json:"-"`
	// TaskControl holds the task control fields of an image task create (fork, TXE-6431,
	// contract C7 BF12). Only POST /v1/images/generations/tasks sets it; the sync route leaves
	// it nil, so a field of the same name stays an extra param there, as before.
	TaskControl *TaskControlParameters `json:"-"`
}

// GetRawRequestBody implements utils.RequestBodyGetter.
func (b *BifrostImageGenerationRequest) GetRawRequestBody() []byte {
	return b.RawRequestBody
}

type ImageGenerationInput struct {
	Prompt string `json:"prompt"`
}

type ImageGenerationParameters struct {
	N                 *int                   `json:"n,omitempty"`                   // Number of images (1-10)
	Background        *string                `json:"background,omitempty"`          // "transparent", "opaque", "auto"
	Moderation        *string                `json:"moderation,omitempty"`          // "low", "auto"
	PartialImages     *int                   `json:"partial_images,omitempty"`      // 0-3
	Size              *string                `json:"size,omitempty"`                // "256x256", "512x512", "1024x1024", "1792x1024", "1024x1792", "1536x1024", "1024x1536", "auto"
	Quality           *string                `json:"quality,omitempty"`             // "auto", "high", "medium", "low", "hd", "standard"
	OutputCompression *int                   `json:"output_compression,omitempty"`  // compression level (0-100%)
	OutputFormat      *string                `json:"output_format,omitempty"`       // "png", "webp", "jpeg"
	Style             *string                `json:"style,omitempty"`               // "natural", "vivid"
	Type              *string                `json:"type,omitempty"`                // operation selector, e.g. "vectorize"
	ResponseFormat    *string                `json:"response_format,omitempty"`     // "url", "b64_json"
	Seed              *int                   `json:"seed,omitempty"`                // seed for image generation
	NegativePrompt    *string                `json:"negative_prompt,omitempty"`     // negative prompt for image generation
	NumInferenceSteps *int                   `json:"num_inference_steps,omitempty"` // number of inference steps
	User              *string                `json:"user,omitempty"`
	InputImages       []string               `json:"input_images,omitempty"`      // input images for image generation, base64 encoded or URL
	AspectRatio       *string                `json:"aspect_ratio,omitempty"`      // aspect ratio of the image
	Resolution        TolerantString         `json:"resolution,omitempty"`        // fork (TXE-6518): unified resolution tier, e.g. "1K", "2K", "4K"; see UnifiedImageFields
	SceneImage        *string                `json:"scene_image,omitempty"`       // fork (TXE-9122): one scene reference image, base64 or URL
	StyleImage        *string                `json:"style_image,omitempty"`       // fork (TXE-9122): one style reference image, base64 or URL
	SubjectImage      *string                `json:"subject_image,omitempty"`     // fork (TXE-9319): one subject reference image, base64 or URL
	LongImageSkill    *string                `json:"long_image_skill,omitempty"`  // fork (TXE-9319): a long image's skill, e.g. "ecommerce", "webpage"
	LongImageLength   *string                `json:"long_image_length,omitempty"` // fork (TXE-9319): a long image's length, e.g. "short", "medium", "long"
	ExtraParams       map[string]interface{} `json:"-"`
}

// UnifiedImageFields are the image generation and edit fields that became unified in the fork
// (TXE-6518). The HTTP handlers parse them into the typed parameters and also keep them in
// ExtraParams under the same name, because before they were unified they reached providers only as
// extra params and some providers still read them from there. A provider that converts the typed
// field deletes the extra.
var UnifiedImageFields = []string{"resolution"}

// BifrostImageGenerationResponse represents the image generation response in bifrost format
type BifrostImageGenerationResponse struct {
	ID      string      `json:"id,omitempty"`
	Created int64       `json:"created,omitempty"`
	Model   string      `json:"model,omitempty"`
	Data    []ImageData `json:"data"`

	*ImageGenerationResponseParameters

	// Fork (TXE-6518, contract C6 BF10): images the vendor blocked while returning 200. Blocked images
	// take no slot in Data; FilteredCount is how many were blocked and Reasons are the vendor's
	// reason codes verbatim. When every image was blocked, Data is an empty array, never null.
	ContentFilter *ContentFilterInfo `json:"content_filter,omitempty"`

	// Fork (TXE-7051, contract C9): Unix seconds after which the links in Data stop working, for a
	// vendor that documents a fixed link lifetime (see ImageLinkLifetimes). Nil when the response
	// carries no link, or the vendor documents no lifetime.
	ExpiresAt *int64 `json:"expires_at,omitempty"`

	// Fork (TXE-7372): the processing tier the vendor reports it served (Gemini
	// usageMetadata.serviceTier, Vertex trafficType). Priority image output tokens are priced
	// at their own rate, so cost reads it. Carried internally like BifrostLLMUsage.ServiceTier:
	// json:"-" keeps the image response shape unchanged, and the logging plugin persists it in
	// the log row's service_tier column so a recalculation reprices at the served tier.
	ServiceTier *BifrostServiceTier `json:"-"`

	LargeResponseUnread bool `json:"-"` // the answer was streamed to the caller unread; see MarkLargeResponseUnread (TXE-7017)

	// BilledParameters are the pricing dimensions a raw request body asked for (TXE-7502), read by
	// the provider because core never parsed that body (RawImageBodyReader), never serialised.
	// When set, BackfillParams fills the response's parameters from them and reads no pricing
	// dimension from the typed request, which the raw body does not follow. Vendor-reported values
	// still win.
	BilledParameters *ImageGenerationResponseParameters `json:"-"`
	// BilledInputImages is the number of input images the raw body carries, used with
	// BilledParameters in place of the typed request's count.
	BilledInputImages int `json:"-"`

	Usage       *ImageUsage                `json:"usage,omitempty"`
	ExtraFields BifrostResponseExtraFields `json:"extra_fields"`
}

// MarkLargeResponseUnread marks a response whose vendor answer was streamed to the caller unread
// (large-response mode, fork TXE-7017), before BackfillParams runs. Bifrost never read that answer,
// so Data is empty and the vendor's usage, which follows the base64 images, is unknown. The empty Data is not what the
// vendor delivered, so usage.output_images is left unset instead of being written as 0, and the
// cost path is given the images the request asked for (n, 1 when unset) through the internal
// NImages count, priced at the request's size and quality like any image response. Before, the
// post-hooks saw output_images 0 and the call was priced as no images, or one. A count the
// provider decoded from the vendor's own usage is kept.
func (r *BifrostImageGenerationResponse) MarkLargeResponseUnread(req *BifrostRequest) {
	if r == nil {
		return
	}
	if r.Usage != nil && r.Usage.OutputImages != nil {
		return
	}
	r.LargeResponseUnread = true
	if r.Usage == nil {
		r.Usage = &ImageUsage{}
	}
	if r.Usage.OutputTokensDetails == nil {
		r.Usage.OutputTokensDetails = &ImageTokenDetails{}
	}
	if r.Usage.OutputTokensDetails.NImages == 0 {
		r.Usage.OutputTokensDetails.NImages = requestedImageCount(req)
	}
}

// requestedImageCount is the n an image generation, edit or variation request asks for, or 1,
// the vendors' default.
func requestedImageCount(req *BifrostRequest) int {
	var n *int
	if req != nil {
		switch {
		case req.ImageGenerationRequest != nil && req.ImageGenerationRequest.Params != nil:
			n = req.ImageGenerationRequest.Params.N
		case req.ImageEditRequest != nil && req.ImageEditRequest.Params != nil:
			n = req.ImageEditRequest.Params.N
		case req.ImageVariationRequest != nil && req.ImageVariationRequest.Params != nil:
			n = req.ImageVariationRequest.Params.N
		}
	}
	if n != nil && *n > 0 {
		return *n
	}
	return 1
}

// ImageLinkLifetimes is how long each vendor documents its image result links to work (fork,
// TXE-7051, contract C9). It is the one place a lifetime is written: BackfillParams turns it into
// expires_at on every sync image response of the provider, so a provider's converter sets
// nothing and cannot forget it. A vendor that documents no fixed lifetime has no row, and its
// responses carry no expires_at. A custom provider is not looked up: Bifrost does not know which
// vendor is behind it.
//
// Sources: BytePlus ModelArk Seedream ("the link is valid for 24 hours"), which ModelArk serves on
// the same host (TXE-10000), VolcEngine Ark Seedream (volcengine.com/docs/82379/1541523, read
// 2026-12-04: the link "24 小时内失效", invalid after 24 hours), MiniMax image
// generation (URLs expire after 24 hours), Tencent TokenHub Hy image (signed URLs valid for 12
// hours), Alibaba Model Studio Qwen-Image and Z-Image (links "are valid for only 24 hours").
// TestImageLinkLifetimesMatchProviderDocs fails when a provider page documents an image link
// lifetime that has no row here.
var ImageLinkLifetimes = map[ModelProvider]time.Duration{
	BytePlus:   24 * time.Hour,
	ModelArk:   24 * time.Hour,
	Volcengine: 24 * time.Hour,
	MiniMax:    24 * time.Hour,
	Tencent:    12 * time.Hour,
	DashScope:  24 * time.Hour,
}

// BackfillParams populates response fields from the original request that are needed
// for cost calculation but may not be returned by the provider.
// - NumInputImages on ImageUsage (count of input images from the request)
// - Size on ImageGenerationResponseParameters (from request params if not in response)
// - Quality (low, medium, high, auto) only
// - AspectRatio on ImageGenerationResponseParameters (from request params if not in response)
//
// It also keeps Data an array (fork, TXE-6518, contract C6): a response whose every image the
// vendor blocked carries "data": [] next to its content_filter, never "data": null.
//
// And it writes usage.output_images (fork, TXE-6438, contract C5), see fillOutputImages.
//
// And it writes expires_at for a vendor with a documented link lifetime (fork, TXE-7051,
// contract C9), see fillExpiresAt.
func (r *BifrostImageGenerationResponse) BackfillParams(req *BifrostRequest) {
	if r == nil {
		return
	}
	if r.Data == nil {
		r.Data = []ImageData{}
	}
	r.fillOutputImages()
	if req == nil {
		return
	}
	provider, _, _ := req.GetRequestFields()
	r.fillExpiresAt(provider, time.Now)
	if r.BilledParameters != nil {
		// A raw body (TXE-7502): its own reading, not the typed request's, is what it is billed at.
		r.backfillBilledParameters(req)
		return
	}
	numInputImages, size, quality, aspectRatio := getNumInputImagesSizeQualityAndAspectRatioFromRequest(req)

	// Backfill Model from whichever inner request carries it. Some provider APIs
	// (notably OpenAI /v1/images/*) omit model in the response body.
	if r.Model == "" {
		switch {
		case req.ImageGenerationRequest != nil:
			r.Model = req.ImageGenerationRequest.Model
		case req.ImageEditRequest != nil:
			r.Model = req.ImageEditRequest.Model
		case req.ImageVariationRequest != nil:
			r.Model = req.ImageVariationRequest.Model
		}
	}

	// Backfill NumInputImages
	if numInputImages > 0 {
		if r.Usage == nil {
			r.Usage = &ImageUsage{}
		}
		r.Usage.NumInputImages = numInputImages
	}

	// Backfill Size if not already present from provider response
	if size != "" && (r.ImageGenerationResponseParameters == nil || r.ImageGenerationResponseParameters.Size == "") {
		if r.ImageGenerationResponseParameters == nil {
			r.ImageGenerationResponseParameters = &ImageGenerationResponseParameters{}
		}
		r.ImageGenerationResponseParameters.Size = size
	}

	// Backfill Quality if not already present from provider response
	if quality != "" && (r.ImageGenerationResponseParameters == nil || r.ImageGenerationResponseParameters.Quality == "") {
		if r.ImageGenerationResponseParameters == nil {
			r.ImageGenerationResponseParameters = &ImageGenerationResponseParameters{}
		}
		r.ImageGenerationResponseParameters.Quality = quality
	}

	// Backfill AspectRatio if not already present from provider response
	if aspectRatio != "" && (r.ImageGenerationResponseParameters == nil || r.ImageGenerationResponseParameters.AspectRatio == "") {
		if r.ImageGenerationResponseParameters == nil {
			r.ImageGenerationResponseParameters = &ImageGenerationResponseParameters{}
		}
		r.ImageGenerationResponseParameters.AspectRatio = aspectRatio
	}

	// Backfill Resolution and NumInferenceSteps (fork, TXE-7356) if the vendor reported neither.
	resolution, steps := getImageResolutionAndStepsFromRequest(req)
	if resolution != "" && (r.ImageGenerationResponseParameters == nil || r.ImageGenerationResponseParameters.Resolution == "") {
		if r.ImageGenerationResponseParameters == nil {
			r.ImageGenerationResponseParameters = &ImageGenerationResponseParameters{}
		}
		r.ImageGenerationResponseParameters.Resolution = resolution
	}
	if steps != nil && (r.ImageGenerationResponseParameters == nil || r.ImageGenerationResponseParameters.NumInferenceSteps == nil) {
		if r.ImageGenerationResponseParameters == nil {
			r.ImageGenerationResponseParameters = &ImageGenerationResponseParameters{}
		}
		r.ImageGenerationResponseParameters.NumInferenceSteps = steps
	}
}

// backfillBilledParameters fills the response from BilledParameters, the pricing dimensions a raw
// body asked for (TXE-7502), where the vendor reported none of its own. The typed request gives
// only the model.
func (r *BifrostImageGenerationResponse) backfillBilledParameters(req *BifrostRequest) {
	if r.Model == "" {
		_, model, _ := req.GetRequestFields()
		r.Model = model
	}
	if r.BilledInputImages > 0 {
		if r.Usage == nil {
			r.Usage = &ImageUsage{}
		}
		r.Usage.NumInputImages = r.BilledInputImages
	}
	billed := r.BilledParameters
	if r.ImageGenerationResponseParameters == nil {
		r.ImageGenerationResponseParameters = &ImageGenerationResponseParameters{}
	}
	params := r.ImageGenerationResponseParameters
	if params.Size == "" {
		params.Size = billed.Size
	}
	if params.Quality == "" {
		params.Quality = billed.Quality
	}
	if params.AspectRatio == "" {
		params.AspectRatio = billed.AspectRatio
	}
	if params.Resolution == "" {
		params.Resolution = billed.Resolution
	}
	if params.NumInferenceSteps == nil && billed.NumInferenceSteps != nil {
		steps := *billed.NumInferenceSteps
		params.NumInferenceSteps = &steps
	}
}

// getImageResolutionAndStepsFromRequest returns the resolution tier and inference step count the
// image request asked for (fork, TXE-7356). Resolution is the larger tier of the unified field and
// the "resolution" extra param. Steps are the larger of the unified num_inference_steps and a
// "steps" extra param (the native name on Stability's Bedrock API, which forwards the extra and
// ignores the unified field), so a request cannot be billed for fewer steps than the vendor ran.
func getImageResolutionAndStepsFromRequest(req *BifrostRequest) (resolution string, steps *int) {
	if req == nil {
		return "", nil
	}
	var extra map[string]interface{}
	switch {
	case req.ImageGenerationRequest != nil && req.ImageGenerationRequest.Params != nil:
		p := req.ImageGenerationRequest.Params
		resolution, steps, extra = string(p.Resolution), p.NumInferenceSteps, p.ExtraParams
	case req.ImageEditRequest != nil && req.ImageEditRequest.Params != nil:
		p := req.ImageEditRequest.Params
		resolution, steps, extra = string(p.Resolution), p.NumInferenceSteps, p.ExtraParams
	default:
		return "", nil
	}
	// Some providers forward the "resolution" extra and others the unified field, so when both name
	// a tier of the same family and differ, the larger is billed: never less than the vendor may
	// have rendered. An extra that is not a known tier never replaces the unified field.
	if r, ok := extra["resolution"].(string); ok {
		extraFamily, extraSize := ImageResolutionTier(r)
		typedFamily, typedSize := ImageResolutionTier(resolution)
		switch {
		case extraFamily == "":
		case strings.TrimSpace(resolution) == "" || typedFamily == "":
			resolution = r
		case extraFamily == typedFamily && extraSize > typedSize:
			resolution = r
		}
	}
	if steps != nil {
		copied := *steps
		steps = &copied
	}
	if n, ok := SafeExtractIntPointer(extra["steps"]); ok && n != nil && (steps == nil || *n > *steps) {
		copied := *n
		steps = &copied
	}
	return strings.TrimSpace(resolution), steps
}

// fillOutputImages writes usage.output_images as the number of images the vendor delivered in
// Data (fork, TXE-6438, contract C5, shared by every image vendor). Data holds exactly what the
// vendor returned: images it blocked take no slot (see ContentFilter), so the length is the
// vendor's delivered count, not a request parameter or a Bifrost default, and a response whose
// every image was blocked reports 0. An image count a provider already decoded from the vendor's
// own usage report is kept unchanged. Without this, a vendor that reports no usage at all (an
// OpenAI-compatible reseller such as Vercel AI Gateway) left the response with no readable count:
// the internal NImages and NumInputImages counts are never serialised.
func (r *BifrostImageGenerationResponse) fillOutputImages() {
	if r.LargeResponseUnread || (r.Usage != nil && r.Usage.OutputImages != nil) {
		return
	}
	if r.Usage == nil {
		r.Usage = &ImageUsage{}
	}
	r.Usage.OutputImages = new(len(r.Data))
}

// fillExpiresAt writes expires_at as the creation time plus the vendor's documented link lifetime
// (fork, TXE-7051, contract C9). The creation time is the vendor's own created when the response
// carries one, and the time the answer was read otherwise. It writes nothing when the provider
// has no documented lifetime, when a converter already set a vendor-reported expiry, or when the
// response carries no link (bytes do not expire). A provider without a row costs one map lookup.
func (r *BifrostImageGenerationResponse) fillExpiresAt(provider ModelProvider, now func() time.Time) {
	lifetime, ok := ImageLinkLifetimes[provider]
	if !ok || r.ExpiresAt != nil {
		return
	}
	hasLink := false
	for i := range r.Data {
		if r.Data[i].URL != "" {
			hasLink = true
			break
		}
	}
	if !hasLink {
		return
	}
	created := r.Created
	if created <= 0 {
		created = now().Unix()
	}
	r.ExpiresAt = new(created + int64(lifetime/time.Second))
}

// getNumInputImagesSizeQualityAndAspectRatioFromRequest extracts request params for cost
// calculation and logging. Quality is only returned when it is one of low, medium, high, auto.
// EstimatedImageUsage is what Bifrost estimates the vendor billed for an image request whose
// answer the response limit (client.max_response_body_size_mb) refused unread (fork, TXE-7302):
// the images the request asked for, its input images, and the size, quality, resolution tier and
// inference steps it named. It is never the vendor's count. Core puts it on the refusal's
// BifrostErrorExtraFields.EstimatedImageUsage, which is never serialised, so the refusal stays
// bifrost_internal and Tokun does not charge the caller (contract C6); governance charges it to the
// virtual key's budget under billed_reason estimated_images_on_response_limit.
type EstimatedImageUsage struct {
	OutputImages int
	InputImages  int
	Size         string
	Quality      string
	Resolution   string
	Steps        *int
}

// EstimateImageUsageFromRequest returns the usage an image generation, edit or variation
// request fixes: n images (1 when the request names none, the vendors' default), its input
// images, and the size, quality, resolution and steps it names, read the way a delivered
// response's billing reads them (BackfillParams). Any other request is nil: its price is not
// fixed by the request.
func EstimateImageUsageFromRequest(req *BifrostRequest) *EstimatedImageUsage {
	if req == nil {
		return nil
	}
	var n *int
	switch {
	case req.ImageGenerationRequest != nil:
		if p := req.ImageGenerationRequest.Params; p != nil {
			n = p.N
		}
	case req.ImageEditRequest != nil:
		if p := req.ImageEditRequest.Params; p != nil {
			n = p.N
		}
	case req.ImageVariationRequest != nil:
		if p := req.ImageVariationRequest.Params; p != nil {
			n = p.N
		}
	default:
		return nil
	}
	estimate := &EstimatedImageUsage{OutputImages: 1}
	if n != nil && *n > 0 {
		estimate.OutputImages = *n
	}
	estimate.InputImages, estimate.Size, estimate.Quality, _ = getNumInputImagesSizeQualityAndAspectRatioFromRequest(req)
	estimate.Resolution, estimate.Steps = getImageResolutionAndStepsFromRequest(req)
	return estimate
}

func getNumInputImagesSizeQualityAndAspectRatioFromRequest(req *BifrostRequest) (numInputImages int, size string, quality string, aspectRatio string) {
	if req == nil {
		return 0, "", "", ""
	}

	switch {
	case req.ImageGenerationRequest != nil:
		if req.ImageGenerationRequest.Params != nil {
			p := req.ImageGenerationRequest.Params
			numInputImages = len(p.InputImages)
			if p.Size != nil {
				size = *p.Size
			}
			if p.Quality != nil {
				quality = normalizeImageQuality(*p.Quality)
			}
			if p.AspectRatio != nil {
				aspectRatio = *p.AspectRatio
			}
		}
	case req.ImageEditRequest != nil:
		if req.ImageEditRequest.Input != nil {
			numInputImages = len(req.ImageEditRequest.Input.Images)
		}
		if req.ImageEditRequest.Params != nil {
			p := req.ImageEditRequest.Params
			if p.Size != nil {
				size = *p.Size
			}
			if p.Quality != nil {
				quality = normalizeImageQuality(*p.Quality)
			}
			if p.AspectRatio != nil {
				aspectRatio = *p.AspectRatio
			}
		}
	case req.ImageVariationRequest != nil:
		if req.ImageVariationRequest.Input != nil {
			numInputImages = 1
		}
		if req.ImageVariationRequest.Params != nil && req.ImageVariationRequest.Params.Size != nil {
			size = *req.ImageVariationRequest.Params.Size
		}
	}
	return numInputImages, size, quality, aspectRatio
}

// ImageResolutionTierK and ImageResolutionTierPixels are the two families of image resolution
// tier vendors name (fork, TXE-7356): "0.5K" to "4K", and a pixel edge, "512" to "1536". Tiers
// are ordered only within a family.
const (
	ImageResolutionTierK      = "k"
	ImageResolutionTierPixels = "pixels"
)

// imageResolutionTiers is every resolution tier a vendor takes, by its upper-cased label: the
// family and its order within the family. A label not listed here is not a tier.
var imageResolutionTiers = map[string]struct {
	family string
	size   float64
}{
	"0.5K": {ImageResolutionTierK, 0.5}, "1K": {ImageResolutionTierK, 1}, "1.5K": {ImageResolutionTierK, 1.5},
	"2K": {ImageResolutionTierK, 2}, "4K": {ImageResolutionTierK, 4}, "8K": {ImageResolutionTierK, 8},
	"512": {ImageResolutionTierPixels, 512}, "1024": {ImageResolutionTierPixels, 1024}, "1536": {ImageResolutionTierPixels, 1536},
}

// ImageResolutionTierForSize returns the K tier a "WxH" size falls in: "1K" up to 1024 on both
// edges, "2K" up to 2048, "4K" up to 4096, and "" for a larger or malformed size. Providers that
// take a tier send this one for a size (Gemini, Replicate's nano-banana, through
// utils.ConvertSizeToAspectRatioAndResolution), and the cost path prices a size by it when the
// request named no tier (fork, TXE-7356), so the two cannot drift apart.
func ImageResolutionTierForSize(size string) string {
	w, h, ok := strings.Cut(strings.TrimSpace(size), "x")
	if !ok {
		return ""
	}
	width, err1 := strconv.Atoi(w)
	height, err2 := strconv.Atoi(h)
	if err1 != nil || err2 != nil || width <= 0 || height <= 0 {
		return ""
	}
	switch {
	case width <= 1024 && height <= 1024:
		return "1K"
	case width <= 2048 && height <= 2048:
		return "2K"
	case width <= 4096 && height <= 4096:
		return "4K"
	}
	return ""
}

// ImageResolutionTier returns the family and order of a resolution tier label, matched
// case-insensitively ("2k" is "2K"), or an empty family for a value that is not a known tier.
func ImageResolutionTier(label string) (family string, size float64) {
	t, ok := imageResolutionTiers[strings.ToUpper(strings.TrimSpace(label))]
	if !ok {
		return "", 0
	}
	return t.family, t.size
}

// normalizeImageQuality returns the quality string only if the datasheet prices it: low, medium,
// high and auto (gpt-image), hd and standard (dall-e-3), and xhigh and max (fork, TXE-7356: before
// it, hd and standard were discarded here, so a dall-e-3 image priced only by its joint size and
// quality rate billed $0). Other values are discarded and return empty.
func normalizeImageQuality(q string) string {
	switch q {
	case "low", "medium", "high", "auto", "hd", "standard", "xhigh", "max":
		return q
	default:
		return ""
	}
}

type ImageGenerationResponseParameters struct {
	Background   string `json:"background,omitempty"`
	OutputFormat string `json:"output_format,omitempty"`
	Quality      string `json:"quality,omitempty"`
	Size         string `json:"size,omitempty"`
	AspectRatio  string `json:"aspect_ratio,omitempty"`
	// Resolution and NumInferenceSteps echo the request (fork, TXE-7356): some vendors price an
	// image by the resolution tier asked for ("1K", "2K") or by the steps it ran, and the cost
	// path reads only the response. BackfillParams fills them; a vendor that reports its own wins.
	Resolution        string    `json:"resolution,omitempty"`
	NumInferenceSteps *int      `json:"num_inference_steps,omitempty"`
	FinishReasons     []*string `json:"finish_reasons,omitempty"`
	Seeds             []int     `json:"seeds,omitempty"`
	// LongImageSkill and LongImageLength are a long image create's pricing dimensions (fork,
	// TXE-9319, Kling Image 4.0's long image), set by the provider, never serialised.
	LongImageSkill  string `json:"-"`
	LongImageLength string `json:"-"`
}

type ImageData struct {
	ID            string           `json:"id,omitempty"` // provider-side asset identifier, when one is assigned
	URL           string           `json:"url,omitempty"`
	B64JSON       string           `json:"b64_json,omitempty"`
	RevisedPrompt string           `json:"revised_prompt,omitempty"`
	Index         int              `json:"index"`
	Detections    []ImageDetection `json:"detections,omitempty"`
}

// ImageDetection is a region located by a masking or segmentation model. Coordinates are absolute
// pixels in the input image's own coordinate space, not normalized.
type ImageDetection struct {
	XMin int `json:"x_min"`
	YMin int `json:"y_min"`
	XMax int `json:"x_max"`
	YMax int `json:"y_max"`
}

type ImageUsage struct {
	InputTokens         int                `json:"input_tokens,omitempty"` // Always text tokens unless InputTokensDetails is not nil
	InputTokensDetails  *ImageTokenDetails `json:"input_tokens_details,omitempty"`
	TotalTokens         int                `json:"total_tokens,omitempty"`
	OutputTokens        int                `json:"output_tokens,omitempty"` // Always image tokens unless OutputTokensDetails is not nil
	OutputTokensDetails *ImageTokenDetails `json:"output_tokens_details,omitempty"`
	NumInputImages      int                `json:"-"`              // Number of input images from the request (populated by Bifrost)
	Cost                *BifrostCost       `json:"cost,omitempty"` // Only for the providers which support cost calculation
	// xAI-specific usage field, normalized into Cost by NormalizeProviderCost.
	CostInUsdTicks *int64 `json:"cost_in_usd_ticks,omitempty"`

	// Fork (TXE-6518, contract C5 BF6): billable quantities the vendor reported. Each one is set only
	// from the vendor's own report: Bifrost never fills one with a value it counted, a request
	// parameter or a default (NumInputImages and NImages above are Bifrost's own counts and stay
	// unserialised), so a nil field means the vendor did not report it. OutputImages is the one
	// exception to "nil means unreported" on a sync image response: BackfillParams writes it from
	// the images the vendor delivered in Data when the vendor reports no count (TXE-6438).
	OutputImages     *int        `json:"output_images,omitempty"`
	InputImages      *int        `json:"input_images,omitempty"`
	OutputMegapixels *float64    `json:"output_megapixels,omitempty"`
	InputMegapixels  *float64    `json:"input_megapixels,omitempty"`
	VendorCost       *VendorCost `json:"vendor_cost,omitempty"`
}

// NormalizeProviderCost mirrors BifrostLLMUsage.NormalizeProviderCost for the image path.
func (u *ImageUsage) NormalizeProviderCost() {
	if u == nil || u.Cost != nil {
		return
	}
	u.Cost = costFromUSDTicks(u.CostInUsdTicks)
}

type ImageTokenDetails struct {
	NImages     int `json:"-"` // Number of images generated (used internally for bifrost)
	ImageTokens int `json:"image_tokens,omitempty"`
	TextTokens  int `json:"text_tokens,omitempty"`
	// Fork (TXE-6518, contract C5 BF6): reasoning (thinking) tokens the vendor reported, on
	// output_tokens_details. Nil when the vendor did not report them.
	ReasoningTokens *int `json:"reasoning_tokens,omitempty"`
}

// DeepCopy returns an independent copy of u with no shared pointer fields,
// safe for callers (e.g. cost calculation) that need to derive values
// without mutating the original response. Returns nil for a nil receiver.
func (u *ImageUsage) DeepCopy() *ImageUsage {
	if u == nil {
		return nil
	}
	out := *u
	if u.InputTokensDetails != nil {
		out.InputTokensDetails = u.InputTokensDetails.deepCopy()
	}
	if u.OutputTokensDetails != nil {
		out.OutputTokensDetails = u.OutputTokensDetails.deepCopy()
	}
	if u.CostInUsdTicks != nil {
		out.CostInUsdTicks = new(*u.CostInUsdTicks)
	}
	if u.Cost != nil {
		out.Cost = new(*u.Cost)
	}
	if u.OutputImages != nil {
		out.OutputImages = new(*u.OutputImages)
	}
	if u.InputImages != nil {
		out.InputImages = new(*u.InputImages)
	}
	if u.OutputMegapixels != nil {
		out.OutputMegapixels = new(*u.OutputMegapixels)
	}
	if u.InputMegapixels != nil {
		out.InputMegapixels = new(*u.InputMegapixels)
	}
	if u.VendorCost != nil {
		out.VendorCost = new(*u.VendorCost)
	}
	return &out
}

func (d *ImageTokenDetails) deepCopy() *ImageTokenDetails {
	out := *d
	if d.ReasoningTokens != nil {
		out.ReasoningTokens = new(*d.ReasoningTokens)
	}
	return &out
}

// Streaming Response
type BifrostImageGenerationStreamResponse struct {
	ID                string                     `json:"id,omitempty"`
	Type              ImageEventType             `json:"type,omitempty"`
	Index             int                        `json:"-"` // Which image (0-N)
	ChunkIndex        int                        `json:"-"` // Chunk order within image
	PartialImageIndex *int                       `json:"partial_image_index,omitempty"`
	SequenceNumber    int                        `json:"sequence_number,omitempty"`
	B64JSON           string                     `json:"b64_json,omitempty"`
	URL               string                     `json:"url,omitempty"`
	CreatedAt         int64                      `json:"created_at,omitempty"`
	Size              string                     `json:"size,omitempty"`
	AspectRatio       string                     `json:"aspect_ratio,omitempty"`
	Quality           string                     `json:"quality,omitempty"`
	Resolution        string                     `json:"resolution,omitempty"`          // fork (TXE-7356), see ImageGenerationResponseParameters
	NumInferenceSteps *int                       `json:"num_inference_steps,omitempty"` // fork (TXE-7356), see ImageGenerationResponseParameters
	Background        string                     `json:"background,omitempty"`
	OutputFormat      string                     `json:"output_format,omitempty"`
	RevisedPrompt     string                     `json:"revised_prompt,omitempty"`
	Usage             *ImageUsage                `json:"usage,omitempty"`
	Error             *BifrostError              `json:"error,omitempty"`
	RawRequest        string                     `json:"-"`
	RawResponse       string                     `json:"-"`
	ExtraFields       BifrostResponseExtraFields `json:"extra_fields"`
}

// BackfillParams populates response fields from the original request that are needed
// for cost calculation but may not be returned by the provider.
// - NumInputImages on ImageUsage (count of input images from the request)
// - Size on ImageGenerationResponseParameters (from request params if not in response)
// - Quality (low, medium, high, auto) only
// - AspectRatio on ImageGenerationResponseParameters (from request params if not in response)
func (r *BifrostImageGenerationStreamResponse) BackfillParams(req *BifrostRequest) {
	numInputImages, size, quality, aspectRatio := getNumInputImagesSizeQualityAndAspectRatioFromRequest(req)

	// Backfill NumInputImages
	if numInputImages > 0 {
		if r.Usage == nil {
			r.Usage = &ImageUsage{}
		}
		r.Usage.NumInputImages = numInputImages
	}

	// Backfill Size if not already present from provider response
	if size != "" && r.Size == "" {
		r.Size = size
	}

	// Backfill Quality if not already present (only low, medium, high, auto)
	if quality != "" && r.Quality == "" {
		r.Quality = quality
	}

	// Backfill AspectRatio if not already present from provider response
	if aspectRatio != "" && r.AspectRatio == "" {
		r.AspectRatio = aspectRatio
	}

	// Backfill Resolution and NumInferenceSteps (fork, TXE-7356)
	resolution, steps := getImageResolutionAndStepsFromRequest(req)
	if resolution != "" && r.Resolution == "" {
		r.Resolution = resolution
	}
	if steps != nil && r.NumInferenceSteps == nil {
		r.NumInferenceSteps = steps
	}
}

// BifrostImageEditRequest represents an image edit request in bifrost format
type BifrostImageEditRequest struct {
	Provider       ModelProvider        `json:"provider"`
	Model          string               `json:"model"`
	Input          *ImageEditInput      `json:"input"`
	Params         *ImageEditParameters `json:"params,omitempty"`
	Fallbacks      []Fallback           `json:"fallbacks,omitempty"`
	RawRequestBody []byte               `json:"-"`
	// TaskControl holds the task control fields of an image edit task create (fork, TXE-6431);
	// only POST /v1/images/edits/tasks sets it. See BifrostImageGenerationRequest.TaskControl.
	TaskControl *TaskControlParameters `json:"-"`
}

// GetRawRequestBody implements [utils.RequestBodyGetter].
func (b *BifrostImageEditRequest) GetRawRequestBody() []byte {
	return b.RawRequestBody
}

type ImageEditInput struct {
	Images []ImageInput `json:"images"`
	Prompt string       `json:"prompt"`
}

type ImageInput struct {
	Image []byte `json:"image"`
	URL   string `json:"url,omitempty"` // alternative to Image; providers that require bytes reject it
}

// UnmarshalJSON accepts either the object form or a bare string, so images: ["https://..."] reads
// the way input_images does on /v1/images/generations. A string lands in URL, the same field the
// multipart image_url path fills. Marshalling always emits the object form.
func (i *ImageInput) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		i.Image = nil
		i.URL = ""
		return nil
	}

	var s string
	if err := Unmarshal(data, &s); err == nil {
		i.Image = nil
		i.URL = s
		return nil
	}
	type imageInput ImageInput
	var obj imageInput
	if err := Unmarshal(data, &obj); err != nil {
		return fmt.Errorf("image input is neither a string nor an object")
	}
	*i = ImageInput(obj)
	return nil
}

type ImageEditParameters struct {
	Type              *string                `json:"type,omitempty"`           // "inpainting", "outpainting", "background_removal", "remove_background", "erase_object", "recolor", "search_replace", "control_sketch", "control_structure", "style_guide", "style_transfer", "upscale", "upscale_fast", "upscale_creative", "upscale_conservative", "mask", "segmentation", "vectorize", "controlnet_preprocess"
	Background        *string                `json:"background,omitempty"`     // "transparent", "opaque", "auto"
	InputFidelity     *string                `json:"input_fidelity,omitempty"` // "low", "high"
	Mask              []byte                 `json:"mask,omitempty"`
	N                 *int                   `json:"n,omitempty"`                  // number of images to generate (1-10)
	OutputCompression *int                   `json:"output_compression,omitempty"` // compression level (0-100%)
	OutputFormat      *string                `json:"output_format,omitempty"`      // "png", "webp", "jpeg"
	PartialImages     *int                   `json:"partial_images,omitempty"`     // 0-3
	Quality           *string                `json:"quality,omitempty"`            // "auto", "high", "medium", "low", "standard"
	ResponseFormat    *string                `json:"response_format,omitempty"`    // "url", "b64_json"
	Size              *string                `json:"size,omitempty"`               // "256x256", "512x512", "1024x1024", "1536x1024", "1024x1536", "auto"
	User              *string                `json:"user,omitempty"`
	NegativePrompt    *string                `json:"negative_prompt,omitempty"`     // negative prompt for image editing
	Seed              *int                   `json:"seed,omitempty"`                // seed for image editing
	NumInferenceSteps *int                   `json:"num_inference_steps,omitempty"` // number of inference steps
	UpscaleFactor     *int                   `json:"upscale_factor,omitempty"`      // type "upscale": multiply each dimension by N
	TargetMegapixels  *int                   `json:"target_megapixels,omitempty"`   // type "upscale": target output size; mutually exclusive with upscale_factor
	AspectRatio       *string                `json:"aspect_ratio,omitempty"`        // aspect ratio of the edited image
	Resolution        TolerantString         `json:"resolution,omitempty"`          // fork (TXE-6518): unified resolution tier, see ImageGenerationParameters.Resolution
	ExtraParams       map[string]interface{} `json:"-"`
}

// BifrostImageVariationRequest represents an image variation request in bifrost format
type BifrostImageVariationRequest struct {
	Provider       ModelProvider             `json:"provider"`
	Model          string                    `json:"model"`
	Input          *ImageVariationInput      `json:"input"`
	Params         *ImageVariationParameters `json:"params,omitempty"`
	Fallbacks      []Fallback                `json:"fallbacks,omitempty"`
	RawRequestBody []byte                    `json:"-"`
}

// GetRawRequestBody implements [utils.RequestBodyGetter].
func (b *BifrostImageVariationRequest) GetRawRequestBody() []byte {
	return b.RawRequestBody
}

type ImageVariationInput struct {
	Image ImageInput `json:"image"`
}

type ImageVariationParameters struct {
	N              *int                   `json:"n,omitempty"`               // Number of images (1-10)
	ResponseFormat *string                `json:"response_format,omitempty"` // "url", "b64_json"
	Size           *string                `json:"size,omitempty"`            // "256x256", "512x512", "1024x1024", "1792x1024", "1024x1792", "1536x1024", "1024x1536", "auto"
	User           *string                `json:"user,omitempty"`
	ExtraParams    map[string]interface{} `json:"-"`
}

// BifrostImageVariationResponse represents the image variation response in bifrost format
// It uses the same structure as image generation response
type BifrostImageVariationResponse = BifrostImageGenerationResponse
