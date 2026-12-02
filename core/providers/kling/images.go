package kling

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	providerUtils "github.com/capsohq/bifrost/core/providers/utils"
	schemas "github.com/capsohq/bifrost/core/schemas"
	"github.com/valyala/fasthttp"
)

// Kling images on the image task routes (TXE-9122, contract C4 to C7). Kling makes images only as
// tasks, so the five models on sale are served by POST /v1/images/generations/tasks and
// /v1/images/edits/tasks and queried by GET /v1/images/tasks/{id}; the synchronous image routes
// stay unsupported (unsupported.go).
//
// Kling serves its image models on two APIs (kling.ai/document-api, read 2026-11-30):
//
//	kling-image-4.0      POST /image-generation/kling-4.0   new API, queried by GET /tasks?task_ids=
//	kling-image-v3       POST /v1/images/generations         legacy API, model_name kling-v3
//	kling-image-v2-1     POST /v1/images/generations         legacy API, model_name kling-v2-1
//	kling-image-o1       POST /v1/images/omni-image          legacy API, model_name kling-image-o1
//	kling-image-v3-omni  POST /v1/images/omni-image          legacy API, model_name kling-v3-omni
//
// A legacy task is queried at its create path: GET /v1/images/{generations|omni-image}/{id}.
// Both APIs take the API key as a Bearer token. Every operation is one call to Kling; Kling has no
// cancel API, so the provider does not implement schemas.ImageTaskCanceller.
//
// The caller's request maps onto Kling's fields as follows. Kling's own fields that have no
// unified counterpart are taken as extra params under Kling's names, and any other extra param is
// refused: each one changes what Kling makes, and so what it bills.
//
//	prompt                   -> contents[{type: prompt}] / prompt
//	input_images, images     -> contents[{type: refer_image, id: image_N}] / image / image_list
//	n                        -> settings.n / n
//	resolution               -> settings.resolution / resolution, in Kling's spelling ("2K" is "2k")
//	aspect_ratio             -> settings.aspect_ratio / aspect_ratio
//	negative_prompt          -> negative_prompt (Images 3.0 and 2.1)
//	callback_url             -> options.callback_url / callback_url
//	client_reference_id      -> options.external_task_id / external_task_id
//	extra result_type        -> settings.result_type / result_type ("single" or "series")
//	extra series_amount      -> settings.series_amount / series_amount (a whole number or "auto")
//	extra element_ids        -> contents[{type: element, id: element_N}] / element_list
//	extra image_reference    -> image_reference ("subject" or "face")
//	extra image_fidelity     -> image_fidelity (Image 2.1)
//	extra human_fidelity     -> human_fidelity (Image 2.1)
//	extra watermark          -> options.watermark_info.enabled / watermark_info.enabled
//
// Kling Image 4.0 names each reference input for the prompt: the reference images are @image_1,
// @image_2, ... and the elements @element_1, ... in the order they were sent. The omni-image
// endpoint refers to them as <<<image_1>>> by the same order.

// The image task create paths and Kling's API families.
const (
	klingImage40Path           = "/image-generation/kling-4.0"
	klingImage40LongPath       = "/long-image-generation/kling-4.0"
	klingLegacyGenerationsPath = "/v1/images/generations"
	klingLegacyOmniImagePath   = "/v1/images/omni-image"
	klingLegacyMultiImagePath  = "/v1/images/multi-image2image"
)

// klingImageAPI is the API family a model's create and query use.
type klingImageAPI int

const (
	klingImageAPINew         klingImageAPI = iota // new design standard: contents and settings, GET /tasks
	klingImageAPIGenerations                      // legacy /v1/images/generations
	klingImageAPIOmni                             // legacy /v1/images/omni-image
)

// The extra params a Kling image task takes, by Kling's own field names.
const (
	klingExtraResultType     = "result_type"
	klingExtraSeriesAmount   = "series_amount"
	klingExtraElementIDs     = "element_ids"
	klingExtraImageReference = "image_reference"
	klingExtraImageFidelity  = "image_fidelity"
	klingExtraHumanFidelity  = "human_fidelity"
)

// Kling's result types and the series amount that lets Kling choose the count.
const (
	klingResultSingle      = "single"
	klingResultSeries      = "series"
	klingSeriesAmountAuto  = "auto"
	klingImageRefSubject   = "subject"
	klingImageRefFace      = "face"
	klingAspectRatioAuto   = "auto"
	klingImageMaxPerTask   = 9  // n is 1 to 9 on every model
	klingImageMaxReference = 10 // reference images and elements together, on every model
)

// klingImageTaskFields are the unified fields an image generation task delivers. Every other is
// refused by core before a key is chosen (contract C4); prompt, seed and negative_prompt are
// exempt there and checked here. Of the task control fields, Kling takes a callback URL and an
// external task id; it has no deadline and writes to its own storage.
var klingImageTaskFields = []string{
	"n", "aspect_ratio", "resolution", "input_images", "response_format", "scene_image", "style_image",
	"subject_image", "long_image_skill", "long_image_length",
	schemas.TaskControlFieldCallbackURL, schemas.TaskControlFieldClientReferenceID,
}

// klingImageEditTaskFields are the unified fields of an image edit task: the edit's images are its
// reference images. A mask has no Kling field.
var klingImageEditTaskFields = []string{
	"n", "aspect_ratio", "resolution", "response_format",
	schemas.TaskControlFieldCallbackURL, schemas.TaskControlFieldClientReferenceID,
}

// klingImageModel is what one model's reference page and Kling's capability map allow.
type klingImageModel struct {
	api               klingImageAPI
	path              string   // the create path; a legacy task is queried at path/{id}
	modelName         string   // model_name on the legacy API; "" on the new API
	resolutions       []string // in Kling's spelling
	defaultResolution string   // the resolution Kling makes when none is sent, which it bills
	aspectRatios      []string
	seriesMax         int  // the largest series_amount; 0 when the model makes no series
	maxImages         int  // reference images
	multiImageMax     int  // subject images on /v1/images/multi-image2image; 0 when the model has no such route
	elements          bool // takes elements of the element library
	negativePrompt    bool // takes negative_prompt
	imageReference    bool // takes image_reference
	fidelity          bool // takes image_fidelity and human_fidelity
	longImage         bool // Kling Image 4.0's long image: one image, a skill and its own inputs
}

// Kling Image 4.0's long image: its skills, the ecommerce lengths (Kling makes medium when none is
// sent), and the ecommerce skill's reference images (1 to 3, required).
const (
	klingLongSkillEcommerce     = "ecommerce"
	klingLongSkillWebpage       = "webpage"
	klingLongLengthDefault      = "medium"
	klingLongEcommerceMaxImages = 3
)

var klingLongLengths = []string{"short", "medium", "long"}

// klingSeriesMin and klingSeriesDefault are a series' smallest count and the count Kling makes when
// series_amount is not sent ("Default to 4").
const (
	klingSeriesMin     = 2
	klingSeriesDefault = 4
)

var (
	klingAspectRatiosLegacy = []string{"16:9", "9:16", "1:1", "4:3", "3:4", "3:2", "2:3", "21:9"}
	klingAspectRatiosAuto   = append(append([]string(nil), klingAspectRatiosLegacy...), klingAspectRatioAuto)
)

