package kling

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	providerUtils "github.com/capsohq/bifrost/core/providers/utils"
	schemas "github.com/capsohq/bifrost/core/schemas"
)

// klingLinkLifetime is how long Kling keeps a generated result: "Generated results are retained
// for 30 days" (task object, outputs[].url). expires_at is the completion time plus this.
const klingLinkLifetime = 30 * 24 * time.Hour

// klingVideoContentType is the type of a generated video. Kling documents no container choice.
const klingVideoContentType = "video/mp4"

// klingVideoGenerationFields are the unified video create fields this provider delivers (contract
// C4, C7). Core refuses any other unified field, and any task control field not listed here
// (expires_after_seconds, output_storage_uri), with caller_unsupported_parameter before a key is
// chosen. seed is exempt from core's check, so validateKlingVideoRequest refuses it.
var klingVideoGenerationFields = []string{
	"seconds", "resolution", "aspect_ratio", "audio", "last_frame", "reference_images",
	schemas.TaskControlFieldCallbackURL, schemas.TaskControlFieldClientReferenceID,
}

// The extra params that carry Kling inputs and settings the unified request has no field for.
// Each is converted by name, never merged into settings.
const (
	klingMiddleFramesExtra    = "middle_frames"    // list of images -> contents[{type: middle_frame}]
	klingReferenceVideosExtra = "reference_videos" // list of videos -> contents[{type: feature_video}]
	klingElementsExtra        = "elements"         // list of element ids -> contents[{type: element}]
	klingVoicesExtra          = "voices"           // list of voice ids -> contents[{type: voice}]
	klingDynamicRangeExtra    = "dynamic_range"    // "sdr" or "hdr" -> settings.dynamic_range
	klingOriginalAudioExtra   = "original_audio"   // true -> settings.audio "original"
)

// klingInputExtras are the extra params above.
var klingInputExtras = []string{
	klingMiddleFramesExtra, klingReferenceVideosExtra, klingElementsExtra, klingVoicesExtra,
	klingDynamicRangeExtra, klingOriginalAudioExtra,
}

// The values settings.dynamic_range takes.
const (
	klingDynamicRangeSDR = "sdr"
	klingDynamicRangeHDR = "hdr"
)

// klingAudioOriginal is settings.audio keeping the sound of the input video.
const klingAudioOriginal = "original"

// klingInputLimits is how many of each input a create path takes, from the model's reference page.
// A zero count, or false, is an input the path does not take.
type klingInputLimits struct {
	firstFrame          bool
	middleFrames        int
	lastFrame           bool
	lastFrameNeedsFirst bool // "last-frame-only video generation is not supported"
	referImages         int
	featureVideos       int
	baseVideo           bool
	elements            int
	voices              int
	images              int // frames and reference images together; 0: no limit beyond each kind's
	videos              int // feature and base videos together; 0: no limit beyond each kind's
	total               int // images, videos, elements and voices together; 0: no such limit
}

// klingRule refuses a combination the path's reference page rules out. settings holds the values
// the request asks for, or the path's documented default where it names none.
type klingRule func(inputs *klingInputs, settings klingSettings) *schemas.BifrostError

// klingEndpoint is one create path and what its settings and contents take, from the model's
// reference page. A nil list means the path has no such setting, so the unified field cannot be
// delivered.
type klingEndpoint struct {
	path              string
	promptInContents  bool            // the prompt is a contents item, not the top-level prompt
	durations         []int           // settings.duration
	resolutions       []string        // settings.resolution
	defaultResolution string          // what Kling renders when settings.resolution is not sent
	aspectRatios      []string        // settings.aspect_ratio
	audio             map[bool]string // unified audio true/false -> settings.audio; nil: no audio setting
	defaultAudio      bool            // whether Kling renders sound when settings.audio is not sent
	originalAudio     bool            // settings.audio takes "original"
	hdrResolutions    []string        // the resolutions settings.dynamic_range "hdr" is taken at; nil: no dynamic_range
	inputs            klingInputLimits
	rules             []klingRule
}

// klingModel is the create paths of one model. Kling 4.0 and 4.0 Flash have all three; the other
// models split text and image input across two paths, or take both on the omni path alone.
type klingModel struct {
	textToVideo  *klingEndpoint
	imageToVideo *klingEndpoint
	omni         *klingEndpoint
}

var (
	klingDurations3To30   = klingDurationRange(3, 30)
	klingDurations3To20   = klingDurationRange(3, 20)
	klingDurations3To15   = klingDurationRange(3, 15)
	klingDurations3To10   = klingDurationRange(3, 10)
	klingDurations5Or10   = []int{5, 10}
	klingResolutionsTo4K  = []string{"720p", "1080p", "4k"}
	klingResolutionsHD    = []string{"720p", "1080p"}
	klingResolutions720p  = []string{"720p"}
	klingHDRResolutions   = []string{"1080p", "4k"}
	klingAspectRatios     = []string{"16:9", "9:16", "1:1"}
	klingAspectRatios40   = []string{"21:9", "16:9", "9:16", "1:1", "4:3", "3:4"}
	klingAspectRatios40Ad = []string{"21:9", "16:9", "9:16", "1:1", "4:3", "3:4", "adaptive"}
	// audio "native" is sound generated with the video; "original" keeps the sound of an input
	// video, the only sound Kling O1 has. Kling 4.0's omni path has no silent output.
	klingAudioNativeOrOff   = map[bool]string{true: "native", false: "off"}
	klingAudioOriginalOrOff = map[bool]string{true: klingAudioOriginal, false: "off"}
	klingAudioNativeOnly    = map[bool]string{true: "native"}
)

func klingDurationRange(from, to int) []int {
	durations := make([]int, 0, to-from+1)
	for d := from; d <= to; d++ {
		durations = append(durations, d)
	}
	return durations
}

