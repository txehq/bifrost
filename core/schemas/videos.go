package schemas

import (
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

// VideoStatus is the lifecycle status of a video job.
type VideoStatus string

const (
	VideoStatusQueued     VideoStatus = "queued"
	VideoStatusInProgress VideoStatus = "in_progress"
	VideoStatusCompleted  VideoStatus = "completed"
	VideoStatusFailed     VideoStatus = "failed"
	// Fork (TXE-6521, contract C7 BF11): a vendor's cancelled and expired states are their own
	// statuses, not folded into "failed". A provider maps to them through its status table
	// (providers/utils.VideoStatusTable).
	VideoStatusCancelled VideoStatus = "cancelled"
	VideoStatusExpired   VideoStatus = "expired"
)

// VideoStatuses is every status a task object can carry, in lifecycle order.
var VideoStatuses = []VideoStatus{
	VideoStatusQueued,
	VideoStatusInProgress,
	VideoStatusCompleted,
	VideoStatusFailed,
	VideoStatusCancelled,
	VideoStatusExpired,
}

// IsTerminal reports whether the task will not change state again: completed, failed,
// cancelled or expired.
func (s VideoStatus) IsTerminal() bool {
	switch s {
	case VideoStatusCompleted, VideoStatusFailed, VideoStatusCancelled, VideoStatusExpired:
		return true
	default:
		return false
	}
}

type VideoOutputType string

const (
	VideoOutputTypeBase64 VideoOutputType = "base64"
	VideoOutputTypeURL    VideoOutputType = "url"
	// VideoOutputTypeContent marks an artifact that can only be fetched with the vendor's key
	// (OpenAI and Azure /videos/{id}/content, Vertex gs://, Gemini Files). The entry carries no
	// url: the caller fetches it through GET /v1/videos/{id}/content (fork, TXE-6521, contract C9).
	VideoOutputTypeContent VideoOutputType = "content"
)

// VideoCreateError is the error payload when video generation fails.
type VideoCreateError struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// ContentFilterInfo contains information about content that was filtered due to safety policies.
// This is a provider-agnostic structure for representing content filtering results.
type ContentFilterInfo struct {
	FilteredCount int      `json:"filtered_count,omitempty"` // Number of items filtered
	Reasons       []string `json:"reasons,omitempty"`        // Human-readable reasons for filtering
}

type VideoOutput struct {
	ID          string          `json:"id,omitempty"` // provider-side asset identifier, when one is assigned
	Type        VideoOutputType `json:"type"`         // "url" | "base64" | "content"
	URL         *string         `json:"url,omitempty"`
	Base64Data  *string         `json:"base64,omitempty"`
	ContentType string          `json:"content_type"`
}

// VideoReferenceInput represents a reference image for video generation
type VideoReferenceInput struct {
	Image         []byte `json:"image"`                    // Image bytes
	ReferenceType string `json:"reference_type,omitempty"` // "style" or "asset" (Gemini: "REFERENCE_TYPE_STYLE" or "REFERENCE_TYPE_ASSET")
}

type VideoObject struct {
	ID                 string            `json:"id"`
	Object             string            `json:"object"` // always "video"
	Model              string            `json:"model"`
	Status             VideoStatus       `json:"status"`
	CreatedAt          int64             `json:"created_at"`
	CompletedAt        *int64            `json:"completed_at,omitempty"`
	ExpiresAt          *int64            `json:"expires_at,omitempty"`
	Progress           *float64          `json:"progress,omitempty"`
	Prompt             string            `json:"prompt"`
	RemixedFromVideoID *string           `json:"remixed_from_video_id,omitempty"`
	Seconds            *string           `json:"seconds"`
	Size               string            `json:"size"`
	Resolution         TolerantString    `json:"resolution,omitempty"`   // the vendor's resolution tier, verbatim (fork, TXE-7045)
	AspectRatio        TolerantString    `json:"aspect_ratio,omitempty"` // the vendor's aspect ratio, verbatim (fork, TXE-7045)
	Error              *VideoCreateError `json:"error,omitempty"`
}

// --- Video Generation ---

type BifrostVideoGenerationRequest struct {
	Provider       ModelProvider              `json:"provider"`
	Model          string                     `json:"model"`
	Input          *VideoGenerationInput      `json:"input"`
	Params         *VideoGenerationParameters `json:"params,omitempty"`
	Fallbacks      []Fallback                 `json:"fallbacks,omitempty"`
	RawRequestBody []byte                     `json:"-"`
}

func (b *BifrostVideoGenerationRequest) GetRawRequestBody() []byte {
	return b.RawRequestBody
}

func (b *BifrostVideoGenerationRequest) GetExtraParams() map[string]interface{} {
	if b == nil || b.Params == nil {
		return nil
	}
	return b.Params.ExtraParams
}

type VideoGenerationInput struct {
	Prompt         string  `json:"prompt"`
	InputReference *string `json:"input_reference,omitempty"` // Primary image for image-to-video (OpenAI-compatible)
	VideoURI       *string `json:"video_uri,omitempty"`       // Source video for video-to-video and video tool tasks
}

type VideoGenerationParameters struct {
	Seconds *string `json:"seconds,omitempty"`
	Size    string  `json:"size,omitempty"`

	NegativePrompt *string        `json:"negative_prompt,omitempty"`
	Seed           *int           `json:"seed,omitempty"`
	Type           *string        `json:"type,omitempty"`          // operation selector, e.g. "3d", "upscale"
	OutputFormat   *string        `json:"output_format,omitempty"` // container, e.g. "mp4", "webm", "mov"
	Audio          *bool          `json:"audio,omitempty"`
	ExtraParams    map[string]any `json:"-"`

	// Fork (TXE-6518, contract C4 BF3): unified video fields with one name on every vendor. A
	// provider converts each one to its vendor's own field; until it does, the value also stays in
	// ExtraParams under the same name (see UnifiedVideoGenerationFields), so a provider that read it
	// from there keeps working unchanged. Each decodes tolerantly: a value of another JSON type
	// (Runware 3D's numeric resolution) leaves the typed field empty, never fails the request.
	AspectRatio     TolerantString       `json:"aspect_ratio,omitempty"`     // e.g. "16:9", "9:16", "1:1"
	Resolution      TolerantString       `json:"resolution,omitempty"`       // tier, e.g. "480p", "720p", "1080p"
	LastFrame       TolerantString       `json:"last_frame,omitempty"`       // last frame: a URL or a data URL, like input_reference
	ReferenceImages VideoReferenceImages `json:"reference_images,omitempty"` // reference images: URLs or data URLs

	// Upscale operations (type "upscale"); mutually exclusive.
	UpscaleFactor    *int `json:"upscale_factor,omitempty"`
	TargetMegapixels *int `json:"target_megapixels,omitempty"`

	// Fork (TXE-6521, contract C7 BF12): the four task control fields, see TaskControlParameters.
	TaskControlParameters
}

// TaskControlParameters are the task control fields of an async task create request (fork,
// TXE-6521, contract C7 BF12): one name on every vendor, embedded in the create parameters of each
// task operation. A provider sends each one in its vendor's own field. A provider that does not
// take one never drops it: the request is refused with caller_unsupported_parameter before any
// upstream call (see CheckTaskControlFields).
type TaskControlParameters struct {
	// CallbackURL is where the vendor notifies task state changes. It is sent to the vendor
	// unchanged; Bifrost never substitutes an address of its own and receives no callback.
	CallbackURL *string `json:"callback_url,omitempty"`
	// ClientReferenceID is the caller's own task id, sent in the vendor's external-task-id or
	// tag field so the caller can find the task again in the vendor's records.
	ClientReferenceID *string `json:"client_reference_id,omitempty"`
	// ExpiresAfterSeconds is the upper bound on the task's whole lifetime, counted from creation.
	ExpiresAfterSeconds *int `json:"expires_after_seconds,omitempty"`
	// OutputStorageURI is where the vendor writes the artifact.
	OutputStorageURI *string `json:"output_storage_uri,omitempty"`
}

// The JSON names of the task control fields.
const (
	TaskControlFieldCallbackURL         = "callback_url"
	TaskControlFieldClientReferenceID   = "client_reference_id"
	TaskControlFieldExpiresAfterSeconds = "expires_after_seconds"
	TaskControlFieldOutputStorageURI    = "output_storage_uri"
)

// TaskControlFields lists the JSON names of the task control fields, sorted.
var TaskControlFields = []string{
	TaskControlFieldCallbackURL,
	TaskControlFieldClientReferenceID,
	TaskControlFieldExpiresAfterSeconds,
	TaskControlFieldOutputStorageURI,
}

// Present returns, sorted, the JSON names of the task control fields that are set.
func (p *TaskControlParameters) Present() []string {
	return p.appendPresent(nil)
}

// appendPresent appends the JSON names of the control fields that are set to dst. The request
// worker passes a stack buffer, so the check allocates nothing.
func (p *TaskControlParameters) appendPresent(dst []string) []string {
	if p == nil {
		return dst
	}
	if p.CallbackURL != nil {
		dst = append(dst, TaskControlFieldCallbackURL)
	}
	if p.ClientReferenceID != nil {
		dst = append(dst, TaskControlFieldClientReferenceID)
	}
	if p.ExpiresAfterSeconds != nil {
		dst = append(dst, TaskControlFieldExpiresAfterSeconds)
	}
	if p.OutputStorageURI != nil {
		dst = append(dst, TaskControlFieldOutputStorageURI)
	}
	return dst
}

// TaskControl returns the task control fields of the task create request br carries, or nil when
// br is not a task create request. An operation that gains the fields is added here, which is all
// CheckTaskControlFields needs to cover it.
func (br *BifrostRequest) TaskControl() *TaskControlParameters {
	if br == nil {
		return nil
	}
	if br.VideoGenerationRequest != nil && br.VideoGenerationRequest.Params != nil {
		return &br.VideoGenerationRequest.Params.TaskControlParameters
	}
	// Fork (TXE-6431): an image task create carries its control fields beside the image request,
	// set only by the image task routes, so the sync image routes are never checked.
	switch {
	case br.RequestType == ImageGenerationTaskRequest && br.ImageGenerationRequest != nil:
		return br.ImageGenerationRequest.TaskControl
	case br.RequestType == ImageEditTaskRequest && br.ImageEditRequest != nil:
		return br.ImageEditRequest.TaskControl
	}
	return nil
}

// CheckTaskControlFields refuses a task control field the provider does not take (contract C7,
// C4 convention three). A control field decides whether the caller can recover or bound the task,
// so support is opt-in: a provider takes a field only when it implements UnifiedFieldDeclarer and
// lists the field for req's request type. Every other provider, including one that declares
// nothing, gets 400 caller_unsupported_parameter naming the first unsupported field. Core runs it
// before a key is chosen, so a refused request makes no upstream call.
func CheckTaskControlFields(provider any, req *BifrostRequest) *BifrostError {
	var buf [4]string
	present := req.TaskControl().appendPresent(buf[:0])
	if len(present) == 0 {
		return nil
	}
	var supported []string
	if declarer, ok := provider.(UnifiedFieldDeclarer); ok {
		if fields, declared := declarer.SupportedUnifiedFields(req.RequestType); declared {
			supported = fields
		}
	}
	for _, field := range present {
		if !slices.Contains(supported, field) {
			return NewUnsupportedParameterError(field, "")
		}
	}
	return nil
}

// DefaultVideoDuration is the duration Veo renders when the request names none. It is used only
// for Bifrost's own accounting (passthrough usage estimates and job settlement); a task object
// never carries it.
const DefaultVideoDuration = "8"

// DefaultVideoSeconds is the duration a provider renders when a video create names none, for
// the providers whose default Bifrost knows (Veo on Gemini and Vertex: 8 seconds). Job
// settlement prices a create that sent no seconds by it, so such a job is still charged to the
// caller's budget. It is never written to a response (contract C5). model is the model that
// ran, the response's when it names one: an Omni model on the same providers picks its own
// duration and has no default (TXE-6538).
func DefaultVideoSeconds(provider ModelProvider, model string) (int, bool) {
	switch provider {
	case Gemini, Vertex:
		if IsGeminiOmniModel(model) {
			return 0, false
		}
		return 8, true
	}
	return 0, false
}

// DefaultVideoResolution is the resolution tier a model renders when a video create names none,
// for the models whose default Bifrost knows, from each model's reference page: Kling 4.0 renders
// 1080p and every other Kling video model 720p ("Default to 1080p", "Default to 720p" on
// settings.resolution, kling.ai/document-api/api/video/*, read 2026-11-30). The Kling provider
// judges a request by it, and pricing bands a job that named no resolution at it, since Kling's
// task object reports no size. It is never written to a response.
func DefaultVideoResolution(provider ModelProvider, model string) (string, bool) {
	if provider != Kling {
		return "", false
	}
	if model == "kling-4.0" {
		return "1080p", true
	}
	return "720p", true
}

// BifrostVideoGenerationResponse represents the video generation job response in bifrost format.
type BifrostVideoGenerationResponse struct {
	ID                 string             `json:"id,omitempty"`
	CompletedAt        *int64             `json:"completed_at,omitempty"`          // Unix timestamp (seconds) when the job completed
	CreatedAt          int64              `json:"created_at,omitempty"`            // Unix timestamp (seconds) when the job was created
	Error              *VideoCreateError  `json:"error,omitempty"`                 // Error payload if generation failed
	ExpiresAt          *int64             `json:"expires_at,omitempty"`            // Unix timestamp (seconds) when downloadable assets expire
	Model              string             `json:"model,omitempty"`                 // Video generation model that produced the job
	Object             string             `json:"object,omitempty"`                // Object type, always "video"
	Progress           *float64           `json:"progress,omitempty"`              // Approximate completion percentage (0-100)
	Prompt             string             `json:"prompt,omitempty"`                // Prompt used to generate the video
	RemixedFromVideoID *string            `json:"remixed_from_video_id,omitempty"` // Source video ID if this is a remix
	Seconds            *string            `json:"seconds,omitempty"`               // Duration of the generated clip in seconds
	Size               string             `json:"size,omitempty"`                  // Resolution of the generated video
	Status             VideoStatus        `json:"status,omitempty"`                // Current lifecycle status of the video job
	ProviderStatus     string             `json:"provider_status,omitempty"`       // The vendor's raw status string, verbatim (fork, TXE-6521, contract C7 BF11)
	Resolution         TolerantString     `json:"resolution,omitempty"`            // The vendor's resolution tier, verbatim (fork, TXE-7045, contract C5)
	AspectRatio        TolerantString     `json:"aspect_ratio,omitempty"`          // The vendor's aspect ratio, verbatim, "adaptive" included (fork, TXE-7045)
	Videos             []VideoOutput      `json:"videos,omitempty"`                // Generated videos (supports multiple videos)
	ContentFilter      *ContentFilterInfo `json:"content_filter,omitempty"`        // Information about content filtering (if applicable)
	Usage              *VideoUsage        `json:"usage,omitempty"`                 // Provider-reported usage/cost, when the provider returns it

	ExtraFields BifrostResponseExtraFields `json:"extra_fields,omitempty"`
}

// TolerantString is a unified string field that existed under the same name as a vendor's extra
// param before it was unified (fork, TXE-6518). It decodes only a JSON string. Any other JSON value
// (a number such as Runware 3D's "resolution": 1024, an object, an array) leaves it empty instead
// of failing the request: the handlers keep the raw value in ExtraParams, where the provider that
// understands it reads it, exactly as before the field existed. Empty means absent; with omitempty
// an empty value is not serialised.
type TolerantString string

// UnmarshalJSON implements json.Unmarshaler; see TolerantString.
func (s *TolerantString) UnmarshalJSON(data []byte) error {
	var v string
	if err := Unmarshal(data, &v); err != nil {
		*s = ""
		return nil
	}
	*s = TolerantString(v)
	return nil
}

// VideoReferenceImages is the unified reference_images list: each entry a URL or a data URL.
//
// It decodes only an array of strings. Any other JSON value (Runway's [{"uri": ..., "tag": ...}]
// objects, which callers sent as an extra param before the field was unified) leaves the list empty
// instead of failing the request: the handlers keep the raw value in ExtraParams, where the provider
// that understands that shape reads it, exactly as before the field existed.
type VideoReferenceImages []string

// UnmarshalJSON implements json.Unmarshaler; see VideoReferenceImages.
func (v *VideoReferenceImages) UnmarshalJSON(data []byte) error {
	var list []string
	if err := Unmarshal(data, &list); err != nil {
		*v = nil
		return nil
	}
	*v = list
	return nil
}

// UnifiedVideoGenerationFields are the video create fields that became unified in the fork
// (TXE-6518). The HTTP handlers parse them into VideoGenerationParameters and also keep them in
// ExtraParams under the same name: before they were unified they reached providers only as extra
// params, and several providers (byteplus, minimax, and every provider that forwards its extra
// params) still read them from there. A provider that converts the typed field deletes the extra.
var UnifiedVideoGenerationFields = []string{"aspect_ratio", "resolution", "last_frame", "reference_images"}

// VideoGenerationInputExtraParams are the extra params that carry something to generate a video
// from (fork): the unified last_frame and reference_images as the Go SDK and the object form send
// them, and BytePlus Seedance's reference_videos, reference_audios and draft_task_id.
var VideoGenerationInputExtraParams = []string{"last_frame", "reference_images", "reference_videos", "reference_audios", "draft_task_id"}

// HasVideoGenerationInput reports whether a video create carries something to generate from: a
// prompt, input_reference, video_uri, last_frame, reference_images, or one of
// VideoGenerationInputExtraParams with a value. Seedance takes a create with no text when it has an
// image, video, audio or draft task (fork); each provider refuses a combination its model cannot
// serve.
func HasVideoGenerationInput(input *VideoGenerationInput, params *VideoGenerationParameters) bool {
	if input != nil && (input.Prompt != "" || input.InputReference != nil || input.VideoURI != nil) {
		return true
	}
	if params == nil {
		return false
	}
	if string(params.LastFrame) != "" || len(params.ReferenceImages) > 0 {
		return true
	}
	for _, name := range VideoGenerationInputExtraParams {
		switch v := params.ExtraParams[name].(type) {
		case nil:
		case string:
			if v != "" {
				return true
			}
		case []any:
			if len(v) > 0 {
				return true
			}
		case []string:
			if len(v) > 0 {
				return true
			}
		default:
			return true
		}
	}
	return false
}

// PromptlessVideoCreateProvider is implemented by a provider whose video create takes a request
// with no prompt and none of input_reference or video_uri, generating from last_frame,
// reference_images or its own extra params alone (fork: Seedance on BytePlus and Volcengine).
// Every other provider's converter requires the prompt, so such a request routed to it is
// refused before a key is chosen (NewVideoPromptRequiredError).
type PromptlessVideoCreateProvider interface {
	AcceptsVideoCreateWithoutPrompt() bool
}

// AcceptsVideoCreateWithoutPrompt reports whether provider declared that its video create takes
// a request with no prompt, input_reference or video_uri.
func AcceptsVideoCreateWithoutPrompt(provider any) bool {
	p, ok := provider.(PromptlessVideoCreateProvider)
	return ok && p.AcceptsVideoCreateWithoutPrompt()
}

// NeedsPromptlessVideoCreate reports whether req is a video create with no prompt, input_reference
// or video_uri: one only a PromptlessVideoCreateProvider takes.
func NeedsPromptlessVideoCreate(req *BifrostVideoGenerationRequest) bool {
	if req == nil {
		return false
	}
	in := req.Input
	return in == nil || (in.Prompt == "" && in.InputReference == nil && in.VideoURI == nil)
}

// NewVideoPromptRequiredError is the 400 for a video create with no prompt, input_reference or
// video_uri routed to a provider that requires one: error_type caller_invalid_request, error.param
// "prompt". No upstream call is made.
func NewVideoPromptRequiredError() *BifrostError {
	return &BifrostError{
		IsBifrostError: false,
		StatusCode:     Ptr(400),
		Error: &ErrorField{
			Type:    Ptr("invalid_request_error"),
			Code:    Ptr(string(ErrorTypeCallerInvalidRequest)),
			Message: "this provider's video create needs a prompt, input_reference or video_uri",
			Param:   "prompt",
		},
		ExtraFields: BifrostErrorExtraFields{UpstreamSent: Ptr(false), ErrorType: ErrorTypeCallerInvalidRequest},
	}
}

// VideoUsage carries provider-reported usage for a video (or other async media) generation job.
// Providers that report an exact price (e.g. Runware's per-task cost) populate Cost so pricing uses
// it verbatim instead of a datasheet estimate.
//
// Fork (TXE-6518, contract C5 BF6): the other fields are the billable quantities the vendor
// reported for the task. Each one is set only from the vendor's own report: Bifrost never fills
// one with a value it counted, a request parameter or a default, so a nil field means the vendor
// did not report it. Cost keeps its upstream meaning and may be computed by Bifrost.
//
// Fork (TXE-7239, contract C7 video usage): InputTokens is the input tokens the vendor reported,
// summed over its modalities, and InputTokensDetails splits them by modality. An image-to-video or
// reference-to-video task is billed on its input images and video as well as its output. Both are
// absent when the vendor reports no input tokens, and a modality is absent when the vendor did not
// report it. They are spelled as image usage spells them.
type VideoUsage struct {
	Cost *BifrostCost `json:"cost,omitempty"`

	OutputTokens        *int               `json:"output_tokens,omitempty"`         // tokens the vendor bills the output by (Seedance completion_tokens)
	InputTokens         *int               `json:"input_tokens,omitempty"`          // input tokens the vendor reported, summed over modalities
	InputTokensDetails  *VideoTokenDetails `json:"input_tokens_details,omitempty"`  // the input tokens by modality
	OutputSeconds       *float64           `json:"output_seconds,omitempty"`        // seconds of output the vendor billed
	OutputBilledSeconds *float64           `json:"output_billed_seconds,omitempty"` // output seconds the vendor bills by when it reports them apart from output_seconds (Kling 4.0 usage.output_duration)
	InputSeconds        *float64           `json:"input_seconds,omitempty"`         // seconds of input media the vendor billed
	InputImages         *int               `json:"input_images,omitempty"`          // input images the vendor billed
	ComputeSeconds      *float64           `json:"compute_seconds,omitempty"`       // run time a hosting platform bills by (Replicate metrics.predict_time)
	VendorCost          *VendorCost        `json:"vendor_cost,omitempty"`           // money or credits the vendor reported
}

// VideoTokenDetails is a video task's tokens by modality, as the vendor reported them. A nil
// field is a modality the vendor did not report, never a zero it reported.
type VideoTokenDetails struct {
	TextTokens  *int `json:"text_tokens,omitempty"`
	ImageTokens *int `json:"image_tokens,omitempty"`
	VideoTokens *int `json:"video_tokens,omitempty"`
	AudioTokens *int `json:"audio_tokens,omitempty"`
}

// BackfillParams populates response fields from the original request that the provider may not
// return. It fills the model only.
//
// Fork (TXE-6537, contract C5): the duration is never filled from the request, nor from a
// default (it was 8 seconds for Gemini and Vertex). Seconds is what the provider reported or
// ordered; when the provider says nothing it stays empty, and so does usage.output_seconds.
func (r *BifrostVideoGenerationResponse) BackfillParams(req *BifrostRequest) {
	if r == nil || req == nil {
		return
	}
	if r.Model == "" {
		switch {
		case req.VideoGenerationRequest != nil:
			r.Model = req.VideoGenerationRequest.Model
		case req.VideoEditRequest != nil:
			r.Model = req.VideoEditRequest.Model
		}
	}
}

// --- Video Edit ---

// BifrostVideoEditRequest represents a video edit request in bifrost format. Model is optional:
// when the source video is referenced by an ID that already carries its provider suffix, the
// provider is resolved from that ID and the upstream API infers the model from the source.
type BifrostVideoEditRequest struct {
	Provider       ModelProvider        `json:"provider"`
	Model          string               `json:"model,omitempty"`
	Input          *VideoEditInput      `json:"input"`
	Params         *VideoEditParameters `json:"params,omitempty"`
	Fallbacks      []Fallback           `json:"fallbacks,omitempty"`
	RawRequestBody []byte               `json:"-"`
}

// GetRawRequestBody implements [utils.RequestBodyGetter].
func (b *BifrostVideoEditRequest) GetRawRequestBody() []byte {
	return b.RawRequestBody
}

func (b *BifrostVideoEditRequest) GetExtraParams() map[string]interface{} {
	if b == nil || b.Params == nil {
		return nil
	}
	return b.Params.ExtraParams
}

type VideoEditInput struct {
	Video  VideoInput `json:"video"`
	Prompt string     `json:"prompt"`
}

// VideoInput is the source video for an edit, in whichever form the caller supplied it. Exactly
// one of the three is expected; providers that cannot accept a given form reject it.
type VideoInput struct {
	Video []byte `json:"video,omitempty"` // raw bytes, from a multipart upload
	URL   string `json:"url,omitempty"`   // public URL or data URI
	ID    string `json:"id,omitempty"`    // provider-side video ID
}

// VideoEditParameters holds the knobs video edit APIs actually accept. Geometry and duration are
// deliberately absent: an edit inherits both from its source video, so no provider takes them.
type VideoEditParameters struct {
	Type         *string        `json:"type,omitempty"` // operation selector, e.g. "upscale", "background_removal"
	Seed         *int           `json:"seed,omitempty"`
	OutputFormat *string        `json:"output_format,omitempty"` // container, e.g. "mp4", "webm", "mov"
	ExtraParams  map[string]any `json:"-"`

	// Upscale operations (type "upscale"); mutually exclusive.
	UpscaleFactor    *int `json:"upscale_factor,omitempty"`
	TargetMegapixels *int `json:"target_megapixels,omitempty"`
}

// BifrostVideoEditResponse is the video edit job response. Video edit returns the same job object
// as generation, so callers poll and download it through the existing video endpoints.
type BifrostVideoEditResponse = BifrostVideoGenerationResponse

// --- Video Remix ---

type BifrostVideoRemixRequest struct {
	ID             string                `json:"id"`
	Provider       ModelProvider         `json:"provider"`
	Input          *VideoGenerationInput `json:"input"`
	ExtraParams    map[string]any        `json:"-"`
	RawRequestBody []byte                `json:"-"`
}

func (b *BifrostVideoRemixRequest) GetRawRequestBody() []byte {
	return b.RawRequestBody
}

func (b *BifrostVideoRemixRequest) GetExtraParams() map[string]interface{} {
	if b == nil {
		return nil
	}
	return b.ExtraParams
}

// --- Video List ---

type BifrostVideoListRequest struct {
	Provider ModelProvider `json:"provider"`
	After    *string       `json:"after,omitempty"`
	Limit    *int          `json:"limit,omitempty"`
	Order    *string       `json:"order,omitempty"`
	// Filters are the vendor's own list parameters (a time window, a status, a model, a page
	// number or token), by the vendor's names. Bifrost sends each name and value to the vendor
	// unchanged and does not interpret them (fork, contract C7 / BF15). After, Limit and Order
	// are not repeated here.
	Filters map[string][]string `json:"filters,omitempty"`
}

// VideoListReservedParams are the query parameters of GET /v1/videos that Bifrost reads itself;
// every other one is a vendor filter and travels in BifrostVideoListRequest.Filters.
var VideoListReservedParams = []string{"provider", "after", "limit", "order"}

type BifrostVideoListResponse struct {
	Object  string        `json:"object"` // "list"
	Data    []VideoObject `json:"data"`
	FirstID *string       `json:"first_id,omitempty"`
	HasMore *bool         `json:"has_more,omitempty"`
	LastID  *string       `json:"last_id,omitempty"`
	// Next is the vendor's cursor for the following page, for vendors that page by a number or
	// a token instead of by the last id: the caller sends it back in the vendor's own filter
	// parameter. Absent on the last page and for vendors that page with after/last_id (fork).
	Next        *string                    `json:"next,omitempty"`
	ExtraFields BifrostResponseExtraFields `json:"extra_fields"`
}

// --- Video Retrieve / Delete ---

type BifrostVideoReferenceRequest struct {
	Provider ModelProvider `json:"provider"`
	ID       string        `json:"id"`
	// IDType says what ID is. Empty is the vendor's task id, as on every route. A retrieve may
	// set VideoIDTypeClientReference: ID is then the client_reference_id the task was created
	// with (fork, TXE-6430, contract C7). No other operation reads it.
	IDType VideoIDType `json:"id_type,omitempty"`
}

// VideoIDType is the kind of id a video retrieve request names the task by.
type VideoIDType string

const (
	// VideoIDTypeTask is the vendor's task id, the default.
	VideoIDTypeTask VideoIDType = "task_id"
	// VideoIDTypeClientReference is the caller's own id, sent on create as client_reference_id.
	VideoIDTypeClientReference VideoIDType = "client_reference_id"
)

// VideoClientReferenceRetriever is implemented by a provider whose vendor can be queried by the
// caller's own task id (fork, TXE-6430, contract C7: recovery method 2). It is not part of the
// Provider interface: a provider that does not implement it has no such query, and core answers
// 400 caller_unsupported_parameter without an upstream call.
//
// VideoRetrieveByClientReferenceID queries the vendor once for the task created with
// request.ID as its client_reference_id and returns the same task object as VideoRetrieve, whose
// id is the vendor's task id.
type VideoClientReferenceRetriever interface {
	VideoRetrieveByClientReferenceID(ctx *BifrostContext, key Key, request *BifrostVideoRetrieveRequest) (*BifrostVideoGenerationResponse, *BifrostError)
}

// NewVideoRetrieveByClientReferenceUnsupportedError is the error of a retrieve by
// client_reference_id on a provider that cannot query by it: 400 caller_unsupported_parameter,
// error.param id_type.
func NewVideoRetrieveByClientReferenceUnsupportedError() *BifrostError {
	bifrostErr := NewUnsupportedParameterError("id_type",
		"this provider cannot query a video task by client_reference_id; query it by its task id")
	bifrostErr.ExtraFields.RequestType = VideoRetrieveRequest
	return bifrostErr
}

// CheckVideoRetrieveByClientReference returns that error when req is a video retrieve by
// client_reference_id and provider does not implement VideoClientReferenceRetriever, nil
// otherwise. Core runs it before a key is chosen.
func CheckVideoRetrieveByClientReference(provider any, req *BifrostRequest) *BifrostError {
	if req == nil || req.RequestType != VideoRetrieveRequest || req.VideoRetrieveRequest == nil {
		return nil
	}
	if req.VideoRetrieveRequest.IDType != VideoIDTypeClientReference {
		return nil
	}
	if _, ok := provider.(VideoClientReferenceRetriever); ok {
		return nil
	}
	return NewVideoRetrieveByClientReferenceUnsupportedError()
}

type BifrostVideoDeleteRequest = BifrostVideoReferenceRequest
type BifrostVideoRetrieveRequest = BifrostVideoReferenceRequest

// --- Video Cancel ---

// BifrostVideoCancelRequest names the task POST /v1/videos/{id}/cancel cancels (fork, TXE-6521,
// contract C7 BF13). The response is the task object, as for a retrieve.
type BifrostVideoCancelRequest = BifrostVideoReferenceRequest

// VideoCanceller is implemented by a provider whose vendor has a cancel API for video tasks.
// Cancel is not part of the Provider interface: a provider that does not implement it has no
// cancel API, and core answers 400 provider_cancel_unsupported without an upstream call.
//
// VideoCancel calls the vendor's cancel API once and returns the task object. It must never
// remove a finished task's artifact or record. When the vendor does not allow cancelling in the
// task's current state it returns NewVideoCancelUnsupportedError. A vendor whose cancel API is
// also its delete API (ModelArk, MiniMax v2 DELETE) goes through
// providers/utils.CancelVideoWhileQueued, which queries first and calls it only while the task is
// queued.
type VideoCanceller interface {
	VideoCancel(ctx *BifrostContext, key Key, request *BifrostVideoCancelRequest) (*BifrostVideoGenerationResponse, *BifrostError)
}

// NewVideoCancelUnsupportedError is the error of the cancel route when the task cannot be
// cancelled: the vendor has no cancel API, or does not allow cancelling in the task's current
// state. 400, error_type provider_cancel_unsupported. message says which, for the caller; empty
// gives the no-cancel-API default.
func NewVideoCancelUnsupportedError(message string) *BifrostError {
	if message == "" {
		message = "this provider has no API to cancel a video task"
	}
	return &BifrostError{
		StatusCode: Ptr(400),
		Error: &ErrorField{
			Type:    Ptr("invalid_request_error"),
			Code:    Ptr(string(ErrorTypeProviderCancelUnsupported)),
			Message: message,
		},
		ExtraFields: BifrostErrorExtraFields{
			RequestType: VideoCancelRequest,
			ErrorType:   ErrorTypeProviderCancelUnsupported,
		},
	}
}

// CheckVideoCancelSupported returns the provider_cancel_unsupported error when req is a video
// cancel and provider has no cancel API (it does not implement VideoCanceller), nil otherwise.
// Core runs it before a key is chosen.
func CheckVideoCancelSupported(provider any, req *BifrostRequest) *BifrostError {
	if req == nil || req.RequestType != VideoCancelRequest {
		return nil
	}
	if _, ok := provider.(VideoCanceller); ok {
		return nil
	}
	return NewVideoCancelUnsupportedError("")
}

type BifrostVideoDeleteResponse struct {
	ID          string                     `json:"id"`
	Deleted     bool                       `json:"deleted"`
	Object      string                     `json:"object,omitempty"` // "video.deleted"
	ExtraFields BifrostResponseExtraFields `json:"extra_fields"`
}

// --- Video Download ---

type BifrostVideoDownloadRequest struct {
	Provider    ModelProvider         `json:"provider"`
	ID          string                `json:"id"`
	Variant     *VideoDownloadVariant `json:"variant,omitempty"`
	ExtraParams map[string]any        `json:"-"`
	// Stream asks for the file as BifrostVideoDownloadResponse.Body instead of Content, so a
	// caller that forwards it never holds the whole file (fork, contract C9 / BF20). A provider
	// that cannot stream ignores it and fills Content; the caller handles both.
	Stream bool            `json:"-"`
	Range  *VideoByteRange `json:"-"`               // part of the file only, on a streamed download; see providerUtils.FetchVideoContent (fork, TXE-7391)
	Index  *int            `json:"index,omitempty"` // which of the task's videos[] to serve, from 0; nil is 0; see SelectDownloadVideo (fork, TXE-7040)

	indexSelected bool // set by SelectDownloadVideo; read by CheckVideoDownloadIndexServed
}

// VideoDownloadIndexParam is the query parameter and error.param naming one video of a task
// on GET /v1/videos/{id}/content (fork, TXE-7040).
const VideoDownloadIndexParam = "index"

// ParseVideoDownloadIndex reads the index query parameter of GET /v1/videos/{id}/content: nil
// when absent, else a non-negative decimal integer. Anything else is the 400 naming index
// (fork, TXE-7040).
func ParseVideoDownloadIndex(raw string) (*int, *BifrostError) {
	if raw == "" {
		return nil, nil
	}
	index, err := strconv.Atoi(raw)
	if err != nil || index < 0 || strings.TrimSpace(raw) != raw || strings.HasPrefix(raw, "+") {
		return nil, NewVideoDownloadIndexError(fmt.Sprintf(
			"index must be a non-negative integer naming one of the task's videos, got %q", BoundEchoedName(raw)))
	}
	return &index, nil
}

// RequestedIndex is the video index the caller asked for: 0 when none was given.
func (r *BifrostVideoDownloadRequest) RequestedIndex() int {
	if r == nil || r.Index == nil {
		return 0
	}
	return *r.Index
}

// IndexSelected reports whether a provider path picked the video through
// SelectDownloadVideo, so a non-zero Index was honoured.
func (r *BifrostVideoDownloadRequest) IndexSelected() bool {
	return r != nil && r.indexSelected
}

// ResetIndexSelected clears the mark SelectDownloadVideo set; core calls it before each
// provider attempt so a fallback's selection is its own.
func (r *BifrostVideoDownloadRequest) ResetIndexSelected() {
	if r != nil {
		r.indexSelected = false
	}
}

// SelectDownloadVideo returns the task video the request names (Index, default 0, counting in
// the order of the task object's videos[]) and marks the index honoured. A task can hold
// several videos (Veo sampleCount, Sora n_variants); a provider path serves Index only through
// this function, and core refuses a non-zero Index that no path selected
// (CheckVideoDownloadIndexServed), so a provider never silently serves the first video instead. An index outside videos is a 400 caller_invalid_request with
// error.param "index"; no file is fetched. Every provider download that reads a task's
// videos[] picks its video here, never videos[0] (a source test in core/providers enforces it).
func SelectDownloadVideo(request *BifrostVideoDownloadRequest, videos []VideoOutput) (VideoOutput, *BifrostError) {
	index := request.RequestedIndex()
	if index < 0 || index >= len(videos) {
		return VideoOutput{}, NewVideoDownloadIndexError(fmt.Sprintf(
			"index %d is outside this task's videos: it has %d (index counts from 0)", index, len(videos)))
	}
	if request != nil {
		request.indexSelected = true
	}
	return videos[index], nil
}

// NewVideoDownloadIndexError is the 400 for an index that names no video of the task, or that
// the provider path cannot honour: error_type caller_invalid_request, error.param "index".
func NewVideoDownloadIndexError(message string) *BifrostError {
	return &BifrostError{
		IsBifrostError: false,
		StatusCode:     Ptr(400),
		Error: &ErrorField{
			Type:    Ptr("invalid_request_error"),
			Code:    Ptr(string(ErrorTypeCallerInvalidRequest)),
			Message: BoundRefusalMessage(message),
			Param:   VideoDownloadIndexParam,
		},
		ExtraFields: BifrostErrorExtraFields{RequestType: VideoDownloadRequest, ErrorType: ErrorTypeCallerInvalidRequest},
	}
}

// CheckVideoDownloadIndexServed is core's guard after a provider's VideoDownload succeeded:
// a non-zero Index that no provider path selected through SelectDownloadVideo is refused, and
// the response's stream is closed, instead of serving the task's first video as if it were
// the one asked for. It returns nil when the download stands.
func CheckVideoDownloadIndexServed(request *BifrostVideoDownloadRequest, response *BifrostVideoDownloadResponse) *BifrostError {
	if request.RequestedIndex() == 0 || request.IndexSelected() {
		return nil
	}
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	return NewVideoDownloadIndexError(fmt.Sprintf(
		"index %d is not available on %s for this video: it serves one file per task (omit index or use 0)",
		request.RequestedIndex(), request.Provider))
}

// VideoByteRange is Length bytes of a file starting at byte Offset.
type VideoByteRange struct {
	Offset int64
	Length int64
}

// VideoContentRange is the part of a file a ranged download answered with: Length bytes from
// Offset, of a file of Total bytes (-1 when the host did not say).
type VideoContentRange struct {
	Offset int64
	Length int64
	Total  int64
}

type VideoDownloadVariant string

const (
	VideoDownloadVariantVideo       VideoDownloadVariant = "video"
	VideoDownloadVariantThumbnail   VideoDownloadVariant = "thumbnail"
	VideoDownloadVariantSpriteSheet VideoDownloadVariant = "sprite_sheet"
)

type BifrostVideoDownloadResponse struct {
	VideoID     string `json:"video_id"`
	Content     []byte `json:"-"`                      // Raw video content (not serialized)
	ContentType string `json:"content_type,omitempty"` // MIME type (e.g., "video/mp4", "image/png" for thumbnails)
	// Body is set instead of Content when the request asked for a stream and the provider can
	// give one. It reads the file from the vendor as it arrives; the caller must Close it, which
	// releases the upstream response. ContentLength is its size, or 0 when the vendor stated
	// none (fork).
	Body          io.ReadCloser      `json:"-"`
	ContentLength int64              `json:"content_length,omitempty"`
	ContentRange  *VideoContentRange `json:"-"` // set when Range was honored and Body holds only those bytes; nil for the whole file

	ExtraFields BifrostResponseExtraFields `json:"extra_fields"`
}

type VideoLogParams struct {
	VideoID string `json:"video_id"`
}

// BifrostVideoDebug is the video-kind detail carried on a log row. It mirrors
// BifrostBatchDebug: video generation is billed at settlement, minutes after the
// job was submitted, so the cost lands on its own aggregate row rather than on the
// submission. Without this the aggregate row is indistinguishable from the
// submission it settles — same object, same model, differing only by a cost.
//
// The row's Object stays the real request type (video_generation / video_remix /
// video_edit) rather than a synthetic one, so a later repricing pass still finds
// the right rates. Accounting being non-nil is what marks the aggregate row.
type BifrostVideoDebug struct {
	VideoID string `json:"video_id,omitempty"`
	// Status is the provider's video lifecycle status as last known when this row
	// was written. On the aggregate cost row it is the status settlement observed,
	// which is always terminal.
	Status VideoStatus `json:"status,omitempty"`
	// Accounting is set only on the aggregate cost row, and is what distinguishes
	// it from the submission row it settles.
	Accounting *VideoAccountingDebug `json:"accounting,omitempty"`
	// SettledByRequestID is the request that triggered settlement — a client poll, or
	// empty when the sweeper got there first. The row's parent points at the request
	// that CREATED the job so the cost rolls up onto it, so this is where "which call
	// actually settled this" survives, for debugging a double-settle or a stuck job.
	SettledByRequestID string `json:"settled_by_request_id,omitempty"`
}

func (d *BifrostVideoDebug) IsZero() bool {
	if d == nil {
		return true
	}
	return d.VideoID == "" && d.Status == "" && d.Accounting == nil
}

// VideoAccountingDebug records how a settled video was priced, so an operator can
// see why a row cost what it did without re-deriving it from the provider.
type VideoAccountingDebug struct {
	// Seconds and Size are the dimensions the price was actually computed from,
	// after merging the terminal response over the request captured at submission.
	Seconds *int   `json:"seconds,omitempty"`
	Size    string `json:"size,omitempty"`
	// Audio is the create's audio flag, which selects a band's with-audio rate (fork,
	// TXE-7306). Nil means the create did not say, and the provider's default applies; a
	// reprice must read it from here, or an explicit false would reprice with audio.
	Audio *bool `json:"audio,omitempty"`
	// Resolution is the tier label ("4k", "480P") the request named instead of a size.
	// It picks the rate band when Size names none, so repricing must read it back
	// (TXE-7349).
	Resolution string `json:"resolution,omitempty"`
	// Mode, VideoInput and OutputTokens are the other dimensions a rate is chosen by (fork,
	// TXE-7357): Kling's mode, whether the job took a video as input, and the output video
	// tokens the vendor reported. A reprice reads them from here.
	Mode         string `json:"mode,omitempty"`
	VideoInput   *bool  `json:"video_input,omitempty"`
	OutputTokens *int   `json:"output_tokens,omitempty"`
	// InputTokens is the input tokens the vendor reported (Gemini Omni), billed at the row's
	// input token rate (fork, TXE-9111). A reprice reads them from here.
	InputTokens *int `json:"input_tokens,omitempty"`
	// InputImages is how many images the job sent as input (first frame, last frame, reference
	// images); those beyond the row's free allowance are billed per image (fork, TXE-7409).
	InputImages *int `json:"input_images,omitempty"`
	// OutputCount is how many clips the job returned; the per-second rate is
	// multiplied by it.
	OutputCount int `json:"output_count,omitempty"`
	// Incomplete marks a row whose cost is known to be short — priced with no rate,
	// or from dimensions the provider never confirmed.
	Incomplete bool `json:"incomplete,omitempty"`
	// RequestType is the request that created the job. The aggregate row's Object is
	// "video_retrieve" so it reads as the settlement it is, which means Object can no
	// longer name the rates this was priced at — a repricing pass reads it from here.
	RequestType RequestType `json:"request_type,omitempty"`
	// InputVideoRateExempt is true when the job was priced without input_cost_per_video_per_second:
	// a generation rendered by a provider whose vendor takes no video input. Settlement decides it
	// with a custom provider's base in hand, which a reprice lacks, so a reprice reads it from here
	// (fork, TXE-7351).
	InputVideoRateExempt bool `json:"input_video_rate_exempt,omitempty"`
	// ProviderCost is the figure the provider reported for the job, when it reported
	// one. A provider is always right about its own bill, so repricing must return
	// this verbatim rather than substituting a catalog estimate.
	ProviderCost             *float64 `json:"provider_cost,omitempty"`
	UnmeasuredBoundSeconds   *int     `json:"unmeasured_bound_seconds,omitempty"`   // bound an unmeasurable video was charged up to (fork, TXE-7401)
	RequestedSeconds         *int     `json:"requested_seconds,omitempty"`          // seconds the create named, when the bound applied (TXE-7401)
	UnmeasuredDefaultSeconds *int     `json:"unmeasured_default_seconds,omitempty"` // provider default bound at settlement (TXE-7401)
}