// klingImageModels are the five image models on sale, by the caller name of research §6.3. A name
// that is not here is refused with caller_model_unknown.
var klingImageModels = map[string]klingImageModel{
	"kling-image-4.0": {
		api: klingImageAPINew, path: klingImage40Path,
		resolutions: []string{"2k", "4k", "8k"}, defaultResolution: "2k", aspectRatios: klingAspectRatiosAuto,
		seriesMax: 10, maxImages: klingImageMaxReference, elements: true,
	},
	// Kling Image 4.0's long image (TXE-9319, api/image/4-0/long-image-generation, read
	// 2026-12-01): one complete image per request, queried by GET /tasks like Image 4.0.
	"kling-image-4.0-long": {
		api: klingImageAPINew, path: klingImage40LongPath,
		resolutions: []string{"1k", "2k"}, defaultResolution: "1k",
		maxImages: klingLongEcommerceMaxImages, longImage: true,
	},
	"kling-image-v3": {
		api: klingImageAPIGenerations, path: klingLegacyGenerationsPath, modelName: "kling-v3",
		resolutions: []string{"1k", "2k"}, defaultResolution: "1k", aspectRatios: klingAspectRatiosLegacy,
		maxImages: 1, elements: true, negativePrompt: true, imageReference: true,
	},
	"kling-image-v2-1": {
		api: klingImageAPIGenerations, path: klingLegacyGenerationsPath, modelName: "kling-v2-1",
		resolutions: []string{"1k", "2k"}, defaultResolution: "1k", aspectRatios: klingAspectRatiosLegacy,
		maxImages: 1, multiImageMax: 4, negativePrompt: true, imageReference: true, fidelity: true,
	},
	"kling-image-o1": {
		api: klingImageAPIOmni, path: klingLegacyOmniImagePath, modelName: "kling-image-o1",
		resolutions: []string{"1k", "2k"}, defaultResolution: "1k", aspectRatios: klingAspectRatiosAuto,
		maxImages: klingImageMaxReference, elements: true,
	},
	"kling-image-v3-omni": {
		api: klingImageAPIOmni, path: klingLegacyOmniImagePath, modelName: "kling-v3-omni",
		resolutions: []string{"1k", "2k", "4k"}, defaultResolution: "1k", aspectRatios: klingAspectRatiosAuto,
		seriesMax: 9, maxImages: klingImageMaxReference, elements: true,
	},
}