// klingModels are the models this provider serves, by the model name in Kling's paths (research
// §6.3; kling.ai/document-api/api/video/*, read 2026-11-30). A model that is not here is refused:
// its tiers are unknown, so an out-of-tier value could not be refused (contract C4 agreement
// three).
var klingModels = map[string]klingModel{
	"kling-4.0": {
		textToVideo: &klingEndpoint{
			path: "/text-to-video/kling-4.0", durations: klingDurations3To30, resolutions: klingResolutionsTo4K,
			defaultResolution: "1080p", aspectRatios: klingAspectRatios40, hdrResolutions: klingHDRResolutions,
		},
		imageToVideo: &klingEndpoint{
			path: "/image-to-video/kling-4.0", promptInContents: true, durations: klingDurations3To30,
			resolutions: klingResolutionsTo4K, defaultResolution: "1080p", hdrResolutions: klingHDRResolutions,
			inputs: klingInputLimits{firstFrame: true, middleFrames: 10, lastFrame: true, images: 10},
		},
		omni: &klingEndpoint{
			path: "/omni-video/kling-4.0", promptInContents: true, durations: klingDurations3To30,
			resolutions: klingResolutionsTo4K, defaultResolution: "1080p", aspectRatios: klingAspectRatios40Ad,
			audio: klingAudioNativeOnly, defaultAudio: true, originalAudio: true, hdrResolutions: klingHDRResolutions,
			inputs: klingInputLimits{
				firstFrame: true, middleFrames: 10, lastFrame: true, referImages: 10, featureVideos: 5, baseVideo: true,
				elements: 7, voices: 3, images: 10, videos: 5, total: 15,
			},
			rules: []klingRule{klingOriginalAudioNeedsAVideo, klingOriginalAudioTakesNoVoice},
		},
	},
	"kling-4.0-flash": {
		textToVideo: &klingEndpoint{
			path: "/text-to-video/kling-4.0-flash", durations: klingDurations3To20, resolutions: klingResolutions720p,
			defaultResolution: "720p", aspectRatios: klingAspectRatios40,
		},
		imageToVideo: &klingEndpoint{
			path: "/image-to-video/kling-4.0-flash", promptInContents: true, durations: klingDurations3To20,
			resolutions: klingResolutions720p, defaultResolution: "720p",
			inputs: klingInputLimits{firstFrame: true},
		},
		omni: &klingEndpoint{
			path: "/omni-video/kling-4.0-flash", promptInContents: true, durations: klingDurations3To20,
			resolutions: klingResolutions720p, defaultResolution: "720p", aspectRatios: klingAspectRatios40Ad,
			audio: klingAudioNativeOnly, defaultAudio: true, originalAudio: true,
			inputs: klingInputLimits{
				firstFrame: true, referImages: 10, featureVideos: 5, baseVideo: true, elements: 7,
				images: 10, videos: 5, total: 15,
			},
			rules: []klingRule{klingOriginalAudioNeedsAVideo},
		},
	},
	"kling-3.0-turbo": {
		textToVideo: &klingEndpoint{
			path: "/text-to-video/kling-3.0-turbo", durations: klingDurations3To15, resolutions: klingResolutionsHD,
			defaultResolution: "720p", aspectRatios: klingAspectRatios,
		},
		imageToVideo: &klingEndpoint{
			path: "/image-to-video/kling-3.0-turbo", promptInContents: true, durations: klingDurations3To15,
			resolutions: klingResolutionsHD, defaultResolution: "720p",
			inputs: klingInputLimits{firstFrame: true},
		},
	},
	"kling-3.0": {
		textToVideo: &klingEndpoint{
			path: "/text-to-video/kling-3.0", durations: klingDurations3To15, resolutions: klingResolutionsTo4K,
			defaultResolution: "720p", aspectRatios: klingAspectRatios, audio: klingAudioNativeOrOff,
		},
		imageToVideo: &klingEndpoint{
			path: "/image-to-video/kling-3.0", promptInContents: true, durations: klingDurations3To15,
			resolutions: klingResolutionsTo4K, defaultResolution: "720p", audio: klingAudioNativeOrOff,
			inputs: klingInputLimits{firstFrame: true, lastFrame: true, lastFrameNeedsFirst: true, elements: 3},
		},
	},
	"kling-3.0-omni": {
		omni: &klingEndpoint{
			path: "/omni-video/kling-3.0-omni", promptInContents: true, durations: klingDurations3To15,
			resolutions: klingResolutionsTo4K, defaultResolution: "720p", aspectRatios: klingAspectRatios,
			audio: klingAudioNativeOrOff, originalAudio: true,
			inputs: klingInputLimits{
				firstFrame: true, lastFrame: true, lastFrameNeedsFirst: true, referImages: 7, featureVideos: 1,
				baseVideo: true, elements: 7, videos: 1,
			},
			rules: []klingRule{
				klingReferencesWithinSevenOrFourWithAVideo, klingOmni30FramesTakeThreeElements,
				klingBaseVideoTakesNoFrames, klingOmni30BaseVideoTakesNoNativeAudio, klingOmni30FeatureVideoIsSilent,
			},
		},
	},
	"kling-o1": {
		omni: &klingEndpoint{
			path: "/omni-video/kling-o1", promptInContents: true, durations: klingDurations3To10,
			resolutions: klingResolutionsHD, defaultResolution: "720p", aspectRatios: klingAspectRatios,
			audio: klingAudioOriginalOrOff, originalAudio: true,
			inputs: klingInputLimits{
				firstFrame: true, lastFrame: true, lastFrameNeedsFirst: true, referImages: 7, featureVideos: 1,
				baseVideo: true, elements: 7, videos: 1,
			},
			rules: []klingRule{
				klingReferencesWithinSevenOrFourWithAVideo, klingBaseVideoTakesNoFrames, klingO1FeatureVideoTakesNoLastFrame,
				klingO1FirstAndLastFrameTakeNoReferences, klingO1FirstFrameAloneIs5Or10Seconds,
			},
		},
	},
	"kling-2.6": {
		textToVideo: &klingEndpoint{
			path: "/text-to-video/kling-2.6", durations: klingDurations5Or10, resolutions: klingResolutionsHD,
			defaultResolution: "720p", aspectRatios: klingAspectRatios, audio: klingAudioNativeOrOff,
			rules: []klingRule{klingNativeAudioIs1080p},
		},
		imageToVideo: &klingEndpoint{
			path: "/image-to-video/kling-2.6", promptInContents: true, durations: klingDurations5Or10,
			resolutions: klingResolutionsHD, defaultResolution: "720p", audio: klingAudioNativeOrOff,
			inputs: klingInputLimits{firstFrame: true, lastFrame: true, lastFrameNeedsFirst: true, voices: 2},
			rules: []klingRule{
				klingNativeAudioIs1080p, klingFirstAndLastFrameAre1080p, klingLastFrameIsSilent, klingVoicesNeedAudio,
			},
		},
	},
	"kling-2.5-turbo": {
		textToVideo: &klingEndpoint{
			path: "/text-to-video/kling-2.5-turbo", durations: klingDurations5Or10, resolutions: klingResolutionsHD,
			defaultResolution: "720p", aspectRatios: klingAspectRatios,
		},
		imageToVideo: &klingEndpoint{
			path: "/image-to-video/kling-2.5-turbo", promptInContents: true, durations: klingDurations5Or10,
			resolutions: klingResolutionsHD, defaultResolution: "720p",
			inputs: klingInputLimits{firstFrame: true, lastFrame: true, lastFrameNeedsFirst: true},
			rules:  []klingRule{klingFirstAndLastFrameAre1080p},
		},
	},
}

