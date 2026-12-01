package kling

import "encoding/json"

// Wire types of Kling's image APIs (kling.ai/document-api, read 2026-11-30). Kling Image 4.0 is on
// the new design standard and shares the task object of KlingTask, with image outputs; Images 3.0,
// 3.0 Omni, O1 and 2.1 are only on the legacy API, whose task object has its own shape.

// KlingImageRequest is the body of POST /image-generation/kling-4.0.
type KlingImageRequest struct {
	Contents []KlingImageContent `json:"contents"`
	Settings *KlingImageSettings `json:"settings,omitempty"`
	Options  *KlingOptions       `json:"options,omitempty"`
}

// GetExtraParams implements providerUtils.RequestBodyWithExtraParams. It is always empty: every
// extra field the provider takes is placed by the converter, and any other is refused.
func (r *KlingImageRequest) GetExtraParams() map[string]interface{} {
	return nil
}

// KlingImageContent is one item of contents[]: the prompt, a reference image (URL or Base64) or an
// element of the element library. ID is the name the prompt refers to the input by (@id).
type KlingImageContent struct {
	Type      string `json:"type"`
	Text      string `json:"text,omitempty"`
	URL       string `json:"url,omitempty"`
	ElementID string `json:"element_id,omitempty"`
	ID        string `json:"id,omitempty"`
}

// KlingImageSettings are the output settings of Kling Image 4.0. SeriesAmount is a whole number
// or the string "auto".
type KlingImageSettings struct {
	ResultType   string `json:"result_type,omitempty"`
	N            *int   `json:"n,omitempty"`
	SeriesAmount any    `json:"series_amount,omitempty"`
	Resolution   string `json:"resolution,omitempty"`
	AspectRatio  string `json:"aspect_ratio,omitempty"`
}

// KlingLegacyImageRequest is the body of the legacy POST /v1/images/generations (Images 3.0 and
// 2.1) and POST /v1/images/omni-image (Images 3.0 Omni and O1). Each endpoint reads only its own
// fields; the converter sets no field the endpoint does not document.
type KlingLegacyImageRequest struct {
	ModelName      string                   `json:"model_name"`
	Prompt         string                   `json:"prompt"`
	NegativePrompt *string                  `json:"negative_prompt,omitempty"`
	Image          string                   `json:"image,omitempty"`      // generations: the one reference image
	ImageList      []KlingLegacyImageItem   `json:"image_list,omitempty"` // omni-image: the reference images
	ImageReference string                   `json:"image_reference,omitempty"`
	ImageFidelity  *float64                 `json:"image_fidelity,omitempty"`
	HumanFidelity  *float64                 `json:"human_fidelity,omitempty"`
	ElementList    []KlingLegacyElementItem `json:"element_list,omitempty"`
	Resolution     string                   `json:"resolution,omitempty"`
	ResultType     string                   `json:"result_type,omitempty"`
	N              *int                     `json:"n,omitempty"`
	SeriesAmount   any                      `json:"series_amount,omitempty"`
	AspectRatio    string                   `json:"aspect_ratio,omitempty"`
	WatermarkInfo  *KlingWatermarkInfo      `json:"watermark_info,omitempty"`
	CallbackURL    *string                  `json:"callback_url,omitempty"`
	ExternalTaskID *string                  `json:"external_task_id,omitempty"`
}

// GetExtraParams implements providerUtils.RequestBodyWithExtraParams. It is always empty, as for
// KlingImageRequest.
func (r *KlingLegacyImageRequest) GetExtraParams() map[string]interface{} {
	return nil
}

// Kling Image 4.0 long image contents item types (TXE-9319).
const (
	klingContentStyleReferImage   = "style_refer_image"
	klingContentSubjectReferImage = "subject_refer_image"
)

// KlingLongImageRequest is the body of POST /long-image-generation/kling-4.0.
type KlingLongImageRequest struct {
	Contents []KlingImageContent    `json:"contents"`
	Settings KlingLongImageSettings `json:"settings"`
	Options  *KlingOptions          `json:"options,omitempty"`
}

// GetExtraParams implements providerUtils.RequestBodyWithExtraParams. It is always empty, as for
// KlingImageRequest.
func (r *KlingLongImageRequest) GetExtraParams() map[string]interface{} {
	return nil
}

// KlingLongImageSettings are a long image's output settings: the skill (required), the ecommerce
// length and the resolution.
type KlingLongImageSettings struct {
	Skill      string `json:"skill"`
	Length     string `json:"length,omitempty"`
	Resolution string `json:"resolution,omitempty"`
}