// KlingImageModelNames returns the caller names of the image models this provider serves, sorted.
func KlingImageModelNames() []string {
	names := make([]string, 0, len(klingImageModels))
	for name := range klingImageModels {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// klingImageModelFor returns the model a caller name selects, or caller_model_unknown. The name is
// matched exactly: governance and pricing read it as the caller wrote it.
func klingImageModelFor(model string) (klingImageModel, *schemas.BifrostError) {
	spec, ok := klingImageModels[model]
	if !ok {
		bifrostErr := providerUtils.NewBifrostBadRequestError(fmt.Sprintf(
			"kling: model %q is not an image model this provider serves (served: %s)", schemas.BoundEchoedName(model), strings.Join(KlingImageModelNames(), ", ")))
		bifrostErr.Error.Param = "model"
		bifrostErr.ExtraFields.ErrorType = schemas.ErrorTypeCallerModelUnknown
		return klingImageModel{}, bifrostErr
	}
	return spec, nil
}

// klingImageTaskInput is an image task create once read from either route.
type klingImageTaskInput struct {
	model             string
	spec              klingImageModel
	prompt            string
	negativePrompt    string
	n                 *int
	resolution        string // Kling's spelling; "" when the request named none
	aspectRatio       string
	responseFormat    *string
	seed              *int
	images            []string // each a URL or bare Base64, as Kling takes them
	sceneImage        string   // Image 2.1's multi-image scene reference, as Kling takes it; "" when none
	styleImage        string   // a style reference (Image 2.1's multi-image route, a webpage long image); "" when none
	subjectImage      string   // a webpage long image's subject reference, as Kling takes it; "" when none
	longImageSkill    string   // a long image's skill; "" when not sent
	longImageLength   string   // a long image's ecommerce length; "" when not sent
	elementIDs        []string
	resultType        string
	seriesAmount      any // int, or "auto"; nil when not sent
	imageReference    string
	imageFidelity     *float64
	humanFidelity     *float64
	watermark         *bool
	callbackURL       *string
	clientReferenceID *string
}

// refuseKling is the caller_unsupported_parameter refusal of one field.
func refuseKling(param, message string) *schemas.BifrostError {
	return schemas.NewUnsupportedParameterError(param, message)
}

// klingImageGenerationInput reads an image generation task create.
func klingImageGenerationInput(request *schemas.BifrostImageGenerationRequest) (*klingImageTaskInput, *schemas.BifrostError) {
	spec, bifrostErr := klingImageModelFor(request.Model)
	if bifrostErr != nil {
		return nil, bifrostErr
	}
	in := &klingImageTaskInput{model: request.Model, spec: spec}
	if request.Input != nil {
		in.prompt = request.Input.Prompt
	}
	if p := request.Params; p != nil {
		in.n, in.responseFormat, in.seed = p.N, p.ResponseFormat, p.Seed
		if p.NegativePrompt != nil {
			in.negativePrompt = *p.NegativePrompt
		}
		if p.AspectRatio != nil {
			in.aspectRatio = strings.TrimSpace(*p.AspectRatio)
		}
		for _, image := range p.InputImages {
			converted := klingImageInput(image)
			if converted == "" {
				return nil, refuseKling("input_images", "kling: each input image must be an image URL or Base64; an empty one cannot be sent")
			}
			in.images = append(in.images, converted)
		}
		if p.SceneImage != nil {
			if in.sceneImage = klingImageInput(*p.SceneImage); in.sceneImage == "" {
				return nil, refuseKling("scene_image", "kling: scene_image must be an image URL or Base64")
			}
		}
		if p.StyleImage != nil {
			if in.styleImage = klingImageInput(*p.StyleImage); in.styleImage == "" {
				return nil, refuseKling("style_image", "kling: style_image must be an image URL or Base64")
			}
		}
		if p.SubjectImage != nil {
			if in.subjectImage = klingImageInput(*p.SubjectImage); in.subjectImage == "" {
				return nil, refuseKling("subject_image", "kling: subject_image must be an image URL or Base64")
			}
		}
		if p.LongImageSkill != nil {
			if in.longImageSkill = strings.TrimSpace(*p.LongImageSkill); in.longImageSkill == "" {
				return nil, refuseKling("long_image_skill", "kling: long_image_skill must be ecommerce or webpage")
			}
		}
		if p.LongImageLength != nil {
			if in.longImageLength = strings.TrimSpace(*p.LongImageLength); in.longImageLength == "" {
				return nil, refuseKling("long_image_length", "kling: long_image_length must be short, medium or long")
			}
		}
		if bifrostErr := in.readResolution(string(p.Resolution)); bifrostErr != nil {
			return nil, bifrostErr
		}
		if bifrostErr := in.readExtraParams(p.ExtraParams, p.Resolution != ""); bifrostErr != nil {
			return nil, bifrostErr
		}
	}
	if request.TaskControl != nil {
		in.callbackURL, in.clientReferenceID = request.TaskControl.CallbackURL, request.TaskControl.ClientReferenceID
	}
	return in, nil
}

// klingImageEditInput reads an image edit task create: the edit's images are the reference
// images, bytes sent as Base64 and URLs unchanged.
func klingImageEditInput(request *schemas.BifrostImageEditRequest) (*klingImageTaskInput, *schemas.BifrostError) {
	spec, bifrostErr := klingImageModelFor(request.Model)
	if bifrostErr != nil {
		return nil, bifrostErr
	}
	in := &klingImageTaskInput{model: request.Model, spec: spec}
	if request.Input != nil {
		in.prompt = request.Input.Prompt
		for _, image := range request.Input.Images {
			switch {
			case len(image.Image) > 0:
				in.images = append(in.images, base64.StdEncoding.EncodeToString(image.Image))
			case klingImageInput(image.URL) != "":
				in.images = append(in.images, klingImageInput(image.URL))
			default:
				return nil, refuseKling("images", "kling: each image must be image bytes, an image URL or Base64; an empty one cannot be sent")
			}
		}
	}
	if p := request.Params; p != nil {
		in.n, in.responseFormat, in.seed = p.N, p.ResponseFormat, p.Seed
		if p.NegativePrompt != nil {
			in.negativePrompt = *p.NegativePrompt
		}
		if p.AspectRatio != nil {
			in.aspectRatio = strings.TrimSpace(*p.AspectRatio)
		}
		if bifrostErr := in.readResolution(string(p.Resolution)); bifrostErr != nil {
			return nil, bifrostErr
		}
		if bifrostErr := in.readExtraParams(p.ExtraParams, p.Resolution != ""); bifrostErr != nil {
			return nil, bifrostErr
		}
	}
	if request.TaskControl != nil {
		in.callbackURL, in.clientReferenceID = request.TaskControl.CallbackURL, request.TaskControl.ClientReferenceID
	}
	return in, nil
}

// readResolution converts the unified resolution tier to Kling's spelling ("8K" is "8k"). A tier
// the model does not offer is refused.
func (in *klingImageTaskInput) readResolution(resolution string) *schemas.BifrostError {
	tier := strings.ToLower(strings.TrimSpace(resolution))
	if tier == "" {
		return nil
	}
	if !slices.Contains(in.spec.resolutions, tier) {
		return refuseKling("resolution", fmt.Sprintf("kling: resolution %q is not one of %s for %s",
			schemas.BoundEchoedName(resolution), strings.Join(in.spec.resolutions, ", "), in.model))
	}
	in.resolution = tier
	return nil
}

// readExtraParams reads Kling's own fields from the extra params and refuses every other extra
// param. The handlers keep a copy of each unified image field among the extras
// (schemas.UnifiedImageFields): it is skipped when the typed field is set, and refused when it is
// not, which means the caller sent a value of another JSON type.
func (in *klingImageTaskInput) readExtraParams(extra map[string]any, typedResolution bool) *schemas.BifrostError {
	for name, value := range extra {
		switch name {
		case "resolution":
			if typedResolution {
				continue
			}
			return refuseKling(name, "kling: resolution must be a string such as \"2K\"")
		case klingWatermarkExtra:
			enabled, ok := value.(bool)
			if !ok {
				return refuseKling(name, "kling: watermark must be true or false")
			}
			in.watermark = &enabled
		case klingExtraResultType:
			resultType, ok := value.(string)
			if !ok || (resultType != klingResultSingle && resultType != klingResultSeries) {
				return refuseKling(name, "kling: result_type must be \"single\" or \"series\"")
			}
			in.resultType = resultType
		case klingExtraSeriesAmount:
			if text, ok := value.(string); ok {
				if text != klingSeriesAmountAuto {
					return refuseKling(name, "kling: series_amount must be a whole number or \"auto\"")
				}
				in.seriesAmount = text
				continue
			}
			amount, ok := klingWholeNumber(value)
			if !ok {
				return refuseKling(name, "kling: series_amount must be a whole number or \"auto\"")
			}
			in.seriesAmount = amount
		case klingExtraElementIDs:
			ids, ok := klingElementIDList(value)
			if !ok {
				return refuseKling(name, "kling: element_ids must be a list of element ids, each a non-empty string")
			}
			in.elementIDs = ids
		case klingExtraImageReference:
			reference, ok := value.(string)
			if !ok || (reference != klingImageRefSubject && reference != klingImageRefFace) {
				return refuseKling(name, "kling: image_reference must be \"subject\" or \"face\"")
			}
			in.imageReference = reference
		case klingExtraImageFidelity, klingExtraHumanFidelity:
			fidelity, ok := klingNumber(value)
			if !ok || fidelity < 0 || fidelity > 1 {
				return refuseKling(name, fmt.Sprintf("kling: %s must be a number from 0 to 1", name))
			}
			if name == klingExtraImageFidelity {
				in.imageFidelity = &fidelity
			} else {
				in.humanFidelity = &fidelity
			}
		default:
			return refuseKling(name, fmt.Sprintf(
				"kling: the image task routes take no extra param %q; Kling's own fields are result_type, series_amount, element_ids, image_reference, image_fidelity, human_fidelity and watermark",
				schemas.BoundEchoedName(name)))
		}
	}
	// series_amount alone asks for a series (the TXE-9128 contract), so result_type need not be sent.
	if in.seriesAmount != nil && in.resultType == "" {
		in.resultType = klingResultSeries
	}
	return nil
}

// klingWholeNumber reads a JSON number that is a whole number.
func klingWholeNumber(value any) (int, bool) {
	number, ok := klingNumber(value)
	if !ok || number != math.Trunc(number) || math.Abs(number) > math.MaxInt32 {
		return 0, false
	}
	return int(number), true
}

// klingNumber reads a JSON number, never a string.
func klingNumber(value any) (float64, bool) {
	switch value.(type) {
	case string, bool, nil:
		return 0, false
	}
	number, ok := schemas.SafeExtractFloat64(value)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}

// klingElementIDList reads the element_ids extra param: a JSON array of non-empty strings.
func klingElementIDList(value any) ([]string, bool) {
	items, ok := value.([]any)
	if !ok {
		if list, isList := value.([]string); isList {
			items = make([]any, len(list))
			for i := range list {
				items[i] = list[i]
			}
		} else {
			return nil, false
		}
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return nil, false
		}
		out = append(out, strings.TrimSpace(text))
	}
	return out, true
}

// klingIsDecimalID reports whether id is the decimal digits of a legacy element id.
func klingIsDecimalID(id string) bool {
	if id == "" || len(id) > 19 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}

// multiImage reports whether the create goes to Kling Image 2.1's POST /v1/images/multi-image2image
// (the TXE-9128 rule): two or more reference images, or a scene or style image. One reference
// image and no scene or style is image-to-image on /v1/images/generations.
func (in *klingImageTaskInput) multiImage() bool {
	return in.spec.multiImageMax > 0 && (len(in.images) >= 2 || in.sceneImage != "" || in.styleImage != "")
}

// referenceInputs is the number of reference inputs the create sends Kling: images, the scene and
// style images, and elements.
func (in *klingImageTaskInput) referenceInputs() int {
	count := len(in.images) + len(in.elementIDs)
	if in.sceneImage != "" {
		count++
	}
	if in.styleImage != "" {
		count++
	}
	if in.subjectImage != "" {
		count++
	}
	return count
}

// createPath is the path of the create, and of the query of a legacy task.
func (in *klingImageTaskInput) createPath() string {
	if in.multiImage() {
		return klingLegacyMultiImagePath
	}
	return in.spec.path
}

// validateMultiImage refuses what Kling Image 2.1's multi-image route cannot take: no subject
// image, more than it takes, and the fields of the generations endpoint it has no counterpart for.
func (in *klingImageTaskInput) validateMultiImage() *schemas.BifrostError {
	if in.spec.multiImageMax == 0 {
		for _, field := range []struct{ name, value string }{{"scene_image", in.sceneImage}, {"style_image", in.styleImage}} {
			if field.value != "" {
				return refuseKling(field.name, fmt.Sprintf("kling: %s takes no %s; only kling-image-v2-1's multi-image route does", in.model, field.name))
			}
		}
		return nil
	}
	if !in.multiImage() {
		return nil
	}
	if len(in.images) == 0 {
		param := "scene_image"
		if in.sceneImage == "" {
			param = "style_image"
		}
		return refuseKling(param, "kling: a scene or style image needs at least one subject image in input_images")
	}
	if len(in.images) > in.spec.multiImageMax {
		return refuseKling("input_images", fmt.Sprintf("kling: %s takes at most %d subject images", in.model, in.spec.multiImageMax))
	}
	if in.resolution != "" {
		return refuseKling("resolution", "kling: Image 2.1's multi-image route takes no resolution")
	}
	for _, field := range []struct {
		name string
		set  bool
	}{
		{"negative_prompt", in.negativePrompt != ""},
		{klingExtraElementIDs, len(in.elementIDs) > 0},
		{klingExtraImageReference, in.imageReference != ""},
		{klingExtraImageFidelity, in.imageFidelity != nil},
		{klingExtraHumanFidelity, in.humanFidelity != nil},
	} {
		if field.set {
			return refuseKling(field.name, fmt.Sprintf(
				"kling: %s is not taken with several reference images or a scene or style image (Image 2.1's multi-image route)", field.name))
		}
	}
	return nil
}

// validateLongImage refuses what Kling Image 4.0's long image cannot take (TXE-9319): it makes one
// image (n is 1), and each skill takes its own inputs. ecommerce needs one to three reference
// images (refer_image) and takes a length; webpage takes at most one style and one subject
// reference image, no reference image and no length.
//
// A request that names no skill is a webpage design, the one skill that needs no image, and an
// ecommerce request that names no length is medium, Kling's own default (agreed with TXE-9128:
// Tokun prices a request at a priced field's default when the request leaves it out). Both
// defaults are written into the input, so Kling receives the shape the request is billed at.
func (in *klingImageTaskInput) validateLongImage() *schemas.BifrostError {
	if in.longImageSkill == "" {
		in.longImageSkill = klingLongSkillWebpage
	}
	if in.longImageSkill == klingLongSkillEcommerce && in.longImageLength == "" {
		in.longImageLength = klingLongLengthDefault
	}
	if in.n != nil && *in.n != 1 {
		return refuseKling("n", "kling: a long image request makes one image; n must be 1")
	}
	for _, field := range []struct {
		name string
		set  bool
	}{
		{"negative_prompt", in.negativePrompt != ""},
		{klingExtraElementIDs, len(in.elementIDs) > 0},
		{"scene_image", in.sceneImage != ""},
		{klingExtraImageReference, in.imageReference != ""},
		{klingExtraImageFidelity, in.imageFidelity != nil},
		{klingExtraHumanFidelity, in.humanFidelity != nil},
	} {
		if field.set {
			return refuseKling(field.name, fmt.Sprintf("kling: %s takes no %s", in.model, field.name))
		}
	}
	switch in.longImageSkill {
	case klingLongSkillEcommerce:
		if len(in.images) == 0 || len(in.images) > klingLongEcommerceMaxImages {
			return refuseKling("input_images", fmt.Sprintf(
				"kling: an ecommerce long image needs 1 to %d reference images (input_images)", klingLongEcommerceMaxImages))
		}
		for _, field := range []struct{ name, value string }{{"style_image", in.styleImage}, {"subject_image", in.subjectImage}} {
			if field.value != "" {
				return refuseKling(field.name, fmt.Sprintf(
					"kling: an ecommerce long image takes no %s; send its reference images as input_images", field.name))
			}
		}
		if !slices.Contains(klingLongLengths, in.longImageLength) {
			return refuseKling("long_image_length", fmt.Sprintf("kling: long_image_length %q is not one of %s",
				schemas.BoundEchoedName(in.longImageLength), strings.Join(klingLongLengths, ", ")))
		}
	case klingLongSkillWebpage:
		if len(in.images) > 0 {
			return refuseKling("input_images", "kling: a webpage long image takes no reference images; send style_image or subject_image")
		}
		if in.longImageLength != "" {
			return refuseKling("long_image_length", "kling: long_image_length applies to an ecommerce long image only")
		}
	default:
		return refuseKling("long_image_skill", fmt.Sprintf("kling: long_image_skill %q is not ecommerce or webpage",
			schemas.BoundEchoedName(in.longImageSkill)))
	}
	return nil
}

// validate refuses, before any upstream call, every value Kling cannot take as given for the
// model (contract C4 agreement three): Bifrost never drops such a field, changes it or clamps it.
func (in *klingImageTaskInput) validate() *schemas.BifrostError {
	spec := in.spec
	if strings.TrimSpace(in.prompt) == "" {
		return providerUtils.NewBifrostBadRequestError("kling: prompt is required")
	}
	if in.seed != nil {
		return refuseKling("seed", "kling: the image APIs have no seed parameter")
	}
	if in.responseFormat != nil && *in.responseFormat != "url" {
		return refuseKling("response_format", "kling: images are returned as links; response_format must be url")
	}
	if in.aspectRatio != "" && len(spec.aspectRatios) == 0 {
		return refuseKling("aspect_ratio", fmt.Sprintf("kling: %s takes no aspect_ratio", in.model))
	}
	if in.aspectRatio != "" && !slices.Contains(spec.aspectRatios, in.aspectRatio) {
		return refuseKling("aspect_ratio", fmt.Sprintf("kling: aspect_ratio %q is not one of %s for %s",
			schemas.BoundEchoedName(in.aspectRatio), strings.Join(spec.aspectRatios, ", "), in.model))
	}

	// Single images or a series.
	if in.resultType == klingResultSeries {
		if spec.seriesMax == 0 {
			param := klingExtraResultType
			if in.seriesAmount != nil {
				param = klingExtraSeriesAmount
			}
			return refuseKling(param, fmt.Sprintf("kling: %s makes no image series", in.model))
		}
		if in.n != nil {
			return refuseKling("n", "kling: n and series_amount cannot be sent together; a series' count is series_amount")
		}
	}
	if in.seriesAmount != nil {
		if in.resultType != klingResultSeries {
			return refuseKling(klingExtraSeriesAmount, "kling: series_amount makes a series, so it cannot be sent with result_type \"single\"")
		}
		if amount, isCount := in.seriesAmount.(int); isCount && (amount < klingSeriesMin || amount > spec.seriesMax) {
			return refuseKling(klingExtraSeriesAmount, fmt.Sprintf("kling: series_amount %d is outside %d to %d for %s",
				amount, klingSeriesMin, spec.seriesMax, in.model))
		}
	}
	if in.n != nil && (*in.n < 1 || *in.n > klingImageMaxPerTask) {
		return refuseKling("n", fmt.Sprintf("kling: n %d is outside 1 to %d", *in.n, klingImageMaxPerTask))
	}

	// Reference inputs.
	if spec.longImage {
		return in.validateLongImage()
	}
	for _, field := range []struct{ name, value string }{
		{"long_image_skill", in.longImageSkill}, {"long_image_length", in.longImageLength}, {"subject_image", in.subjectImage},
	} {
		if field.value != "" {
			return refuseKling(field.name, fmt.Sprintf("kling: %s takes no %s; only kling-image-4.0-long does", in.model, field.name))
		}
	}
	if bifrostErr := in.validateMultiImage(); bifrostErr != nil {
		return bifrostErr
	}
	if in.multiImage() {
		return nil
	}
	if len(in.images) > spec.maxImages {
		return refuseKling("input_images", fmt.Sprintf("kling: %s takes at most %d reference image(s)", in.model, spec.maxImages))
	}
	if len(in.elementIDs) > 0 {
		if !spec.elements {
			return refuseKling(klingExtraElementIDs, fmt.Sprintf("kling: %s takes no elements", in.model))
		}
		if spec.api != klingImageAPINew {
			for _, id := range in.elementIDs {
				if !klingIsDecimalID(id) {
					return refuseKling(klingExtraElementIDs, fmt.Sprintf(
						"kling: element id %q is not a decimal element id, which the legacy API takes", schemas.BoundEchoedName(id)))
				}
			}
		}
	}
	if len(in.images)+len(in.elementIDs) > klingImageMaxReference {
		return refuseKling("input_images", fmt.Sprintf(
			"kling: reference images and elements together are at most %d", klingImageMaxReference))
	}

	// Fields of the legacy generations endpoint only.
	if in.negativePrompt != "" {
		if !spec.negativePrompt {
			return refuseKling("negative_prompt", fmt.Sprintf(
				"kling: %s takes no negative_prompt; write negative descriptions in the prompt", in.model))
		}
		if len(in.images) > 0 {
			return refuseKling("negative_prompt", "kling: negative_prompt is not supported with a reference image (image-to-image)")
		}
	}
	if in.imageReference != "" {
		if !spec.imageReference {
			return refuseKling(klingExtraImageReference, fmt.Sprintf("kling: %s takes no image_reference", in.model))
		}
		if len(in.images) == 0 {
			return refuseKling(klingExtraImageReference, "kling: image_reference needs a reference image")
		}
	}
	if in.imageFidelity != nil || in.humanFidelity != nil {
		param := klingExtraImageFidelity
		if in.imageFidelity == nil {
			param = klingExtraHumanFidelity
		}
		if !spec.fidelity {
			return refuseKling(param, fmt.Sprintf("kling: %s takes no %s; only kling-image-v2-1 does", in.model, param))
		}
		if len(in.images) == 0 {
			return refuseKling(param, fmt.Sprintf("kling: %s needs a reference image", param))
		}
	}
	if in.humanFidelity != nil && in.imageReference != klingImageRefSubject {
		return refuseKling(klingExtraHumanFidelity, "kling: human_fidelity takes effect only with image_reference \"subject\"")
	}
	return nil
}

// billedImages is the number of images the create asks Kling for, which Kling bills: n (1 when
// unset) for single images, series_amount (Kling's default 4 when unset) for a series. A series of
// "auto" is billed at the model's largest series, since Kling decides the count only as it runs.
func (in *klingImageTaskInput) billedImages() int {
	if in.resultType == klingResultSeries {
		switch amount := in.seriesAmount.(type) {
		case int:
			return amount
		case string:
			return in.spec.seriesMax
		}
		return klingSeriesDefault
	}
	if in.n != nil {
		return *in.n
	}
	return 1
}

// billedParameters are the pricing dimensions of the create: the resolution tier Kling makes,
// which is the model's default when the request named none, and the aspect ratio.
func (in *klingImageTaskInput) billedParameters() *schemas.ImageGenerationResponseParameters {
	resolution := in.resolution
	if resolution == "" {
		resolution = in.spec.defaultResolution
	}
	params := &schemas.ImageGenerationResponseParameters{
		Resolution:  strings.ToUpper(resolution),
		AspectRatio: in.aspectRatio,
	}
	// A long image is priced by its skill and, for ecommerce, its length, both set by
	// validateLongImage when the request leaves them out.
	if in.spec.longImage {
		params.LongImageSkill = in.longImageSkill
		if in.longImageSkill == klingLongSkillEcommerce {
			params.LongImageLength = in.longImageLength
		}
	}
	return params
}

// toKlingLongImageRequest builds the body of POST /long-image-generation/kling-4.0 for a validated
// input: the prompt, then the reference images (refer_image, named @image_N), the style reference
// (style_refer_image, @style_image) and the subject reference (subject_refer_image, @subject_image).
func toKlingLongImageRequest(in *klingImageTaskInput) *KlingLongImageRequest {
	body := &KlingLongImageRequest{
		Contents: []KlingImageContent{{Type: klingContentPrompt, Text: in.prompt}},
		Settings: KlingLongImageSettings{Skill: in.longImageSkill, Length: in.longImageLength, Resolution: in.resolution},
	}
	for i, image := range in.images {
		body.Contents = append(body.Contents, KlingImageContent{Type: klingContentReferImage, URL: image, ID: "image_" + strconv.Itoa(i+1)})
	}
	if in.styleImage != "" {
		body.Contents = append(body.Contents, KlingImageContent{Type: klingContentStyleReferImage, URL: in.styleImage, ID: "style_image"})
	}
	if in.subjectImage != "" {
		body.Contents = append(body.Contents, KlingImageContent{Type: klingContentSubjectReferImage, URL: in.subjectImage, ID: "subject_image"})
	}
	if in.callbackURL != nil || in.clientReferenceID != nil || in.watermark != nil {
		body.Options = &KlingOptions{CallbackURL: in.callbackURL, ExternalTaskID: in.clientReferenceID}
		if in.watermark != nil {
			body.Options.WatermarkInfo = &KlingWatermarkInfo{Enabled: *in.watermark}
		}
	}
	return body
}

// toKlingImageRequest builds the body of POST /image-generation/kling-4.0 for a validated input.
func toKlingImageRequest(in *klingImageTaskInput) *KlingImageRequest {
	body := &KlingImageRequest{Contents: []KlingImageContent{{Type: klingContentPrompt, Text: in.prompt}}}
	for i, image := range in.images {
		body.Contents = append(body.Contents, KlingImageContent{Type: klingContentReferImage, URL: image, ID: "image_" + strconv.Itoa(i+1)})
	}
	for i, id := range in.elementIDs {
		body.Contents = append(body.Contents, KlingImageContent{Type: klingContentElement, ElementID: id, ID: "element_" + strconv.Itoa(i+1)})
	}
	settings := &KlingImageSettings{
		ResultType: in.resultType, N: in.n, SeriesAmount: in.seriesAmount, Resolution: in.resolution, AspectRatio: in.aspectRatio,
	}
	if settings.ResultType != "" || settings.N != nil || settings.SeriesAmount != nil || settings.Resolution != "" || settings.AspectRatio != "" {
		body.Settings = settings
	}
	if in.callbackURL != nil || in.clientReferenceID != nil || in.watermark != nil {
		body.Options = &KlingOptions{CallbackURL: in.callbackURL, ExternalTaskID: in.clientReferenceID}
		if in.watermark != nil {
			body.Options.WatermarkInfo = &KlingWatermarkInfo{Enabled: *in.watermark}
		}
	}
	return body
}

// toKlingLegacyImageRequest builds the body of the legacy generations or omni-image create for a
// validated input.
func toKlingLegacyImageRequest(in *klingImageTaskInput) *KlingLegacyImageRequest {
	body := &KlingLegacyImageRequest{
		ModelName: in.spec.modelName, Prompt: in.prompt, N: in.n, Resolution: in.resolution, AspectRatio: in.aspectRatio,
		CallbackURL: in.callbackURL, ExternalTaskID: in.clientReferenceID,
	}
	if in.negativePrompt != "" {
		body.NegativePrompt = &in.negativePrompt
	}
	switch in.spec.api {
	case klingImageAPIGenerations:
		if len(in.images) > 0 {
			body.Image = in.images[0]
		}
		body.ImageReference = in.imageReference
		body.ImageFidelity, body.HumanFidelity = in.imageFidelity, in.humanFidelity
	case klingImageAPIOmni:
		for _, image := range in.images {
			body.ImageList = append(body.ImageList, KlingLegacyImageItem{Image: image})
		}
		body.ResultType, body.SeriesAmount = in.resultType, in.seriesAmount
	}
	for _, id := range in.elementIDs {
		body.ElementList = append(body.ElementList, KlingLegacyElementItem{ElementID: json.Number(id)})
	}
	if in.watermark != nil {
		body.WatermarkInfo = &KlingWatermarkInfo{Enabled: *in.watermark}
	}
	return body
}

// toKlingMultiImageRequest builds the body of Image 2.1's POST /v1/images/multi-image2image for a
// validated input: the reference images are subject_image_list, in order.
func toKlingMultiImageRequest(in *klingImageTaskInput) *KlingMultiImageRequest {
	body := &KlingMultiImageRequest{
		ModelName: in.spec.modelName, Prompt: in.prompt, SceneImage: in.sceneImage, StyleImage: in.styleImage,
		N: in.n, AspectRatio: in.aspectRatio, CallbackURL: in.callbackURL, ExternalTaskID: in.clientReferenceID,
	}
	for _, image := range in.images {
		body.SubjectImageList = append(body.SubjectImageList, KlingSubjectImage{SubjectImage: image})
	}
	if in.watermark != nil {
		body.WatermarkInfo = &KlingWatermarkInfo{Enabled: *in.watermark}
	}
	return body
}

// toKlingImageBody converts a validated input to the body of its model's create path.
func toKlingImageBody(in *klingImageTaskInput) providerUtils.RequestBodyWithExtraParams {
	if in.spec.longImage {
		return toKlingLongImageRequest(in)
	}
	if in.spec.api == klingImageAPINew {
		return toKlingImageRequest(in)
	}
	if in.multiImage() {
		return toKlingMultiImageRequest(in)
	}
	return toKlingLegacyImageRequest(in)
}

// ToKlingImageGenerationRequest converts an image generation task create to the body of the Kling
// create path its model selects. A request Kling cannot take as given is refused with the error
// ImageGenerationTask answers.
func ToKlingImageGenerationRequest(request *schemas.BifrostImageGenerationRequest) (providerUtils.RequestBodyWithExtraParams, error) {
	if request == nil {
		return nil, providerUtils.InvalidRequestErrorf("prompt is required")
	}
	in, bifrostErr := klingImageGenerationInput(request)
	if bifrostErr == nil {
		bifrostErr = in.validate()
	}
	if bifrostErr != nil {
		return nil, providerUtils.ConverterBifrostError(bifrostErr)
	}
	return toKlingImageBody(in), nil
}

// ToKlingImageEditRequest converts an image edit task create the same way.
func ToKlingImageEditRequest(request *schemas.BifrostImageEditRequest) (providerUtils.RequestBodyWithExtraParams, error) {
	if request == nil {
		return nil, providerUtils.InvalidRequestErrorf("prompt is required")
	}
	in, bifrostErr := klingImageEditInput(request)
	if bifrostErr == nil {
		bifrostErr = in.validate()
	}
	if bifrostErr != nil {
		return nil, providerUtils.ConverterBifrostError(bifrostErr)
	}
	return toKlingImageBody(in), nil
}

// ImageGenerationTask submits an image generation task: one POST to the model's create path.
func (provider *KlingProvider) ImageGenerationTask(ctx *schemas.BifrostContext, key schemas.Key, request *schemas.BifrostImageGenerationRequest) (*schemas.BifrostImageTaskResponse, *schemas.BifrostError) {
	if bifrostErr := providerUtils.CheckOperationAllowed(schemas.Kling, provider.customProviderConfig, schemas.ImageGenerationTaskRequest); bifrostErr != nil {
		return nil, bifrostErr
	}
	in, bifrostErr := klingImageGenerationInput(request)
	if bifrostErr != nil {
		return nil, bifrostErr
	}
	return provider.submitImageTask(ctx, key, request, schemas.ImageGenerationTaskRequest, in)
}

// ImageEditTask submits an image edit task: one POST to the model's create path, with the edit's
// images as the reference images.
func (provider *KlingProvider) ImageEditTask(ctx *schemas.BifrostContext, key schemas.Key, request *schemas.BifrostImageEditRequest) (*schemas.BifrostImageTaskResponse, *schemas.BifrostError) {
	if bifrostErr := providerUtils.CheckOperationAllowed(schemas.Kling, provider.customProviderConfig, schemas.ImageEditTaskRequest); bifrostErr != nil {
		return nil, bifrostErr
	}
	in, bifrostErr := klingImageEditInput(request)
	if bifrostErr != nil {
		return nil, bifrostErr
	}
	return provider.submitImageTask(ctx, key, request, schemas.ImageEditTaskRequest, in)
}

// submitImageTask validates, sends the one create, and returns the task object Kling answered.
func (provider *KlingProvider) submitImageTask(ctx *schemas.BifrostContext, key schemas.Key, request providerUtils.RequestBodyGetter, requestType schemas.RequestType, in *klingImageTaskInput) (*schemas.BifrostImageTaskResponse, *schemas.BifrostError) {
	if bifrostErr := in.validate(); bifrostErr != nil {
		return nil, bifrostErr
	}
	jsonData, bifrostErr := providerUtils.CheckContextAndGetRequestBody(ctx, request,
		func() (providerUtils.RequestBodyWithExtraParams, error) {
			return toKlingImageBody(in), nil
		})
	if bifrostErr != nil {
		return nil, bifrostErr
	}

	sendBackRawRequest := providerUtils.ShouldSendBackRawRequest(ctx, provider.sendBackRawRequest)
	sendBackRawResponse := providerUtils.ShouldSendBackRawResponse(ctx, provider.sendBackRawResponse)
	requestURL := provider.requestURL(ctx, in.createPath(), requestType)
	body, latency, bifrostErr := provider.do(ctx, key, fasthttp.MethodPost, requestURL, jsonData, sendBackRawRequest, sendBackRawResponse)
	if bifrostErr != nil {
		return nil, bifrostErr
	}

	var task *schemas.BifrostImageTaskResponse
	var rawRequest, rawResponse interface{}
	if in.spec.api == klingImageAPINew {
		var createResp KlingImageCreateResponse
		rawRequest, rawResponse, bifrostErr = providerUtils.HandleProviderResponseCtx(ctx, body, &createResp, jsonData, sendBackRawRequest, sendBackRawResponse)
		if bifrostErr != nil {
			return nil, providerUtils.SetErrorLatency(bifrostErr, latency)
		}
		if bifrostErr := klingEnvelopeError(&createResp.KlingEnvelope); bifrostErr != nil {
			return nil, providerUtils.EnrichError(ctx, bifrostErr, jsonData, body, sendBackRawRequest, sendBackRawResponse, latency)
		}
		if createResp.Data == nil || createResp.Data.ID == "" {
			return nil, providerUtils.EnrichError(ctx, schemas.NewProviderEmptyResultError("kling answered the create call with no task id"), jsonData, body, sendBackRawRequest, sendBackRawResponse, latency)
		}
		task = toBifrostKlingImageTask(createResp.Data, klingImageTaskRef{id: createResp.Data.ID, model: in.model, images: in.billedImages()})
	} else {
		var createResp KlingLegacyImageResponse
		rawRequest, rawResponse, bifrostErr = providerUtils.HandleProviderResponseCtx(ctx, body, &createResp, jsonData, sendBackRawRequest, sendBackRawResponse)
		if bifrostErr != nil {
			return nil, providerUtils.SetErrorLatency(bifrostErr, latency)
		}
		if bifrostErr := klingEnvelopeError(&createResp.KlingEnvelope); bifrostErr != nil {
			return nil, providerUtils.EnrichError(ctx, bifrostErr, jsonData, body, sendBackRawRequest, sendBackRawResponse, latency)
		}
		if createResp.Data == nil || createResp.Data.TaskID == "" {
			return nil, providerUtils.EnrichError(ctx, schemas.NewProviderEmptyResultError("kling answered the create call with no task id"), jsonData, body, sendBackRawRequest, sendBackRawResponse, latency)
		}
		task = toBifrostKlingLegacyImageTask(createResp.Data, klingImageTaskRef{id: createResp.Data.TaskID, model: in.model, images: in.billedImages(), multiImage: in.multiImage()})
	}

	task.ID = providerUtils.AddVideoIDProviderSuffix(task.ID, provider.GetProviderKey())
	task.BilledImages = in.billedImages()
	task.BilledInputImages = in.referenceInputs()
	task.BilledParameters = in.billedParameters()
	task.ExtraFields.Latency = latency.Milliseconds()
	if sendBackRawRequest {
		task.ExtraFields.RawRequest = rawRequest
	}
	if sendBackRawResponse {
		task.ExtraFields.RawResponse = rawResponse
	}
	return task, nil
}

// ImageTaskRetrieve queries a task once: GET /tasks?task_ids= for Kling Image 4.0, GET
// {create path}/{id} on the legacy API.
func (provider *KlingProvider) ImageTaskRetrieve(ctx *schemas.BifrostContext, key schemas.Key, request *schemas.BifrostImageTaskRetrieveRequest) (*schemas.BifrostImageTaskResponse, *schemas.BifrostError) {
	if bifrostErr := providerUtils.CheckOperationAllowed(schemas.Kling, provider.customProviderConfig, schemas.ImageTaskRetrieveRequest); bifrostErr != nil {
		return nil, bifrostErr
	}
	providerName := provider.GetProviderKey()
	vendorID := providerUtils.StripVideoIDProviderSuffix(request.ID, providerName)
	ref, bifrostErr := decodeKlingImageTaskID(vendorID)
	if bifrostErr != nil {
		return nil, bifrostErr
	}
	spec := klingImageModels[ref.model]

	sendBackRawResponse := providerUtils.ShouldSendBackRawResponse(ctx, provider.sendBackRawResponse)
	var requestURL string
	if spec.api == klingImageAPINew {
		requestURL = provider.requestURL(ctx, klingTasksPath, schemas.ImageTaskRetrieveRequest) + "?" + klingTaskIDsParam + "=" + url.QueryEscape(ref.id)
	} else {
		requestURL = provider.requestURL(ctx, ref.createPath(spec)+"/"+url.PathEscape(ref.id), schemas.ImageTaskRetrieveRequest)
	}
	body, latency, bifrostErr := provider.do(ctx, key, fasthttp.MethodGet, requestURL, nil, false, sendBackRawResponse)
	if bifrostErr != nil {
		return nil, bifrostErr
	}

	var task *schemas.BifrostImageTaskResponse
	var rawResponse interface{}
	if spec.api == klingImageAPINew {
		var queryResp KlingImageQueryResponse
		_, rawResponse, bifrostErr = providerUtils.HandleProviderResponseCtx(ctx, body, &queryResp, nil, false, sendBackRawResponse)
		if bifrostErr != nil {
			return nil, providerUtils.SetErrorLatency(bifrostErr, latency)
		}
		if bifrostErr := klingEnvelopeError(&queryResp.KlingEnvelope); bifrostErr != nil {
			return nil, providerUtils.EnrichError(ctx, bifrostErr, nil, body, false, sendBackRawResponse, latency)
		}
		var found *KlingImageTask
		for i := range queryResp.Data {
			if queryResp.Data[i].ID == ref.id {
				found = &queryResp.Data[i]
			}
		}
		if found == nil {
			return nil, providerUtils.EnrichError(ctx, newKlingTaskNotFoundError("task id", ref.id), nil, body, false, sendBackRawResponse, latency)
		}
		task = toBifrostKlingImageTask(found, ref)
	} else {
		var queryResp KlingLegacyImageResponse
		_, rawResponse, bifrostErr = providerUtils.HandleProviderResponseCtx(ctx, body, &queryResp, nil, false, sendBackRawResponse)
		if bifrostErr != nil {
			return nil, providerUtils.SetErrorLatency(bifrostErr, latency)
		}
		if bifrostErr := klingEnvelopeError(&queryResp.KlingEnvelope); bifrostErr != nil {
			return nil, providerUtils.EnrichError(ctx, bifrostErr, nil, body, false, sendBackRawResponse, latency)
		}
		if queryResp.Data == nil || queryResp.Data.TaskID == "" {
			return nil, providerUtils.EnrichError(ctx, newKlingTaskNotFoundError("task id", ref.id), nil, body, false, sendBackRawResponse, latency)
		}
		task = toBifrostKlingLegacyImageTask(queryResp.Data, ref)
	}
	task.ID = providerUtils.AddVideoIDProviderSuffix(task.ID, providerName)
	task.ExtraFields.Latency = latency.Milliseconds()
	if sendBackRawResponse {
		task.ExtraFields.RawResponse = rawResponse
	}
	return task, nil
}

// A Kling image task is queried by its model's API, and the model is not in Kling's task id, so
// Bifrost's task id carries it. Bifrost stores no task (contract C7): the vendor part of
// "{vendor part}:kling" is
//
//	{Kling task id}|{caller model}|{images asked for}
//	{Kling task id}|kling-image-v2-1|{images asked for}|multi-image2image
//
// The image count is what a task Kling's risk control blocked filtered (content_filter). The fourth
// part marks a task Image 2.1 made on its multi-image route, which is queried at that route's path.
const (
	klingImageTaskIDSeparator = "|"
	klingImageTaskIDMulti     = "multi-image2image"
)

// klingImageTaskRef is what an image task id carries.
type klingImageTaskRef struct {
	id         string // Kling's task id
	model      string // the caller name the task was created with
	images     int    // the images the create asked for
	multiImage bool   // created on Image 2.1's /v1/images/multi-image2image
}

// encode builds the vendor part of the task id.
func (ref klingImageTaskRef) encode() string {
	encoded := ref.id + klingImageTaskIDSeparator + ref.model + klingImageTaskIDSeparator + strconv.Itoa(ref.images)
	if ref.multiImage {
		encoded += klingImageTaskIDSeparator + klingImageTaskIDMulti
	}
	return encoded
}

// createPath is the create path of a legacy task, at which it is queried.
func (ref klingImageTaskRef) createPath(spec klingImageModel) string {
	if ref.multiImage {
		return klingLegacyMultiImagePath
	}
	return spec.path
}

// decodeKlingImageTaskID reads the vendor part of an image task id. An id this provider did not
// return (no model, a model it does not serve, a count that is not one, a route mark on a model
// without that route) is refused: the query path depends on the model and the route.
func decodeKlingImageTaskID(vendorID string) (klingImageTaskRef, *schemas.BifrostError) {
	parts := strings.Split(vendorID, klingImageTaskIDSeparator)
	invalid := providerUtils.NewBifrostBadRequestError(
		"kling: invalid image task id; use the id the image task create returned ({task id}|{model}|{images}:kling)")
	if (len(parts) != 3 && len(parts) != 4) || parts[0] == "" || strings.Contains(parts[0], ",") {
		return klingImageTaskRef{}, invalid
	}
	spec, ok := klingImageModels[parts[1]]
	if !ok {
		return klingImageTaskRef{}, invalid
	}
	images, err := strconv.Atoi(parts[2])
	if err != nil || images < 1 {
		return klingImageTaskRef{}, invalid
	}
	ref := klingImageTaskRef{id: parts[0], model: parts[1], images: images}
	if len(parts) == 4 {
		if parts[3] != klingImageTaskIDMulti || spec.multiImageMax == 0 {
			return klingImageTaskRef{}, invalid
		}
		ref.multiImage = true
	}
	return ref, nil
}

// klingLegacyImageStatuses maps the legacy API's task status strings one to one; the new API's
// are klingVideoStatuses. The legacy API writes "succeed" for a finished task.
var klingLegacyImageStatuses = providerUtils.VideoStatusTable{
	"submitted":  schemas.VideoStatusQueued,
	"processing": schemas.VideoStatusInProgress,
	"succeed":    schemas.VideoStatusCompleted,
	"failed":     schemas.VideoStatusFailed,
}

// applyKlingImageStatus sets status and provider_status from Kling's string. A string the table
// does not know is in_progress: Bifrost does not know it to be terminal.
func applyKlingImageStatus(task *schemas.BifrostImageTaskResponse, table providerUtils.VideoStatusTable, raw string) {
	task.ProviderStatus = raw
	status, ok := table.Lookup(raw)
	if !ok {
		status = schemas.VideoStatusInProgress
	}
	task.Status = status
}

// newKlingImageTask is the task object's common part: the id, model, status and creation time.
func newKlingImageTask(ref klingImageTaskRef, table providerUtils.VideoStatusTable, rawStatus string, createdMillis int64) *schemas.BifrostImageTaskResponse {
	task := &schemas.BifrostImageTaskResponse{
		ID:     ref.encode(),
		Object: schemas.ImageTaskObject,
		Model:  ref.model,
		Data:   []schemas.TaskArtifact{},
	}
	if createdMillis > 0 {
		task.CreatedAt = klingMillisToSeconds(createdMillis)
	}
	applyKlingImageStatus(task, table, rawStatus)
	return task
}

// finishKlingImageTask fills what depends on the status: the delivered images and their expiry on
// a completed task, the error and content filter on a failed one, and the usage Kling reported.
func finishKlingImageTask(task *schemas.BifrostImageTaskResponse, ref klingImageTaskRef, links []string, message string, updatedMillis int64, vendorCost *schemas.VendorCost) {
	switch task.Status {
	case schemas.VideoStatusCompleted:
		for _, link := range links {
			task.Data = append(task.Data, schemas.TaskArtifact{
				Type:        schemas.VideoOutputTypeURL,
				URL:         schemas.Ptr(link),
				ContentType: klingImageContentType(link),
			})
		}
		if updatedMillis > 0 {
			task.CompletedAt = schemas.Ptr(klingMillisToSeconds(updatedMillis))
		}
		task.ExpiresAt = providerUtils.VideoExpiresAt(nil, task.CompletedAt, klingLinkLifetime)
	case schemas.VideoStatusFailed:
		// Kling's task object carries a failure message and no failure code.
		task.Error = &schemas.TaskError{Message: message}
		if klingIsRiskControlFailure(message) {
			task.ContentFilter = &schemas.ContentFilterInfo{FilteredCount: ref.images, Reasons: []string{message}}
		}
	}
	usage := &schemas.ImageUsage{VendorCost: vendorCost}
	if task.Status == schemas.VideoStatusCompleted {
		usage.OutputImages = schemas.Ptr(len(task.Data))
	}
	if usage.VendorCost != nil || usage.OutputImages != nil {
		task.Usage = usage
	}
}

// toBifrostKlingImageTask converts a Kling Image 4.0 task object. Its images are outputs[] of type
// image, a series' images in their order within the series.
func toBifrostKlingImageTask(source *KlingImageTask, ref klingImageTaskRef) *schemas.BifrostImageTaskResponse {
	task := newKlingImageTask(ref, klingVideoStatuses, source.Status, source.CreateTime)
	var links []string
	for i := range source.Outputs {
		if source.Outputs[i].Type == klingOutputImage && source.Outputs[i].URL != "" {
			links = append(links, source.Outputs[i].URL)
		}
	}
	finishKlingImageTask(task, ref, links, source.Message, source.UpdateTime, klingUnitsCharged(source.Billing))
	return task
}

// toBifrostKlingLegacyImageTask converts a legacy image task object. Its images are
// task_result.images[] and, for a series, task_result.series_images[], each in index order.
func toBifrostKlingLegacyImageTask(source *KlingLegacyImageTask, ref klingImageTaskRef) *schemas.BifrostImageTaskResponse {
	task := newKlingImageTask(ref, klingLegacyImageStatuses, source.TaskStatus, source.CreatedAt)
	var links []string
	if result := source.TaskResult; result != nil {
		for _, images := range [][]KlingLegacyResultImage{result.Images, result.SeriesImages} {
			ordered := slices.Clone(images)
			slices.SortStableFunc(ordered, func(a, b KlingLegacyResultImage) int { return a.Index - b.Index })
			for _, image := range ordered {
				if image.URL != "" {
					links = append(links, image.URL)
				}
			}
		}
	}
	finishKlingImageTask(task, ref, links, source.TaskStatusMsg, source.UpdatedAt, klingLegacyUnitsCharged(source.FinalUnitDeduction))
	return task
}

// klingLegacyUnitsCharged is a legacy task's final_unit_deduction as Units: nil when Kling
// reported none, or a value that is not a number.
func klingLegacyUnitsCharged(deduction string) *schemas.VendorCost {
	deduction = strings.TrimSpace(deduction)
	if deduction == "" {
		return nil
	}
	units, err := strconv.ParseFloat(deduction, 64)
	if err != nil || units < 0 {
		return nil
	}
	return &schemas.VendorCost{Amount: units, Unit: schemas.VendorCostUnitUnit}
}

// klingImageContentType is the content type a result link's file extension names, or "" when it
// names none Bifrost knows. Kling documents .jpg, .jpeg and .png.
func klingImageContentType(link string) string {
	if i := strings.IndexAny(link, "?#"); i >= 0 {
		link = link[:i]
	}
	switch strings.ToLower(path.Ext(link)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".webp":
		return "image/webp"
	}
	return ""
}