// KlingVideoModels lists the served models, sorted.
func KlingVideoModels() []string {
	names := make([]string, 0, len(klingModels))
	for name := range klingModels {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// klingInputs is what a create sends Kling besides its prompt and settings, read from the unified
// fields and the extra params above.
type klingInputs struct {
	firstFrame    string
	middleFrames  []string
	lastFrame     string
	referImages   []string
	featureVideos []string
	baseVideo     string
	elements      []string
	voices        []string
	dynamicRange  string
	originalAudio bool
}

func (in *klingInputs) hasFrames() bool {
	return in.firstFrame != "" || len(in.middleFrames) > 0 || in.lastFrame != ""
}

func (in *klingInputs) videoCount() int {
	n := len(in.featureVideos)
	if in.baseVideo != "" {
		n++
	}
	return n
}

func (in *klingInputs) imageCount() int {
	n := len(in.middleFrames) + len(in.referImages)
	if in.firstFrame != "" {
		n++
	}
	if in.lastFrame != "" {
		n++
	}
	return n
}

// klingSettings are the settings a rule judges: the request's value, or the path's documented
// default when the request names none.
type klingSettings struct {
	seconds    int // 0 when the request names none
	resolution string
	audio      bool
	original   bool // settings.audio is "original"
}

// klingEndpointFor picks the create path of a request and checks the request against it. A model
// with one path takes every request there. Kling 4.0 and 4.0 Flash take a request on the first of
// image-to-video (when it has a frame) or text-to-video (when it has none), then omni-video, that
// takes everything it asks for; omni-video takes the most, so a request none takes is answered
// with omni-video's refusal.
func klingEndpointFor(request *schemas.BifrostVideoGenerationRequest) (*klingEndpoint, *klingInputs, *schemas.BifrostError) {
	// The name is matched exactly, not folded: governance and pricing read request.Model as the
	// caller wrote it, so a spelling they do not know must not reach a model here.
	model, ok := klingModels[request.Model]
	if !ok {
		bifrostErr := providerUtils.NewBifrostBadRequestError(fmt.Sprintf(
			"kling: model %q is not served by this provider (served: %s)", request.Model, strings.Join(KlingVideoModels(), ", ")))
		bifrostErr.ExtraFields.ErrorType = schemas.ErrorTypeCallerModelUnknown
		return nil, nil, bifrostErr
	}
	inputs, bifrostErr := readKlingInputs(request)
	if bifrostErr != nil {
		return nil, nil, bifrostErr
	}
	first := model.textToVideo
	if inputs.hasFrames() {
		first = model.imageToVideo
	}
	var refusal *schemas.BifrostError
	for _, endpoint := range []*klingEndpoint{first, model.omni} {
		if endpoint == nil {
			continue
		}
		if refusal = validateKlingVideoRequest(request, endpoint, inputs); refusal == nil {
			return endpoint, inputs, nil
		}
	}
	return nil, nil, refusal
}

// readKlingInputs reads the request's inputs. A unified field the HTTP handler could not type
// (its copy stays in the extra params) and an extra param of the wrong JSON type are refused.
func readKlingInputs(request *schemas.BifrostVideoGenerationRequest) (*klingInputs, *schemas.BifrostError) {
	inputs := &klingInputs{}
	if request.Input != nil {
		if request.Input.InputReference != nil {
			inputs.firstFrame = strings.TrimSpace(*request.Input.InputReference)
		}
		if request.Input.VideoURI != nil {
			inputs.baseVideo = strings.TrimSpace(*request.Input.VideoURI)
		}
	}
	params := request.Params
	if params == nil {
		return inputs, nil
	}
	inputs.lastFrame = strings.TrimSpace(string(params.LastFrame))
	for _, image := range params.ReferenceImages {
		if strings.TrimSpace(image) == "" {
			return nil, schemas.NewUnsupportedParameterError("reference_images", "kling: reference_images must not hold an empty entry")
		}
		inputs.referImages = append(inputs.referImages, strings.TrimSpace(image))
	}
	var bifrostErr *schemas.BifrostError
	for _, field := range []struct {
		name string
		into *[]string
	}{
		{klingMiddleFramesExtra, &inputs.middleFrames},
		{klingReferenceVideosExtra, &inputs.featureVideos},
		{klingElementsExtra, &inputs.elements},
		{klingVoicesExtra, &inputs.voices},
	} {
		if *field.into, bifrostErr = klingStringList(params.ExtraParams, field.name); bifrostErr != nil {
			return nil, bifrostErr
		}
	}
	if value, ok := params.ExtraParams[klingDynamicRangeExtra]; ok {
		dynamicRange, isString := value.(string)
		if !isString || (dynamicRange != klingDynamicRangeSDR && dynamicRange != klingDynamicRangeHDR) {
			return nil, schemas.NewUnsupportedParameterError(klingDynamicRangeExtra, `kling: dynamic_range must be "sdr" or "hdr"`)
		}
		inputs.dynamicRange = dynamicRange
	}
	if value, ok := params.ExtraParams[klingOriginalAudioExtra]; ok {
		original, isBool := value.(bool)
		if !isBool {
			return nil, schemas.NewUnsupportedParameterError(klingOriginalAudioExtra, "kling: original_audio must be true or false")
		}
		inputs.originalAudio = original
	}
	return inputs, nil
}

// klingStringList reads an extra param that holds a list of non-empty strings, or nil when it is
// not set.
func klingStringList(extra map[string]any, name string) ([]string, *schemas.BifrostError) {
	value, ok := extra[name]
	if !ok {
		return nil, nil
	}
	refusal := schemas.NewUnsupportedParameterError(name, fmt.Sprintf("kling: %s must be a list of non-empty strings", name))
	var items []any
	switch list := value.(type) {
	case []any:
		items = list
	case []string:
		items = make([]any, len(list))
		for i := range list {
			items[i] = list[i]
		}
	default:
		return nil, refusal
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		s, isString := item.(string)
		if !isString || strings.TrimSpace(s) == "" {
			return nil, refusal
		}
		out = append(out, strings.TrimSpace(s))
	}
	return out, nil
}

// klingSettingsKeys are the settings fields the converter writes from unified fields and named
// extra params. An extra field of the same name in another spelling would overwrite the converted
// value after governance and pricing read the request, so it is refused.
var klingSettingsKeys = []string{"duration", "resolution", "aspect_ratio", "audio", klingDynamicRangeExtra}

// klingBodyContainers are the fields of the create body the converter builds, and "model", which
// Kling takes in the path. An extra field named after one would land inside settings as a value
// Kling does not define there; an extra model is what a caller would send to reach a model its
// key does not allow, and is refused like every other provider refuses it. The other names a
// vendor may read the model under, and stream, are refused from the shared list
// (providerUtils.ExtraParamUnsettableField), because this converter places extra fields itself
// and so never passes through MergeExtraParamsIntoJSON, which applies that list elsewhere.
var klingBodyContainers = []string{"model", "prompt", "contents", "settings", "options"}

// klingWatermarkExtra is the extra field that asks for a watermarked result
// (options.watermark_info.enabled).
const klingWatermarkExtra = "watermark"

// validateKlingVideoRequest refuses, before any upstream call, every value this request carries
// that Kling cannot take as given on the chosen path, and every combination the path's page rules
// out (contract C4 agreement three): Bifrost never drops such a field, changes it or clamps it
// into range.
func validateKlingVideoRequest(request *schemas.BifrostVideoGenerationRequest, endpoint *klingEndpoint, inputs *klingInputs) *schemas.BifrostError {
	if bifrostErr := validateKlingInputs(endpoint, inputs); bifrostErr != nil {
		return bifrostErr
	}
	settings := klingSettings{resolution: endpoint.defaultResolution, audio: endpoint.defaultAudio, original: inputs.originalAudio}
	params := request.Params
	if params != nil {
		if params.Seed != nil {
			return schemas.NewUnsupportedParameterError("seed", "kling: the video API has no seed parameter")
		}
		if params.Seconds != nil && *params.Seconds != "" {
			duration, bifrostErr := klingDuration(*params.Seconds, endpoint)
			if bifrostErr != nil {
				return bifrostErr
			}
			settings.seconds = duration
		}
		if params.Resolution != "" {
			resolution, bifrostErr := klingResolution(string(params.Resolution), endpoint)
			if bifrostErr != nil {
				return bifrostErr
			}
			settings.resolution = resolution
		}
		if params.AspectRatio != "" {
			if endpoint.aspectRatios == nil {
				return schemas.NewUnsupportedParameterError("aspect_ratio", fmt.Sprintf(
					"kling: %s takes no aspect_ratio; the output follows the first frame", endpoint.path))
			}
			if !slices.Contains(endpoint.aspectRatios, string(params.AspectRatio)) {
				return schemas.NewUnsupportedParameterError("aspect_ratio", fmt.Sprintf(
					"kling: aspect_ratio %q is not one of %s for %s", params.AspectRatio, strings.Join(endpoint.aspectRatios, ", "), endpoint.path))
			}
		}
		if params.Audio != nil {
			if endpoint.audio == nil {
				return schemas.NewUnsupportedParameterError("audio", fmt.Sprintf("kling: %s has no audio setting", endpoint.path))
			}
			if _, ok := endpoint.audio[*params.Audio]; !ok {
				return schemas.NewUnsupportedParameterError("audio", fmt.Sprintf("kling: %s has no silent output; audio must be true", endpoint.path))
			}
			settings.audio = *params.Audio
		}
		if bifrostErr := validateKlingExtraParams(params); bifrostErr != nil {
			return bifrostErr
		}
	}
	if inputs.originalAudio {
		if !endpoint.originalAudio {
			return schemas.NewUnsupportedParameterError(klingOriginalAudioExtra, fmt.Sprintf(
				"kling: %s cannot keep the input video's sound", endpoint.path))
		}
		if params != nil && params.Audio != nil && !*params.Audio {
			return schemas.NewUnsupportedParameterError(klingOriginalAudioExtra, "kling: original_audio keeps sound, so audio must not be false")
		}
		settings.audio = true
	}
	if inputs.dynamicRange != "" {
		if endpoint.hdrResolutions == nil {
			return schemas.NewUnsupportedParameterError(klingDynamicRangeExtra, fmt.Sprintf("kling: %s takes no dynamic_range", endpoint.path))
		}
		if inputs.dynamicRange == klingDynamicRangeHDR && !slices.Contains(endpoint.hdrResolutions, settings.resolution) {
			return schemas.NewUnsupportedParameterError(klingDynamicRangeExtra, fmt.Sprintf(
				"kling: dynamic_range hdr needs resolution %s on %s; the resolution is %s",
				strings.Join(endpoint.hdrResolutions, " or "), endpoint.path, settings.resolution))
		}
	}
	for _, rule := range endpoint.rules {
		if bifrostErr := rule(inputs, settings); bifrostErr != nil {
			return bifrostErr
		}
	}
	return nil
}

// validateKlingInputs refuses an input the path does not take, and a count above the path's.
func validateKlingInputs(endpoint *klingEndpoint, inputs *klingInputs) *schemas.BifrostError {
	limits := endpoint.inputs
	for _, input := range []struct {
		param string
		count int
		limit int
	}{
		{"input_reference", klingCount(inputs.firstFrame), klingFlag(limits.firstFrame)},
		{klingMiddleFramesExtra, len(inputs.middleFrames), limits.middleFrames},
		{"last_frame", klingCount(inputs.lastFrame), klingFlag(limits.lastFrame)},
		{"reference_images", len(inputs.referImages), limits.referImages},
		{klingReferenceVideosExtra, len(inputs.featureVideos), limits.featureVideos},
		{"video_uri", klingCount(inputs.baseVideo), klingFlag(limits.baseVideo)},
		{klingElementsExtra, len(inputs.elements), limits.elements},
		{klingVoicesExtra, len(inputs.voices), limits.voices},
	} {
		switch {
		case input.count > 0 && input.limit == 0:
			return schemas.NewUnsupportedParameterError(input.param, fmt.Sprintf("kling: %s takes no %s", endpoint.path, input.param))
		case input.count > input.limit:
			return schemas.NewUnsupportedParameterError(input.param, fmt.Sprintf(
				"kling: %s takes at most %d %s; the request has %d", endpoint.path, input.limit, input.param, input.count))
		}
	}
	if limits.lastFrameNeedsFirst && inputs.lastFrame != "" && inputs.firstFrame == "" {
		return schemas.NewUnsupportedParameterError("last_frame",
			"kling: last_frame needs a first frame (input_reference); last-frame-only generation is not supported")
	}
	if limits.images > 0 && inputs.imageCount() > limits.images {
		param := "reference_images"
		if len(inputs.referImages) == 0 {
			param = klingMiddleFramesExtra
		}
		return schemas.NewUnsupportedParameterError(param, fmt.Sprintf(
			"kling: %s takes at most %d images (frames and reference images together); the request has %d",
			endpoint.path, limits.images, inputs.imageCount()))
	}
	if limits.videos > 0 && inputs.videoCount() > limits.videos {
		return schemas.NewUnsupportedParameterError(klingReferenceVideosExtra, fmt.Sprintf(
			"kling: %s takes at most %d videos (reference videos and video_uri together); the request has %d",
			endpoint.path, limits.videos, inputs.videoCount()))
	}
	if total := inputs.imageCount() + inputs.videoCount() + len(inputs.elements) + len(inputs.voices); limits.total > 0 && total > limits.total {
		return schemas.NewUnsupportedParameterError(klingElementsExtra, fmt.Sprintf(
			"kling: %s takes at most %d inputs (images, videos, elements and voices together); the request has %d",
			endpoint.path, limits.total, total))
	}
	return nil
}

func klingCount(value string) int {
	if value == "" {
		return 0
	}
	return 1
}

func klingFlag(taken bool) int {
	if taken {
		return 1
	}
	return 0
}

// The combination rules of the reference pages.

// klingOriginalAudioNeedsAVideo: "original: ... At least one base_video or feature_video must be
// provided" (Kling 4.0 and 4.0 Flash omni-video).
func klingOriginalAudioNeedsAVideo(inputs *klingInputs, _ klingSettings) *schemas.BifrostError {
	if inputs.originalAudio && inputs.videoCount() == 0 {
		return schemas.NewUnsupportedParameterError(klingOriginalAudioExtra,
			"kling: original_audio keeps the sound of an input video, so the request needs video_uri or reference_videos")
	}
	return nil
}

// klingOriginalAudioTakesNoVoice: "original: ... Voice references cannot be included in the same
// request" (Kling 4.0 omni-video).
func klingOriginalAudioTakesNoVoice(inputs *klingInputs, _ klingSettings) *schemas.BifrostError {
	if inputs.originalAudio && len(inputs.voices) > 0 {
		return schemas.NewUnsupportedParameterError(klingVoicesExtra, "kling: voices cannot be sent with original_audio")
	}
	return nil
}

// klingReferencesWithinSevenOrFourWithAVideo: reference images and elements together are at most
// 7, and at most 4 with a reference video (Kling 3.0 Omni and O1 omni-video).
func klingReferencesWithinSevenOrFourWithAVideo(inputs *klingInputs, _ klingSettings) *schemas.BifrostError {
	limit := 7
	if inputs.videoCount() > 0 {
		limit = 4
	}
	if n := len(inputs.referImages) + len(inputs.elements); n > limit {
		return schemas.NewUnsupportedParameterError("reference_images", fmt.Sprintf(
			"kling: reference_images and elements together are at most %d here; the request has %d", limit, n))
	}
	return nil
}

// klingOmni30FramesTakeThreeElements: "When using the first frame or first and last frames to
// generate video, a maximum of 3 element are supported" (Kling 3.0 Omni).
func klingOmni30FramesTakeThreeElements(inputs *klingInputs, _ klingSettings) *schemas.BifrostError {
	if inputs.firstFrame != "" && len(inputs.elements) > 3 {
		return schemas.NewUnsupportedParameterError(klingElementsExtra, fmt.Sprintf(
			"kling: with a first frame, elements are at most 3; the request has %d", len(inputs.elements)))
	}
	return nil
}

// klingBaseVideoTakesNoFrames: a video to be edited "does not support defining the first or last
// frame" (Kling 3.0 Omni and O1).
func klingBaseVideoTakesNoFrames(inputs *klingInputs, _ klingSettings) *schemas.BifrostError {
	if inputs.baseVideo != "" && (inputs.firstFrame != "" || inputs.lastFrame != "") {
		return schemas.NewUnsupportedParameterError("video_uri", "kling: a video to edit (video_uri) cannot be sent with a first or last frame")
	}
	return nil
}

// klingOmni30BaseVideoTakesNoNativeAudio: with a video to be edited "the audio parameter value
// cannot be native" (Kling 3.0 Omni).
func klingOmni30BaseVideoTakesNoNativeAudio(inputs *klingInputs, settings klingSettings) *schemas.BifrostError {
	if inputs.baseVideo != "" && settings.audio && !settings.original {
		return schemas.NewUnsupportedParameterError("audio", "kling: with a video to edit (video_uri) audio cannot be generated; send original_audio or audio false")
	}
	return nil
}

// klingOmni30FeatureVideoIsSilent: with a feature reference video "the audio parameter can only be
// off" (Kling 3.0 Omni).
func klingOmni30FeatureVideoIsSilent(inputs *klingInputs, settings klingSettings) *schemas.BifrostError {
	if len(inputs.featureVideos) > 0 && settings.audio {
		return schemas.NewUnsupportedParameterError("audio", "kling: with reference_videos the output is silent; audio must be false")
	}
	return nil
}

// klingO1FeatureVideoTakesNoLastFrame: with a feature reference video, O1 "only supports defining
// the first frame of the video, not the last frame".
func klingO1FeatureVideoTakesNoLastFrame(inputs *klingInputs, _ klingSettings) *schemas.BifrostError {
	if len(inputs.featureVideos) > 0 && inputs.lastFrame != "" {
		return schemas.NewUnsupportedParameterError("last_frame", "kling: last_frame cannot be sent with reference_videos")
	}
	return nil
}

// klingO1FirstAndLastFrameTakeNoReferences: "When using both the first and last frames, no
// additional reference images can be added", and "Using first+last frames: Elements are not
// supported" (O1).
func klingO1FirstAndLastFrameTakeNoReferences(inputs *klingInputs, _ klingSettings) *schemas.BifrostError {
	if inputs.firstFrame == "" || inputs.lastFrame == "" {
		return nil
	}
	if len(inputs.referImages) > 0 {
		return schemas.NewUnsupportedParameterError("reference_images", "kling: reference_images cannot be sent with a first and a last frame")
	}
	if len(inputs.elements) > 0 {
		return schemas.NewUnsupportedParameterError(klingElementsExtra, "kling: elements cannot be sent with a first and a last frame")
	}
	return nil
}

// klingO1FirstFrameAloneIs5Or10Seconds: "When using the first frame to generate a video without
// any other reference images or videos, only 5-second or 10-second videos can be generated" (O1).
func klingO1FirstFrameAloneIs5Or10Seconds(inputs *klingInputs, settings klingSettings) *schemas.BifrostError {
	if inputs.firstFrame == "" || len(inputs.referImages) > 0 || inputs.videoCount() > 0 || settings.seconds == 0 {
		return nil
	}
	if settings.seconds != 5 && settings.seconds != 10 {
		return schemas.NewUnsupportedParameterError("seconds", fmt.Sprintf(
			"kling: from a first frame alone, seconds is 5 or 10; the request asks for %d", settings.seconds))
	}
	return nil
}

// klingNativeAudioIs1080p: "When generating videos with native audio, only 1080p resolution is
// supported" (Kling 2.6).
func klingNativeAudioIs1080p(_ *klingInputs, settings klingSettings) *schemas.BifrostError {
	if settings.audio && settings.resolution != "1080p" {
		return schemas.NewUnsupportedParameterError("resolution", fmt.Sprintf(
			"kling: audio needs resolution 1080p; the resolution is %s", settings.resolution))
	}
	return nil
}

// klingFirstAndLastFrameAre1080p: "When generating videos using the first and last frames, only
// 1080p resolution is supported" (Kling 2.6 and 2.5 Turbo).
func klingFirstAndLastFrameAre1080p(inputs *klingInputs, settings klingSettings) *schemas.BifrostError {
	if inputs.firstFrame != "" && inputs.lastFrame != "" && settings.resolution != "1080p" {
		return schemas.NewUnsupportedParameterError("resolution", fmt.Sprintf(
			"kling: a first and a last frame need resolution 1080p; the resolution is %s", settings.resolution))
	}
	return nil
}

// klingLastFrameIsSilent: "Audio generation (audio = native) is not supported when a last
// frame (last_frame) is provided" (Kling 2.6).
func klingLastFrameIsSilent(inputs *klingInputs, settings klingSettings) *schemas.BifrostError {
	if inputs.lastFrame != "" && settings.audio {
		return schemas.NewUnsupportedParameterError("audio", "kling: audio cannot be generated with a last frame")
	}
	return nil
}

// klingVoicesNeedAudio: "When specifying a voice, the sound parameter audio cannot be off", and
// audio is off by default (Kling 2.6).
func klingVoicesNeedAudio(inputs *klingInputs, settings klingSettings) *schemas.BifrostError {
	if len(inputs.voices) > 0 && !settings.audio {
		return schemas.NewUnsupportedParameterError(klingVoicesExtra, "kling: voices need audio true")
	}
	return nil
}

// klingDuration converts the unified seconds to settings.duration. Kling takes whole seconds from
// a fixed list per path; anything else is refused, never rounded.
func klingDuration(seconds string, endpoint *klingEndpoint) (int, *schemas.BifrostError) {
	duration, err := strconv.Atoi(strings.TrimSpace(seconds))
	if err != nil || !slices.Contains(endpoint.durations, duration) {
		return 0, schemas.NewUnsupportedParameterError("seconds", fmt.Sprintf(
			"kling: seconds %q is not one of %s for %s", seconds, klingDurationList(endpoint.durations), endpoint.path))
	}
	return duration, nil
}

// klingDurationList names a duration list: "5, 10", or "3 to 30" for a run of whole seconds.
func klingDurationList(durations []int) string {
	if len(durations) > 2 && durations[len(durations)-1]-durations[0] == len(durations)-1 {
		return fmt.Sprintf("%d to %d", durations[0], durations[len(durations)-1])
	}
	allowed := make([]string, len(durations))
	for i, d := range durations {
		allowed[i] = strconv.Itoa(d)
	}
	return strings.Join(allowed, ", ")
}

// klingResolution converts the unified resolution tier to settings.resolution, in Kling's
// spelling ("4K" is sent as "4k"). A tier the path does not offer is refused.
func klingResolution(resolution string, endpoint *klingEndpoint) (string, *schemas.BifrostError) {
	tier := strings.ToLower(strings.TrimSpace(resolution))
	if !slices.Contains(endpoint.resolutions, tier) {
		return "", schemas.NewUnsupportedParameterError("resolution", fmt.Sprintf(
			"kling: resolution %q is not one of %s for %s", resolution, strings.Join(endpoint.resolutions, ", "), endpoint.path))
	}
	return tier, nil
}

// validateKlingExtraParams refuses the extra fields the converter cannot place. The handlers keep
// a copy of each unified field under its own name in the extra params (see
// schemas.UnifiedVideoGenerationFields); that copy is skipped when the typed field is set, and
// refused when it is not, which means the caller sent a value of another JSON type. The named
// Kling extras (klingInputExtras) were read and checked by readKlingInputs.
func validateKlingExtraParams(params *schemas.VideoGenerationParameters) *schemas.BifrostError {
	for name, value := range params.ExtraParams {
		lower := strings.ToLower(name)
		switch {
		case slices.Contains(schemas.UnifiedVideoGenerationFields, name):
			if klingUnifiedFieldIsSet(params, name) {
				continue
			}
			if name == "reference_images" {
				return schemas.NewUnsupportedParameterError(name, "kling: reference_images must be a list of strings")
			}
			return schemas.NewUnsupportedParameterError(name, fmt.Sprintf("kling: %s must be a string", name))
		case slices.Contains(klingInputExtras, name):
		case lower == klingWatermarkExtra:
			if _, ok := value.(bool); !ok {
				return schemas.NewUnsupportedParameterError(name, "kling: watermark must be true or false")
			}
		case providerUtils.ExtraParamUnsettableField(name) != "":
			return newKlingExtraParamError(name, fmt.Sprintf(
				"kling: extra params cannot set %q: %s is decided by the gateway from the request, never by an extra param",
				name, providerUtils.ExtraParamUnsettableField(name)))
		case providerUtils.ExtraParamNamesField(name, klingSettingsKeys...):
			return newKlingExtraParamError(name, fmt.Sprintf(
				"kling: extra params cannot set %q; use the request's own seconds, resolution, aspect_ratio or audio field, or dynamic_range", name))
		case providerUtils.ExtraParamNamesField(name, klingBodyContainers...):
			return newKlingExtraParamError(name, fmt.Sprintf(
				"kling: extra params cannot set %q; extra fields are merged into settings", name))
		}
	}
	return nil
}

// klingUnifiedFieldIsSet reports whether the typed unified field of that JSON name is set.
func klingUnifiedFieldIsSet(params *schemas.VideoGenerationParameters, name string) bool {
	switch name {
	case "aspect_ratio":
		return params.AspectRatio != ""
	case "resolution":
		return params.Resolution != ""
	case "last_frame":
		return params.LastFrame != ""
	case "reference_images":
		return len(params.ReferenceImages) > 0
	default:
		return false
	}
}

// newKlingExtraParamError is a 400 for an extra field the converter owns.
func newKlingExtraParamError(name, message string) *schemas.BifrostError {
	bifrostErr := providerUtils.NewBifrostBadRequestError(message)
	bifrostErr.Error.Param = name
	bifrostErr.ExtraFields.ErrorType = schemas.ErrorTypeCallerInvalidRequest
	return bifrostErr
}

// klingImageInput returns an input image in the form Kling takes: a URL unchanged, or the Base64
// payload of a data URL. Kling's image fields take "URL or Base64", the bare payload, so the
// data: prefix is removed (contract C4 agreement four).
func klingImageInput(image string) string {
	image = strings.TrimSpace(image)
	if !strings.HasPrefix(strings.ToLower(image), "data:") {
		return image
	}
	if _, payload, ok := strings.Cut(image, ";base64,"); ok {
		return payload
	}
	return image
}

// ToKlingVideoGenerationRequest converts a unified video create request to the body of the Kling
// create path its model and inputs select. A request Kling cannot take as given is refused with
// the same error VideoGeneration answers.
//
//	prompt                 -> prompt (text-to-video) or contents[{type: prompt}]
//	input_reference        -> contents[{type: first_frame}]
//	extra "middle_frames"  -> contents[{type: middle_frame, id: middle_<n>}]
//	reference_images       -> contents[{type: refer_image, id: image_<n>}]
//	last_frame             -> contents[{type: last_frame}]
//	extra "reference_videos" -> contents[{type: feature_video, id: video_<n>}]
//	video_uri              -> contents[{type: base_video, id: base_video}]
//	extra "elements"       -> contents[{type: element, element_id, id: element_<n>}]
//	extra "voices"         -> contents[{type: voice, voice_id, id: voice_<n>}]
//	seconds                -> settings.duration
//	resolution             -> settings.resolution
//	aspect_ratio           -> settings.aspect_ratio
//	audio                  -> settings.audio ("native" or "original" by model, or "off")
//	extra "original_audio" -> settings.audio "original"
//	extra "dynamic_range"  -> settings.dynamic_range
//	callback_url           -> options.callback_url
//	client_reference_id    -> options.external_task_id
//	extra "watermark"      -> options.watermark_info.enabled
//	other extra fields     -> settings.<name>
//
// Each <n> counts from 1 in the order the caller listed the inputs, so a prompt names them as
// @image_1, @video_1, @element_1 and @voice_1. negative_prompt has no Kling field (the prompt
// itself carries negative descriptions) and is not sent; contract C4 exempts it from the refusal
// rule.
func ToKlingVideoGenerationRequest(request *schemas.BifrostVideoGenerationRequest) (*KlingVideoRequest, error) {
	if request == nil {
		return nil, providerUtils.InvalidRequestErrorf("prompt is required")
	}
	endpoint, inputs, bifrostErr := klingEndpointFor(request)
	if bifrostErr != nil {
		return nil, providerUtils.InvalidRequestErrorf("%s", bifrostErr.Error.Message)
	}
	return toKlingVideoRequest(request, endpoint, inputs)
}

// toKlingVideoRequest builds the body for a request that klingEndpointFor checked against
// endpoint: it sends every value as given.
func toKlingVideoRequest(request *schemas.BifrostVideoGenerationRequest, endpoint *klingEndpoint, inputs *klingInputs) (*KlingVideoRequest, error) {
	if request == nil || request.Input == nil {
		return nil, providerUtils.InvalidRequestErrorf("prompt is required")
	}
	prompt := request.Input.Prompt
	body := &KlingVideoRequest{}
	if endpoint.promptInContents {
		if strings.TrimSpace(prompt) != "" {
			body.Contents = append(body.Contents, KlingContent{Type: klingContentPrompt, Text: prompt})
		}
		body.Contents = appendKlingContents(body.Contents, inputs)
		if len(body.Contents) == 0 {
			return nil, providerUtils.InvalidRequestErrorf("prompt or input_reference is required")
		}
	} else {
		if strings.TrimSpace(prompt) == "" {
			return nil, providerUtils.InvalidRequestErrorf("prompt is required")
		}
		body.Prompt = prompt
	}

	params := request.Params
	if params == nil {
		return body, nil
	}
	settings := make(map[string]interface{}, 5+len(params.ExtraParams))
	options := &KlingOptions{CallbackURL: params.CallbackURL, ExternalTaskID: params.ClientReferenceID}
	for name, value := range params.ExtraParams {
		switch {
		case slices.Contains(schemas.UnifiedVideoGenerationFields, name), slices.Contains(klingInputExtras, name):
			// The handlers' copy of a unified field, or a Kling input read into inputs; the typed
			// field and inputs are what is sent.
		case strings.ToLower(name) == klingWatermarkExtra:
			if enabled, ok := value.(bool); ok {
				options.WatermarkInfo = &KlingWatermarkInfo{Enabled: enabled}
			}
		default:
			settings[name] = value
		}
	}
	if params.Seconds != nil && *params.Seconds != "" {
		duration, bifrostErr := klingDuration(*params.Seconds, endpoint)
		if bifrostErr != nil {
			return nil, providerUtils.InvalidRequestErrorf("%s", bifrostErr.Error.Message)
		}
		settings["duration"] = duration
	}
	if params.Resolution != "" {
		resolution, bifrostErr := klingResolution(string(params.Resolution), endpoint)
		if bifrostErr != nil {
			return nil, providerUtils.InvalidRequestErrorf("%s", bifrostErr.Error.Message)
		}
		settings["resolution"] = resolution
	}
	if params.AspectRatio != "" {
		settings["aspect_ratio"] = string(params.AspectRatio)
	}
	if params.Audio != nil && endpoint.audio != nil {
		settings["audio"] = endpoint.audio[*params.Audio]
	}
	if inputs.originalAudio {
		settings["audio"] = klingAudioOriginal
	}
	if inputs.dynamicRange != "" {
		settings["dynamic_range"] = inputs.dynamicRange
	}
	if len(settings) > 0 {
		body.Settings = settings
	}
	if options.CallbackURL != nil || options.ExternalTaskID != nil || options.WatermarkInfo != nil {
		body.Options = options
	}
	return body, nil
}

// appendKlingContents appends the request's inputs as contents items. The first frame comes first
// and the last frame after the other images, as Kling 4.0 asks ("ensure that first_frame is the
// first image and last_frame is the last image in contents").
func appendKlingContents(contents []KlingContent, inputs *klingInputs) []KlingContent {
	if inputs.firstFrame != "" {
		contents = append(contents, KlingContent{Type: klingContentFirstFrame, URL: klingImageInput(inputs.firstFrame)})
	}
	for i, frame := range inputs.middleFrames {
		contents = append(contents, KlingContent{Type: klingContentMiddleFrame, URL: klingImageInput(frame), ID: klingContentID("middle", i)})
	}
	for i, image := range inputs.referImages {
		contents = append(contents, KlingContent{Type: klingContentReferImage, URL: klingImageInput(image), ID: klingContentID("image", i)})
	}
	if inputs.lastFrame != "" {
		contents = append(contents, KlingContent{Type: klingContentLastFrame, URL: klingImageInput(inputs.lastFrame)})
	}
	for i, video := range inputs.featureVideos {
		contents = append(contents, KlingContent{Type: klingContentFeatureVideo, URL: video, ID: klingContentID("video", i)})
	}
	if inputs.baseVideo != "" {
		contents = append(contents, KlingContent{Type: klingContentBaseVideo, URL: inputs.baseVideo, ID: klingContentBaseVideo})
	}
	for i, element := range inputs.elements {
		contents = append(contents, KlingContent{Type: klingContentElement, ElementID: element, ID: klingContentID("element", i)})
	}
	for i, voice := range inputs.voices {
		contents = append(contents, KlingContent{Type: klingContentVoice, VoiceID: voice, ID: klingContentID("voice", i)})
	}
	return contents
}

// klingContentID is the id a prompt names the i-th input of a kind by: image_1, video_2.
func klingContentID(kind string, i int) string {
	return kind + "_" + strconv.Itoa(i+1)
}

// klingVideoStatuses maps Kling's task status strings to the task object's status, one to one
// (contract C7). Kling has no cancelled or expired state.
var klingVideoStatuses = providerUtils.VideoStatusTable{
	"submitted":  schemas.VideoStatusQueued,
	"processing": schemas.VideoStatusInProgress,
	"succeeded":  schemas.VideoStatusCompleted,
	"failed":     schemas.VideoStatusFailed,
}

// klingRiskControlMarkers are the phrases of a failed task's message that mark a content block.
// Kling's task object has no failure code: its reference says only that message shows the reason
// "such as triggering the content risk control of the platform", and the error code table calls
// the same event the "content security policy". The exact strings Kling writes are not
// documented, so the match is on those two documented phrases and their Chinese forms.
var klingRiskControlMarkers = []string{"risk control", "content security", "风控", "内容安全"}

// klingIsRiskControlFailure reports whether a failed task's message says the platform's content
// risk control blocked it.
func klingIsRiskControlFailure(message string) bool {
	lower := strings.ToLower(message)
	for _, marker := range klingRiskControlMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// klingMillisToSeconds converts Kling's Unix milliseconds to Unix seconds.
func klingMillisToSeconds(millis int64) int64 {
	return millis / 1000
}

// ToBifrostVideoGenerationResponse converts Kling's task object to the unified task object. The
// create response, both queries and the list share it.
//
// Usage holds only what Kling reported: usage.output_seconds is the sum of outputs[].duration of
// the generated videos, the length delivered; usage.vendor_cost is the Units of the billing[]
// records charged to a resource package (charge_type "unit"), unit "unit". A balance deduction
// (charge_type "cash") is money, not Units, and stays in the raw response. Kling 4.0 and 4.0
// Flash also report the durations they bill by: usage.input_duration, the input video seconds,
// becomes usage.input_seconds, and usage.output_duration, the output seconds billed, becomes
// usage.output_billed_seconds. Nothing is filled from the request.
func ToBifrostVideoGenerationResponse(task *KlingTask) (*schemas.BifrostVideoGenerationResponse, *schemas.BifrostError) {
	if task == nil {
		return nil, providerUtils.NewBifrostOperationError("kling task is nil", nil)
	}
	resp := &schemas.BifrostVideoGenerationResponse{
		ID:     task.ID,
		Object: "video",
	}
	if task.CreateTime > 0 {
		resp.CreatedAt = klingMillisToSeconds(task.CreateTime)
	}
	klingVideoStatuses.Apply(resp, task.Status)

	switch resp.Status {
	case schemas.VideoStatusCompleted:
		if task.UpdateTime > 0 {
			resp.CompletedAt = schemas.Ptr(klingMillisToSeconds(task.UpdateTime))
		}
	case schemas.VideoStatusFailed:
		// Kling's task object carries a failure message and no failure code.
		resp.Error = &schemas.VideoCreateError{Message: task.Message}
		if klingIsRiskControlFailure(task.Message) {
			resp.ContentFilter = &schemas.ContentFilterInfo{FilteredCount: 1, Reasons: []string{task.Message}}
		}
	}

	var outputSeconds float64
	var reportedSeconds bool
	for i := range task.Outputs {
		output := &task.Outputs[i]
		if output.Type != klingOutputVideo || output.URL == "" {
			continue
		}
		resp.Videos = append(resp.Videos, schemas.VideoOutput{
			ID:          output.ID,
			Type:        schemas.VideoOutputTypeURL,
			URL:         schemas.Ptr(output.URL),
			ContentType: klingVideoContentType,
		})
		if seconds, ok := klingSeconds(output.Duration); ok {
			outputSeconds += seconds
			reportedSeconds = true
			if resp.Seconds == nil {
				resp.Seconds = schemas.Ptr(strings.TrimSpace(output.Duration))
			}
		}
	}
	providerUtils.SetVideoExpiresAt(resp, nil, klingLinkLifetime)

	usage := &schemas.VideoUsage{}
	if reportedSeconds {
		usage.OutputSeconds = schemas.Ptr(outputSeconds)
	}
	if task.Usage != nil {
		if seconds, ok := klingSeconds(task.Usage.InputDuration); ok {
			usage.InputSeconds = schemas.Ptr(seconds)
		}
		if seconds, ok := klingSeconds(task.Usage.OutputDuration); ok {
			usage.OutputBilledSeconds = schemas.Ptr(seconds)
		}
	}
	usage.VendorCost = klingUnitsCharged(task.Billing)
	if usage.OutputSeconds != nil || usage.InputSeconds != nil || usage.OutputBilledSeconds != nil || usage.VendorCost != nil {
		resp.Usage = usage
	}
	return resp, nil
}

// klingSeconds reads one of Kling's durations, a decimal string of seconds. A missing, zero or
// unreadable duration is not reported.
func klingSeconds(duration string) (float64, bool) {
	seconds, err := strconv.ParseFloat(strings.TrimSpace(duration), 64)
	if err != nil || seconds <= 0 {
		return 0, false
	}
	return seconds, true
}

// klingUnitsCharged sums the Units of the billing records charged to a resource package. It is
// nil when Kling reported no such record, and nil when any of them has an amount that is not a
// number: a partial sum would under-report the bill.
func klingUnitsCharged(billing []KlingBilling) *schemas.VendorCost {
	var units float64
	var charged bool
	for i := range billing {
		if billing[i].ChargeType != klingChargeTypeUnit {
			continue
		}
		amount, err := strconv.ParseFloat(strings.TrimSpace(billing[i].Amount), 64)
		if err != nil {
			return nil
		}
		units += amount
		charged = true
	}
	if !charged {
		return nil
	}
	return &schemas.VendorCost{Amount: units, Unit: schemas.VendorCostUnitUnit}
}

// ToBifrostVideoObject converts a listed Kling task to a video list entry.
func ToBifrostVideoObject(task *KlingTask, providerName schemas.ModelProvider) schemas.VideoObject {
	obj := schemas.VideoObject{
		ID:     providerUtils.AddVideoIDProviderSuffix(task.ID, providerName),
		Object: "video",
	}
	resp, bifrostErr := ToBifrostVideoGenerationResponse(task)
	if bifrostErr != nil || resp == nil {
		return obj
	}
	obj.Status = resp.Status
	obj.CreatedAt = resp.CreatedAt
	obj.CompletedAt = resp.CompletedAt
	obj.ExpiresAt = resp.ExpiresAt
	obj.Seconds = resp.Seconds
	obj.Error = resp.Error
	return obj
}