// KlingMultiImageRequest is the body of Image 2.1's POST /v1/images/multi-image2image.
type KlingMultiImageRequest struct {
	ModelName        string              `json:"model_name"`
	Prompt           string              `json:"prompt"`
	SubjectImageList []KlingSubjectImage `json:"subject_image_list"`
	SceneImage       string              `json:"scene_image,omitempty"`
	StyleImage       string              `json:"style_image,omitempty"`
	N                *int                `json:"n,omitempty"`
	AspectRatio      string              `json:"aspect_ratio,omitempty"`
	WatermarkInfo    *KlingWatermarkInfo `json:"watermark_info,omitempty"`
	CallbackURL      *string             `json:"callback_url,omitempty"`
	ExternalTaskID   *string             `json:"external_task_id,omitempty"`
}

// GetExtraParams implements providerUtils.RequestBodyWithExtraParams. It is always empty, as for
// KlingImageRequest.
func (r *KlingMultiImageRequest) GetExtraParams() map[string]interface{} {
	return nil
}

// KlingSubjectImage is one entry of subject_image_list: a URL or Base64.
type KlingSubjectImage struct {
	SubjectImage string `json:"subject_image"`
}

// KlingLegacyImageItem is one entry of image_list: a URL or Base64.
type KlingLegacyImageItem struct {
	Image string `json:"image"`
}

// KlingLegacyElementItem is one entry of element_list. Kling documents element_id as a long and
// its ids exceed the integers a float64 holds exactly, so it is written as the decimal digits the
// caller sent.
type KlingLegacyElementItem struct {
	ElementID json.Number `json:"element_id"`
}

// KlingImageTask is Kling Image 4.0's task object: KlingTask with image outputs.
type KlingImageTask struct {
	ID         string             `json:"id"`
	Status     string             `json:"status"`
	Message    string             `json:"message"`
	CreateTime int64              `json:"create_time"`
	UpdateTime int64              `json:"update_time"`
	ExternalID string             `json:"external_id"`
	Outputs    []KlingImageOutput `json:"outputs"`
	Billing    []KlingBilling     `json:"billing"`
}

// klingOutputImage is the outputs[].type of a generated image.
const klingOutputImage = "image"

// KlingImageOutput is one generated image. GroupID marks the images of one series.
type KlingImageOutput struct {
	Type         string `json:"type"`
	URL          string `json:"url"`
	WatermarkURL string `json:"watermark_url"`
	GroupID      string `json:"group_id"`
}

// KlingImageCreateResponse is the response of POST /image-generation/kling-4.0.
type KlingImageCreateResponse struct {
	KlingEnvelope
	Data *KlingImageTask `json:"data"`
}

// KlingImageQueryResponse is the response of GET /tasks for an image task.
type KlingImageQueryResponse struct {
	KlingEnvelope
	Data []KlingImageTask `json:"data"`
}

// KlingLegacyImageResponse is the response of a legacy create or of its query by id: both carry
// one legacy task object.
type KlingLegacyImageResponse struct {
	KlingEnvelope
	Data *KlingLegacyImageTask `json:"data"`
}

// KlingLegacyImageTask is the legacy API's image task object. Times are Unix milliseconds.
type KlingLegacyImageTask struct {
	TaskID             string                 `json:"task_id"`
	TaskStatus         string                 `json:"task_status"`
	TaskStatusMsg      string                 `json:"task_status_msg"`
	TaskInfo           *KlingLegacyTaskInfo   `json:"task_info"`
	CreatedAt          int64                  `json:"created_at"`
	UpdatedAt          int64                  `json:"updated_at"`
	FinalUnitDeduction string                 `json:"final_unit_deduction"` // Units charged to a resource package, decimal
	TaskResult         *KlingLegacyTaskResult `json:"task_result"`
}

// KlingLegacyTaskInfo holds the creation parameters a legacy task echoes.
type KlingLegacyTaskInfo struct {
	ExternalTaskID string `json:"external_task_id"`
}

// KlingLegacyTaskResult holds a legacy task's images: images[] for single images, series_images[]
// for a series (Image 3.0 Omni).
type KlingLegacyTaskResult struct {
	ResultType   string                   `json:"result_type"`
	Images       []KlingLegacyResultImage `json:"images"`
	SeriesImages []KlingLegacyResultImage `json:"series_images"`
}

// KlingLegacyResultImage is one image of a legacy task result.
type KlingLegacyResultImage struct {
	Index        int    `json:"index"`
	URL          string `json:"url"`
	WatermarkURL string `json:"watermark_url"`
}
