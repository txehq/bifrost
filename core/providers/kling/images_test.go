package kling_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/capsohq/bifrost/core/providers/kling"
	"github.com/capsohq/bifrost/core/schemas"
	"github.com/tidwall/gjson"
)

// Response bodies follow the examples of Kling's image API references (kling.ai/document-api,
// api/image/4-0, api/image/3-0-omni, api/image/o1 and api/image/2-1, "Create Task" and "Query
// Task", read 2026-11-30), with the placeholder strings filled in.
const (
	klingImageTaskID = "893605946402811990"

	image40CreateBody = `{"code":0,"message":"SUCCEED","request_id":"req-img-create",` +
		`"data":{"id":"` + klingImageTaskID + `","status":"submitted","create_time":1790000000000,"update_time":1790000000000,"external_id":"` + klingReferenceID + `"}}`
	image40SeriesTask = `{"id":"` + klingImageTaskID + `","status":"succeeded","message":"","create_time":1790000000000,"update_time":1790000012000,` +
		`"external_id":"` + klingReferenceID + `","outputs":[` +
		`{"type":"image","url":"https://cdn.klingai.test/out/1.png","watermark_url":"","group_id":"g1"},` +
		`{"type":"image","url":"https://cdn.klingai.test/out/2.png","watermark_url":"","group_id":"g1"},` +
		`{"type":"image","url":"https://cdn.klingai.test/out/3.png","watermark_url":"","group_id":"g1"}],` +
		`"billing":[{"charge_type":"unit","amount":"72.8","package_type":"image"}]}`
	image40QueryBody   = `{"code":0,"message":"SUCCEED","request_id":"req-img-query","data":[` + image40SeriesTask + `]}`
	image40BlockedBody = `{"code":0,"message":"SUCCEED","request_id":"req-img-blocked","data":[{"id":"` + klingImageTaskID + `","status":"failed",` +
		`"message":"The task failed because it triggered the content risk control of the platform","create_time":1790000000000,"update_time":1790000005000,"outputs":[],"billing":[]}]}`

	legacyCreateBody = `{"code":0,"message":"string","request_id":"req-legacy-create","data":{"task_id":"` + klingImageTaskID + `",` +
		`"task_status":"submitted","task_info":{"external_task_id":"` + klingReferenceID + `"},"created_at":1722769557708,"updated_at":1722769557708}}`
	legacyDoneBody = `{"code":0,"message":"string","request_id":"req-legacy-query","data":{"task_id":"` + klingImageTaskID + `",` +
		`"task_status":"succeed","task_status_msg":"","final_unit_deduction":"16","final_balance_deduction":{"quota":"","list_price":""},` +
		`"watermark_info":{"enabled":false},"task_info":{"external_task_id":"` + klingReferenceID + `"},"created_at":1722769557708,"updated_at":1722769599000,` +
		`"task_result":{"images":[{"index":1,"url":"https://cdn.klingai.test/legacy/b.jpg","watermark_url":""},` +
		`{"index":0,"url":"https://cdn.klingai.test/legacy/a.jpg","watermark_url":""}]}}}`
	legacySeriesBody = `{"code":0,"message":"string","request_id":"req-legacy-series","data":{"task_id":"` + klingImageTaskID + `",` +
		`"task_status":"succeed","task_status_msg":"","final_unit_deduction":"32","created_at":1722769557708,"updated_at":1722769599000,` +
		`"task_result":{"result_type":"series","images":[],"series_images":[{"index":1,"url":"https://cdn.klingai.test/series/2.png"},` +
		`{"index":0,"url":"https://cdn.klingai.test/series/1.png"}]}}}`
	legacyProcessingBody = `{"code":0,"message":"string","request_id":"req-legacy-running","data":{"task_id":"` + klingImageTaskID + `",` +
		`"task_status":"processing","task_status_msg":"","created_at":1722769557708,"updated_at":1722769560000}}`
)

func imageTaskRequest(model string, params *schemas.ImageGenerationParameters) *schemas.BifrostImageGenerationRequest {
	control := tokunControl()
	return &schemas.BifrostImageGenerationRequest{
		Provider: schemas.Kling, Model: model,
		Input:       &schemas.ImageGenerationInput{Prompt: "a red fox in the snow, @image_1 as the style"},
		Params:      params,
		TaskControl: &control,
	}
}

func TestKlingImageTaskAcceptsEveryCallerName(t *testing.T) {
	// Research §6.3: the caller names Tokun's catalog sends as upstream_model, and Image 4.0's
	// long image (TXE-9319).
	want := []string{"kling-image-4.0", "kling-image-4.0-long", "kling-image-o1", "kling-image-v2-1", "kling-image-v3", "kling-image-v3-omni"}
	if got := kling.KlingImageModelNames(); !slices.Equal(got, want) {
		t.Fatalf("served image models = %v, want %v", got, want)
	}
	routes := map[string]struct{ path, modelName, body string }{
		"kling-image-4.0":      {"/image-generation/kling-4.0", "", image40CreateBody},
		"kling-image-4.0-long": {"/long-image-generation/kling-4.0", "", image40CreateBody},
		"kling-image-v3":       {"/v1/images/generations", "kling-v3", legacyCreateBody},
		"kling-image-v2-1":     {"/v1/images/generations", "kling-v2-1", legacyCreateBody},
		"kling-image-o1":       {"/v1/images/omni-image", "kling-image-o1", legacyCreateBody},
		"kling-image-v3-omni":  {"/v1/images/omni-image", "kling-v3-omni", legacyCreateBody},
	}
	for _, model := range want {
		t.Run(model, func(t *testing.T) {
			route := routes[model]
			provider, captured := newMockKling(t, nil, http.StatusOK, route.body)
			task, bifrostErr := provider.ImageGenerationTask(testContext(t), testKey(), imageTaskRequest(model, nil))
			if bifrostErr != nil {
				t.Fatalf("ImageGenerationTask: %+v", bifrostErr.Error)
			}
			req := onlyRequest(t, captured)
			if req.method != http.MethodPost || req.path != route.path {
				t.Fatalf("upstream = %s %s, want POST %s", req.method, req.path, route.path)
			}
			if req.auth != "Bearer test-key" {
				t.Fatalf("Authorization = %q, want the key as a Bearer token", req.auth)
			}
			if got := gjsonString(req.body, "model_name"); got != route.modelName {
				t.Fatalf("model_name = %q, want %q", got, route.modelName)
			}
			if task.Object != schemas.ImageTaskObject || task.Status != schemas.VideoStatusQueued || task.Model != model {
				t.Fatalf("task = %+v, want a queued image.task of %s", task, model)
			}
			wantID := klingImageTaskID + "%7C" + model + "%7C1:kling"
			if task.ID != wantID {
				t.Fatalf("task id = %q, want %q", task.ID, wantID)
			}
		})
	}

	t.Run("an unknown name is caller_model_unknown with no upstream call", func(t *testing.T) {
		provider, captured := newMockKling(t, nil, http.StatusOK, image40CreateBody)
		_, bifrostErr := provider.ImageGenerationTask(testContext(t), testKey(), imageTaskRequest("kling-4.0", nil))
		assertRefusal(t, bifrostErr, schemas.ErrorTypeCallerModelUnknown, "model")
		if n := len(captured()); n != 0 {
			t.Fatalf("upstream calls = %d, want 0", n)
		}
	})
}

func TestKlingImage40CreateBody(t *testing.T) {
	cases := []struct {
		name   string
		params *schemas.ImageGenerationParameters
		want   string
	}{
		{
			name: "single images at 8K with references and elements",
			params: &schemas.ImageGenerationParameters{
				N: schemas.Ptr(3), Resolution: "8K", AspectRatio: schemas.Ptr("21:9"), ResponseFormat: schemas.Ptr("url"),
				InputImages: []string{"https://example.test/dog.png", "data:image/png;base64,iVBORw0KGgo="},
				ExtraParams: map[string]any{"resolution": "8K", "element_ids": []any{"el-1"}, "watermark": true},
			},
			want: `{"contents":[{"type":"prompt","text":"a red fox in the snow, @image_1 as the style"},` +
				`{"type":"refer_image","url":"https://example.test/dog.png","id":"image_1"},` +
				`{"type":"refer_image","url":"iVBORw0KGgo=","id":"image_2"},` +
				`{"type":"element","element_id":"el-1","id":"element_1"}],` +
				`"settings":{"n":3,"resolution":"8k","aspect_ratio":"21:9"},` +
				`"options":{"callback_url":"https://hooks.tokun.sh/v/` + klingReferenceID + `","external_task_id":"` + klingReferenceID + `","watermark_info":{"enabled":true}}}`,
		},
		{
			name:   "series_amount alone asks for a series of ten",
			params: &schemas.ImageGenerationParameters{Resolution: "4K", ExtraParams: map[string]any{"resolution": "4K", "series_amount": float64(10)}},
			want: `{"contents":[{"type":"prompt","text":"a red fox in the snow, @image_1 as the style"}],` +
				`"settings":{"result_type":"series","series_amount":10,"resolution":"4k"},` +
				`"options":{"callback_url":"https://hooks.tokun.sh/v/` + klingReferenceID + `","external_task_id":"` + klingReferenceID + `"}}`,
		},
		{
			name:   "a series Kling sizes itself, with aspect ratio auto",
			params: &schemas.ImageGenerationParameters{AspectRatio: schemas.Ptr("auto"), ExtraParams: map[string]any{"result_type": "series", "series_amount": "auto"}},
			want: `{"contents":[{"type":"prompt","text":"a red fox in the snow, @image_1 as the style"}],` +
				`"settings":{"result_type":"series","series_amount":"auto","aspect_ratio":"auto"},` +
				`"options":{"callback_url":"https://hooks.tokun.sh/v/` + klingReferenceID + `","external_task_id":"` + klingReferenceID + `"}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider, captured := newMockKling(t, nil, http.StatusOK, image40CreateBody)
			if _, bifrostErr := provider.ImageGenerationTask(testContext(t), testKey(), imageTaskRequest("kling-image-4.0", tc.params)); bifrostErr != nil {
				t.Fatalf("ImageGenerationTask: %+v", bifrostErr.Error)
			}
			jsonEqual(t, string(onlyRequest(t, captured).body), tc.want)
		})
	}
}

func TestKlingImageLegacyGenerationsBody(t *testing.T) {
	cases := []struct {
		name, model string
		params      *schemas.ImageGenerationParameters
		want        string
	}{
		{
			name: "3.0 text-to-image with a negative prompt and an element", model: "kling-image-v3",
			params: &schemas.ImageGenerationParameters{
				N: schemas.Ptr(9), Resolution: "2K", AspectRatio: schemas.Ptr("3:2"), NegativePrompt: schemas.Ptr("blurry"),
				ExtraParams: map[string]any{"resolution": "2K", "element_ids": []any{"829836802793406551"}},
			},
			want: `{"model_name":"kling-v3","prompt":"a red fox in the snow, @image_1 as the style","negative_prompt":"blurry",` +
				`"element_list":[{"element_id":829836802793406551}],"resolution":"2k","n":9,"aspect_ratio":"3:2",` +
				`"callback_url":"https://hooks.tokun.sh/v/` + klingReferenceID + `","external_task_id":"` + klingReferenceID + `"}`,
		},
		{
			name: "2.1 image-to-image with a subject reference and both fidelities", model: "kling-image-v2-1",
			params: &schemas.ImageGenerationParameters{
				InputImages: []string{"data:image/jpeg;base64,/9j/4AAQ"},
				ExtraParams: map[string]any{"image_reference": "subject", "image_fidelity": 0.7, "human_fidelity": float64(1)},
			},
			want: `{"model_name":"kling-v2-1","prompt":"a red fox in the snow, @image_1 as the style","image":"/9j/4AAQ",` +
				`"image_reference":"subject","image_fidelity":0.7,"human_fidelity":1,` +
				`"callback_url":"https://hooks.tokun.sh/v/` + klingReferenceID + `","external_task_id":"` + klingReferenceID + `"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider, captured := newMockKling(t, nil, http.StatusOK, legacyCreateBody)
			task, bifrostErr := provider.ImageGenerationTask(testContext(t), testKey(), imageTaskRequest(tc.model, tc.params))
			if bifrostErr != nil {
				t.Fatalf("ImageGenerationTask: %+v", bifrostErr.Error)
			}
			jsonEqual(t, string(onlyRequest(t, captured).body), tc.want)
			if task.Status != schemas.VideoStatusQueued || task.ProviderStatus != "submitted" || task.CreatedAt != 1722769557 {
				t.Fatalf("task = %+v, want the queued legacy task", task)
			}
		})
	}
}

func TestKlingImageLegacyOmniImageBody(t *testing.T) {
	cases := []struct {
		name, model string
		params      *schemas.ImageGenerationParameters
		want        string
	}{
		{
			name: "3.0 Omni series at 4K", model: "kling-image-v3-omni",
			params: &schemas.ImageGenerationParameters{
				Resolution: "4K", AspectRatio: schemas.Ptr("auto"),
				InputImages: []string{"https://example.test/a.png", "https://example.test/b.png"},
				ExtraParams: map[string]any{"resolution": "4K", "result_type": "series", "series_amount": float64(9), "element_ids": []any{"160", "161"}},
			},
			want: `{"model_name":"kling-v3-omni","prompt":"a red fox in the snow, @image_1 as the style",` +
				`"image_list":[{"image":"https://example.test/a.png"},{"image":"https://example.test/b.png"}],` +
				`"element_list":[{"element_id":160},{"element_id":161}],"resolution":"4k","result_type":"series","series_amount":9,"aspect_ratio":"auto",` +
				`"callback_url":"https://hooks.tokun.sh/v/` + klingReferenceID + `","external_task_id":"` + klingReferenceID + `"}`,
		},
		{
			name: "O1 single images with references", model: "kling-image-o1",
			params: &schemas.ImageGenerationParameters{
				N: schemas.Ptr(2), Resolution: "2K", InputImages: []string{"https://example.test/a.png"},
				ExtraParams: map[string]any{"resolution": "2K", "watermark": false},
			},
			want: `{"model_name":"kling-image-o1","prompt":"a red fox in the snow, @image_1 as the style",` +
				`"image_list":[{"image":"https://example.test/a.png"}],"resolution":"2k","n":2,"watermark_info":{"enabled":false},` +
				`"callback_url":"https://hooks.tokun.sh/v/` + klingReferenceID + `","external_task_id":"` + klingReferenceID + `"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider, captured := newMockKling(t, nil, http.StatusOK, legacyCreateBody)
			if _, bifrostErr := provider.ImageGenerationTask(testContext(t), testKey(), imageTaskRequest(tc.model, tc.params)); bifrostErr != nil {
				t.Fatalf("ImageGenerationTask: %+v", bifrostErr.Error)
			}
			jsonEqual(t, string(onlyRequest(t, captured).body), tc.want)
		})
	}
}

func TestKlingImageEditTaskSendsTheImagesAsReferences(t *testing.T) {
	provider, captured := newMockKling(t, nil, http.StatusOK, image40CreateBody)
	control := tokunControl()
	request := &schemas.BifrostImageEditRequest{
		Provider: schemas.Kling, Model: "kling-image-4.0",
		Input: &schemas.ImageEditInput{
			Prompt: "dress @image_1 in the coat of @image_2",
			Images: []schemas.ImageInput{{Image: []byte{0x89, 'P', 'N', 'G'}}, {URL: "https://example.test/coat.png"}},
		},
		Params:      &schemas.ImageEditParameters{Resolution: "2K", ExtraParams: map[string]any{"resolution": "2K"}},
		TaskControl: &control,
	}
	task, bifrostErr := provider.ImageEditTask(testContext(t), testKey(), request)
	if bifrostErr != nil {
		t.Fatalf("ImageEditTask: %+v", bifrostErr.Error)
	}
	jsonEqual(t, string(onlyRequest(t, captured).body), `{"contents":[{"type":"prompt","text":"dress @image_1 in the coat of @image_2"},`+
		`{"type":"refer_image","url":"iVBORw==","id":"image_1"},{"type":"refer_image","url":"https://example.test/coat.png","id":"image_2"}],`+
		`"settings":{"resolution":"2k"},`+
		`"options":{"callback_url":"https://hooks.tokun.sh/v/`+klingReferenceID+`","external_task_id":"`+klingReferenceID+`"}}`)
	if task.BilledInputImages != 2 {
		t.Fatalf("BilledInputImages = %d, want the 2 references Kling Image 4.0 bills", task.BilledInputImages)
	}
}

func TestKlingImageCreateIsBilledForWhatItAsks(t *testing.T) {
	cases := []struct {
		name, model    string
		params         *schemas.ImageGenerationParameters
		images, inputs int
		resolution     string
	}{
		{"4.0 single default", "kling-image-4.0", nil, 1, 0, "2K"},
		{"4.0 n of 9 at 8K", "kling-image-4.0", &schemas.ImageGenerationParameters{N: schemas.Ptr(9), Resolution: "8k"}, 9, 0, "8K"},
		{"4.0 series default count", "kling-image-4.0", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"result_type": "series"}}, 4, 0, "2K"},
		{"4.0 series auto at its largest", "kling-image-4.0", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"result_type": "series", "series_amount": "auto"}}, 10, 0, "2K"},
		{"4.0 references and elements", "kling-image-4.0", &schemas.ImageGenerationParameters{
			InputImages: []string{"https://example.test/a.png", "https://example.test/b.png"}, ExtraParams: map[string]any{"element_ids": []any{"e1", "e2", "e3"}},
		}, 1, 5, "2K"},
		{"3.0 Omni series auto at its largest", "kling-image-v3-omni", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"result_type": "series", "series_amount": "auto"}}, 9, 0, "1K"},
		{"2.1 image-to-image", "kling-image-v2-1", &schemas.ImageGenerationParameters{N: schemas.Ptr(2), InputImages: []string{"https://example.test/a.png"}}, 2, 1, "1K"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := legacyCreateBody
			if tc.model == "kling-image-4.0" {
				body = image40CreateBody
			}
			provider, _ := newMockKling(t, nil, http.StatusOK, body)
			task, bifrostErr := provider.ImageGenerationTask(testContext(t), testKey(), imageTaskRequest(tc.model, tc.params))
			if bifrostErr != nil {
				t.Fatalf("ImageGenerationTask: %+v", bifrostErr.Error)
			}
			if task.BilledImages != tc.images || task.BilledInputImages != tc.inputs {
				t.Fatalf("billed images %d, inputs %d; want %d and %d", task.BilledImages, task.BilledInputImages, tc.images, tc.inputs)
			}
			if task.BilledParameters == nil || task.BilledParameters.Resolution != tc.resolution {
				t.Fatalf("billed parameters = %+v, want resolution %s", task.BilledParameters, tc.resolution)
			}
			if task.Usage != nil {
				t.Fatalf("create usage = %+v, want none: Kling reports nothing at submission", task.Usage)
			}
		})
	}
}

func TestKlingImageTaskRefusesUndeliverableValues(t *testing.T) {
	cases := []struct {
		name, model, param string
		params             *schemas.ImageGenerationParameters
	}{
		{"8K on Image 3.0", "kling-image-v3", "resolution", &schemas.ImageGenerationParameters{Resolution: "8K"}},
		{"1K on Image 4.0", "kling-image-4.0", "resolution", &schemas.ImageGenerationParameters{Resolution: "1K"}},
		{"4K on O1", "kling-image-o1", "resolution", &schemas.ImageGenerationParameters{Resolution: "4K"}},
		{"auto aspect ratio on the generations endpoint", "kling-image-v2-1", "aspect_ratio", &schemas.ImageGenerationParameters{AspectRatio: schemas.Ptr("auto")}},
		{"an aspect ratio Kling does not offer", "kling-image-4.0", "aspect_ratio", &schemas.ImageGenerationParameters{AspectRatio: schemas.Ptr("5:4")}},
		{"n of 10", "kling-image-4.0", "n", &schemas.ImageGenerationParameters{N: schemas.Ptr(10)}},
		{"n of 0", "kling-image-v3", "n", &schemas.ImageGenerationParameters{N: schemas.Ptr(0)}},
		{"n on a series", "kling-image-4.0", "n", &schemas.ImageGenerationParameters{N: schemas.Ptr(2), ExtraParams: map[string]any{"result_type": "series"}}},
		{"a series on O1", "kling-image-o1", "result_type", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"result_type": "series"}}},
		{"a series on Image 3.0", "kling-image-v3", "result_type", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"result_type": "series"}}},
		{"a series of 11 on 4.0", "kling-image-4.0", "series_amount", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"result_type": "series", "series_amount": float64(11)}}},
		{"a series of 10 on 3.0 Omni", "kling-image-v3-omni", "series_amount", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"result_type": "series", "series_amount": float64(10)}}},
		{"a series of 1", "kling-image-4.0", "series_amount", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"result_type": "series", "series_amount": float64(1)}}},
		{"a fractional series", "kling-image-4.0", "series_amount", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"result_type": "series", "series_amount": 2.5}}},
		{"series_amount with result_type single", "kling-image-4.0", "series_amount", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"result_type": "single", "series_amount": float64(3)}}},
		{"series_amount with n", "kling-image-4.0", "n", &schemas.ImageGenerationParameters{N: schemas.Ptr(2), ExtraParams: map[string]any{"series_amount": float64(3)}}},
		{"series_amount on O1", "kling-image-o1", "series_amount", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"series_amount": float64(3)}}},
		{"an unknown result type", "kling-image-4.0", "result_type", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"result_type": "long"}}},
		{"two images on the generations endpoint", "kling-image-v3", "input_images", &schemas.ImageGenerationParameters{InputImages: []string{"https://example.test/a.png", "https://example.test/b.png"}}},
		{"eleven references", "kling-image-4.0", "input_images", &schemas.ImageGenerationParameters{
			InputImages: []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}, ExtraParams: map[string]any{"element_ids": []any{"e1"}},
		}},
		{"elements on Image 2.1", "kling-image-v2-1", "element_ids", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"element_ids": []any{"160"}}}},
		{"a legacy element id that is not decimal", "kling-image-o1", "element_ids", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"element_ids": []any{"el-1"}}}},
		{"an element id given as a number", "kling-image-4.0", "element_ids", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"element_ids": []any{float64(160)}}}},
		{"a negative prompt on Image 4.0", "kling-image-4.0", "negative_prompt", &schemas.ImageGenerationParameters{NegativePrompt: schemas.Ptr("blurry")}},
		{"a negative prompt with a reference image", "kling-image-v3", "negative_prompt", &schemas.ImageGenerationParameters{
			NegativePrompt: schemas.Ptr("blurry"), InputImages: []string{"https://example.test/a.png"},
		}},
		{"image_reference without an image", "kling-image-v3", "image_reference", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"image_reference": "face"}}},
		{"image_reference on O1", "kling-image-o1", "image_reference", &schemas.ImageGenerationParameters{
			InputImages: []string{"https://example.test/a.png"}, ExtraParams: map[string]any{"image_reference": "face"},
		}},
		{"an unknown image_reference", "kling-image-v2-1", "image_reference", &schemas.ImageGenerationParameters{
			InputImages: []string{"https://example.test/a.png"}, ExtraParams: map[string]any{"image_reference": "pose"},
		}},
		{"image_fidelity on Image 3.0", "kling-image-v3", "image_fidelity", &schemas.ImageGenerationParameters{
			InputImages: []string{"https://example.test/a.png"}, ExtraParams: map[string]any{"image_fidelity": 0.5},
		}},
		{"image_fidelity above 1", "kling-image-v2-1", "image_fidelity", &schemas.ImageGenerationParameters{
			InputImages: []string{"https://example.test/a.png"}, ExtraParams: map[string]any{"image_fidelity": 1.5},
		}},
		{"human_fidelity with a face reference", "kling-image-v2-1", "human_fidelity", &schemas.ImageGenerationParameters{
			InputImages: []string{"https://example.test/a.png"}, ExtraParams: map[string]any{"image_reference": "face", "human_fidelity": 0.5},
		}},
		{"seed", "kling-image-4.0", "seed", &schemas.ImageGenerationParameters{Seed: schemas.Ptr(7)}},
		{"base64 responses", "kling-image-4.0", "response_format", &schemas.ImageGenerationParameters{ResponseFormat: schemas.Ptr("b64_json")}},
		{"an extra param Kling has no field for", "kling-image-4.0", "cfg_scale", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"cfg_scale": 7}}},
		{"settings as an extra param", "kling-image-4.0", "settings", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"settings": map[string]any{"n": 9}}}},
		{"a watermark that is not a boolean", "kling-image-v3", "watermark", &schemas.ImageGenerationParameters{ExtraParams: map[string]any{"watermark": "yes"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider, captured := newMockKling(t, nil, http.StatusOK, image40CreateBody)
			_, bifrostErr := provider.ImageGenerationTask(testContext(t), testKey(), imageTaskRequest(tc.model, tc.params))
			assertRefusal(t, bifrostErr, schemas.ErrorTypeCallerUnsupportedParameter, tc.param)
			if n := len(captured()); n != 0 {
				t.Fatalf("upstream calls = %d, want 0 for a refused request", n)
			}
		})
	}

	t.Run("an empty prompt", func(t *testing.T) {
		provider, captured := newMockKling(t, nil, http.StatusOK, image40CreateBody)
		request := imageTaskRequest("kling-image-4.0", nil)
		request.Input.Prompt = " "
		_, bifrostErr := provider.ImageGenerationTask(testContext(t), testKey(), request)
		if bifrostErr == nil || bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != http.StatusBadRequest {
			t.Fatalf("error = %+v, want a 400", bifrostErr)
		}
		if n := len(captured()); n != 0 {
			t.Fatalf("upstream calls = %d, want 0", n)
		}
	})
}

func TestKlingDeclaresImageTaskFields(t *testing.T) {
	provider, _ := newMockKling(t, nil, http.StatusOK, image40CreateBody)
	for _, requestType := range []schemas.RequestType{schemas.ImageGenerationTaskRequest, schemas.ImageEditTaskRequest} {
		fields, declared := provider.SupportedUnifiedFields(requestType)
		if !declared || !slices.Contains(fields, "resolution") || !slices.Contains(fields, schemas.TaskControlFieldClientReferenceID) {
			t.Fatalf("%s declares %v (declared %v), want resolution and client_reference_id", requestType, fields, declared)
		}
		if slices.Contains(fields, "size") || slices.Contains(fields, schemas.TaskControlFieldExpiresAfterSeconds) {
			t.Fatalf("%s declares %v; Kling takes no size and no deadline", requestType, fields)
		}
	}
	for _, field := range []struct {
		name   string
		params *schemas.ImageGenerationParameters
	}{
		{"size", &schemas.ImageGenerationParameters{Size: schemas.Ptr("1024x1024")}},
		{"quality", &schemas.ImageGenerationParameters{Quality: schemas.Ptr("high")}},
		{"output_format", &schemas.ImageGenerationParameters{OutputFormat: schemas.Ptr("png")}},
	} {
		req := &schemas.BifrostRequest{RequestType: schemas.ImageGenerationTaskRequest, ImageGenerationRequest: imageTaskRequest("kling-image-4.0", field.params)}
		bifrostErr := schemas.CheckDeclaredUnifiedFields(provider, req)
		assertRefusal(t, bifrostErr, schemas.ErrorTypeCallerUnsupportedParameter, field.name)
	}
}

func TestKlingImageTaskRetrieve(t *testing.T) {
	t.Run("Image 4.0 is queried by task id on the new API", func(t *testing.T) {
		provider, captured := newMockKling(t, nil, http.StatusOK, image40QueryBody)
		task, bifrostErr := provider.ImageTaskRetrieve(testContext(t), testKey(), &schemas.BifrostImageTaskRetrieveRequest{
			Provider: schemas.Kling, ID: klingImageTaskID + "%7Ckling-image-4.0%7C3:kling",
		})
		if bifrostErr != nil {
			t.Fatalf("ImageTaskRetrieve: %+v", bifrostErr.Error)
		}
		req := onlyRequest(t, captured)
		if req.method != http.MethodGet || req.path != "/tasks" || req.query != "task_ids="+klingImageTaskID || req.auth != "Bearer test-key" {
			t.Fatalf("upstream = %s %s?%s (%s), want GET /tasks?task_ids=%s with the Bearer key", req.method, req.path, req.query, req.auth, klingImageTaskID)
		}
		if task.Status != schemas.VideoStatusCompleted || task.ProviderStatus != "succeeded" || task.Model != "kling-image-4.0" {
			t.Fatalf("task = %+v, want completed", task)
		}
		if task.ID != klingImageTaskID+"%7Ckling-image-4.0%7C3:kling" {
			t.Fatalf("task id = %q, want the id it was queried by", task.ID)
		}
		assertArtifacts(t, task, "https://cdn.klingai.test/out/1.png", "https://cdn.klingai.test/out/2.png", "https://cdn.klingai.test/out/3.png")
		if task.Data[0].ContentType != "image/png" {
			t.Fatalf("content type = %q, want image/png", task.Data[0].ContentType)
		}
		if task.CompletedAt == nil || *task.CompletedAt != 1790000012 || task.ExpiresAt == nil || *task.ExpiresAt != 1790000012+30*24*3600 {
			t.Fatalf("completed_at %v, expires_at %v; want 1790000012 and 30 days later", task.CompletedAt, task.ExpiresAt)
		}
		assertImageUsage(t, task, 3, 72.8)
	})

	t.Run("a legacy generations task is queried at its create path, images in index order", func(t *testing.T) {
		provider, captured := newMockKling(t, nil, http.StatusOK, legacyDoneBody)
		task, bifrostErr := provider.ImageTaskRetrieve(testContext(t), testKey(), &schemas.BifrostImageTaskRetrieveRequest{
			Provider: schemas.Kling, ID: klingImageTaskID + "%7Ckling-image-v2-1%7C2:kling",
		})
		if bifrostErr != nil {
			t.Fatalf("ImageTaskRetrieve: %+v", bifrostErr.Error)
		}
		req := onlyRequest(t, captured)
		if req.method != http.MethodGet || req.path != "/v1/images/generations/"+klingImageTaskID {
			t.Fatalf("upstream = %s %s, want GET /v1/images/generations/%s", req.method, req.path, klingImageTaskID)
		}
		if task.Status != schemas.VideoStatusCompleted || task.ProviderStatus != "succeed" {
			t.Fatalf("status = %s (%s), want completed from the legacy succeed", task.Status, task.ProviderStatus)
		}
		assertArtifacts(t, task, "https://cdn.klingai.test/legacy/a.jpg", "https://cdn.klingai.test/legacy/b.jpg")
		if task.Data[0].ContentType != "image/jpeg" {
			t.Fatalf("content type = %q, want image/jpeg", task.Data[0].ContentType)
		}
		assertImageUsage(t, task, 2, 16)
	})

	t.Run("a 3.0 Omni series is queried at the omni-image path", func(t *testing.T) {
		provider, captured := newMockKling(t, nil, http.StatusOK, legacySeriesBody)
		task, bifrostErr := provider.ImageTaskRetrieve(testContext(t), testKey(), &schemas.BifrostImageTaskRetrieveRequest{
			Provider: schemas.Kling, ID: klingImageTaskID + "%7Ckling-image-v3-omni%7C4:kling",
		})
		if bifrostErr != nil {
			t.Fatalf("ImageTaskRetrieve: %+v", bifrostErr.Error)
		}
		if req := onlyRequest(t, captured); req.path != "/v1/images/omni-image/"+klingImageTaskID {
			t.Fatalf("upstream path = %s, want /v1/images/omni-image/%s", req.path, klingImageTaskID)
		}
		assertArtifacts(t, task, "https://cdn.klingai.test/series/1.png", "https://cdn.klingai.test/series/2.png")
		assertImageUsage(t, task, 2, 32)
	})

	t.Run("a running legacy task has no images and no usage", func(t *testing.T) {
		provider, _ := newMockKling(t, nil, http.StatusOK, legacyProcessingBody)
		task, bifrostErr := provider.ImageTaskRetrieve(testContext(t), testKey(), &schemas.BifrostImageTaskRetrieveRequest{
			Provider: schemas.Kling, ID: klingImageTaskID + "%7Ckling-image-o1%7C1:kling",
		})
		if bifrostErr != nil {
			t.Fatalf("ImageTaskRetrieve: %+v", bifrostErr.Error)
		}
		if task.Status != schemas.VideoStatusInProgress || len(task.Data) != 0 || task.Usage != nil || task.ExpiresAt != nil {
			t.Fatalf("task = %+v, want in_progress with nothing delivered", task)
		}
	})

	t.Run("a task the risk control blocked filtered every image it asked for", func(t *testing.T) {
		provider, _ := newMockKling(t, nil, http.StatusOK, image40BlockedBody)
		task, bifrostErr := provider.ImageTaskRetrieve(testContext(t), testKey(), &schemas.BifrostImageTaskRetrieveRequest{
			Provider: schemas.Kling, ID: klingImageTaskID + "%7Ckling-image-4.0%7C4:kling",
		})
		if bifrostErr != nil {
			t.Fatalf("ImageTaskRetrieve: %+v", bifrostErr.Error)
		}
		if task.Status != schemas.VideoStatusFailed || task.Error == nil || !strings.Contains(task.Error.Message, "risk control") {
			t.Fatalf("task = %+v, want failed with Kling's message", task)
		}
		if task.ContentFilter == nil || task.ContentFilter.FilteredCount != 4 {
			t.Fatalf("content_filter = %+v, want the 4 images asked for", task.ContentFilter)
		}
	})

	t.Run("Image 4.0 with no such task is 404", func(t *testing.T) {
		provider, _ := newMockKling(t, nil, http.StatusOK, emptyQueryBody)
		_, bifrostErr := provider.ImageTaskRetrieve(testContext(t), testKey(), &schemas.BifrostImageTaskRetrieveRequest{
			Provider: schemas.Kling, ID: klingImageTaskID + "%7Ckling-image-4.0%7C1:kling",
		})
		if bifrostErr == nil || bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != http.StatusNotFound {
			t.Fatalf("error = %+v, want 404", bifrostErr)
		}
	})

	for _, id := range []string{
		klingImageTaskID + ":kling",
		klingImageTaskID + "%7Ckling-4.0%7C1:kling",
		klingImageTaskID + "%7Ckling-image-4.0%7C0:kling",
		klingImageTaskID + "%2C1%7Ckling-image-4.0%7C1:kling",
	} {
		t.Run("an id this provider did not return is refused: "+id, func(t *testing.T) {
			provider, captured := newMockKling(t, nil, http.StatusOK, image40QueryBody)
			_, bifrostErr := provider.ImageTaskRetrieve(testContext(t), testKey(), &schemas.BifrostImageTaskRetrieveRequest{Provider: schemas.Kling, ID: id})
			if bifrostErr == nil || bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != http.StatusBadRequest {
				t.Fatalf("error = %+v, want 400", bifrostErr)
			}
			if n := len(captured()); n != 0 {
				t.Fatalf("upstream calls = %d, want 0", n)
			}
		})
	}
}

func TestKlingImageCreateContentBlocked(t *testing.T) {
	provider, _ := newMockKling(t, nil, http.StatusBadRequest, contentSecurityBody)
	_, bifrostErr := provider.ImageGenerationTask(testContext(t), testKey(), imageTaskRequest("kling-image-v3", nil))
	if bifrostErr == nil || bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeCallerContentFiltered {
		t.Fatalf("error = %+v, want caller_content_filtered", bifrostErr)
	}
	if bifrostErr.Error.Code == nil || *bifrostErr.Error.Code != "1301" {
		t.Fatalf("error code = %v, want Kling's 1301", bifrostErr.Error.Code)
	}
}

func TestKlingImageTasksHaveNoCancel(t *testing.T) {
	provider, _ := newMockKling(t, nil, http.StatusOK, image40CreateBody)
	if _, ok := any(provider).(schemas.ImageTaskCanceller); ok {
		t.Fatal("the Kling provider implements ImageTaskCanceller; Kling has no cancel API")
	}
	if _, ok := any(provider).(schemas.ImageTaskProvider); !ok {
		t.Fatal("the Kling provider does not implement ImageTaskProvider")
	}
}

func assertArtifacts(t *testing.T, task *schemas.BifrostImageTaskResponse, links ...string) {
	t.Helper()
	if len(task.Data) != len(links) {
		t.Fatalf("artifacts = %d, want %d", len(task.Data), len(links))
	}
	for i, link := range links {
		if task.Data[i].Type != schemas.VideoOutputTypeURL || task.Data[i].URL == nil || *task.Data[i].URL != link {
			t.Fatalf("artifact %d = %+v, want the link %s", i, task.Data[i], link)
		}
	}
}

func assertImageUsage(t *testing.T, task *schemas.BifrostImageTaskResponse, images int, units float64) {
	t.Helper()
	if task.Usage == nil || task.Usage.OutputImages == nil || *task.Usage.OutputImages != images {
		t.Fatalf("usage = %+v, want output_images %d", task.Usage, images)
	}
	if task.Usage.VendorCost == nil || task.Usage.VendorCost.Amount != units || task.Usage.VendorCost.Unit != schemas.VendorCostUnitUnit {
		t.Fatalf("vendor_cost = %+v, want %v unit", task.Usage.VendorCost, units)
	}
}

func gjsonString(body []byte, path string) string {
	return gjson.GetBytes(body, path).String()
}

// Kling Image 2.1's multi-image route (api/image/2-1, tab "Multi-Image to Image", read 2026-11-30)
// takes the TXE-9128 rule: two to four reference images, or a scene or style image, go to
// POST /v1/images/multi-image2image; otherwise the create stays on /v1/images/generations.
func TestKlingImage21MultiImageRoute(t *testing.T) {
	cases := []struct {
		name   string
		params *schemas.ImageGenerationParameters
		want   string
		inputs int
	}{
		{
			name: "two subject images",
			params: &schemas.ImageGenerationParameters{
				N: schemas.Ptr(2), AspectRatio: schemas.Ptr("9:16"),
				InputImages: []string{"https://example.test/a.png", "data:image/png;base64,iVBORw0KGgo="},
			},
			want: `{"model_name":"kling-v2-1","prompt":"a red fox in the snow, @image_1 as the style",` +
				`"subject_image_list":[{"subject_image":"https://example.test/a.png"},{"subject_image":"iVBORw0KGgo="}],` +
				`"n":2,"aspect_ratio":"9:16",` +
				`"callback_url":"https://hooks.tokun.sh/v/` + klingReferenceID + `","external_task_id":"` + klingReferenceID + `"}`,
			inputs: 2,
		},
		{
			name: "one subject image with a scene and a style image",
			params: &schemas.ImageGenerationParameters{
				InputImages: []string{"https://example.test/a.png"},
				SceneImage:  schemas.Ptr("https://example.test/scene.jpeg"), StyleImage: schemas.Ptr("data:image/png;base64,c3R5bGU="),
				ExtraParams: map[string]any{"watermark": true},
			},
			want: `{"model_name":"kling-v2-1","prompt":"a red fox in the snow, @image_1 as the style",` +
				`"subject_image_list":[{"subject_image":"https://example.test/a.png"}],` +
				`"scene_image":"https://example.test/scene.jpeg","style_image":"c3R5bGU=","watermark_info":{"enabled":true},` +
				`"callback_url":"https://hooks.tokun.sh/v/` + klingReferenceID + `","external_task_id":"` + klingReferenceID + `"}`,
			inputs: 3,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider, captured := newMockKling(t, nil, http.StatusOK, legacyCreateBody)
			task, bifrostErr := provider.ImageGenerationTask(testContext(t), testKey(), imageTaskRequest("kling-image-v2-1", tc.params))
			if bifrostErr != nil {
				t.Fatalf("ImageGenerationTask: %+v", bifrostErr.Error)
			}
			req := onlyRequest(t, captured)
			if req.method != http.MethodPost || req.path != "/v1/images/multi-image2image" {
				t.Fatalf("upstream = %s %s, want POST /v1/images/multi-image2image", req.method, req.path)
			}
			jsonEqual(t, string(req.body), tc.want)
			if !strings.HasSuffix(task.ID, "%7Cmulti-image2image:kling") {
				t.Fatalf("task id = %q, want it to carry the multi-image route", task.ID)
			}
			if task.BilledInputImages != tc.inputs {
				t.Fatalf("BilledInputImages = %d, want %d", task.BilledInputImages, tc.inputs)
			}
		})
	}

	t.Run("one reference image and no scene or style stays on generations", func(t *testing.T) {
		provider, captured := newMockKling(t, nil, http.StatusOK, legacyCreateBody)
		task, bifrostErr := provider.ImageGenerationTask(testContext(t), testKey(), imageTaskRequest("kling-image-v2-1",
			&schemas.ImageGenerationParameters{InputImages: []string{"https://example.test/a.png"}}))
		if bifrostErr != nil {
			t.Fatalf("ImageGenerationTask: %+v", bifrostErr.Error)
		}
		if req := onlyRequest(t, captured); req.path != "/v1/images/generations" {
			t.Fatalf("upstream path = %s, want /v1/images/generations", req.path)
		}
		if strings.Contains(task.ID, "multi-image2image") {
			t.Fatalf("task id = %q, want no route mark", task.ID)
		}
	})

	t.Run("the edit route's images take the same rule", func(t *testing.T) {
		provider, captured := newMockKling(t, nil, http.StatusOK, legacyCreateBody)
		control := tokunControl()
		_, bifrostErr := provider.ImageEditTask(testContext(t), testKey(), &schemas.BifrostImageEditRequest{
			Provider: schemas.Kling, Model: "kling-image-v2-1",
			Input: &schemas.ImageEditInput{Prompt: "both of them on a beach", Images: []schemas.ImageInput{
				{URL: "https://example.test/a.png"}, {URL: "https://example.test/b.png"},
			}},
			TaskControl: &control,
		})
		if bifrostErr != nil {
			t.Fatalf("ImageEditTask: %+v", bifrostErr.Error)
		}
		if req := onlyRequest(t, captured); req.path != "/v1/images/multi-image2image" {
			t.Fatalf("upstream path = %s, want /v1/images/multi-image2image", req.path)
		}
	})

	t.Run("a multi-image task is queried at its route's path", func(t *testing.T) {
		provider, captured := newMockKling(t, nil, http.StatusOK, legacyDoneBody)
		task, bifrostErr := provider.ImageTaskRetrieve(testContext(t), testKey(), &schemas.BifrostImageTaskRetrieveRequest{
			Provider: schemas.Kling, ID: klingImageTaskID + "%7Ckling-image-v2-1%7C2%7Cmulti-image2image:kling",
		})
		if bifrostErr != nil {
			t.Fatalf("ImageTaskRetrieve: %+v", bifrostErr.Error)
		}
		if req := onlyRequest(t, captured); req.method != http.MethodGet || req.path != "/v1/images/multi-image2image/"+klingImageTaskID {
			t.Fatalf("upstream = %s %s, want GET /v1/images/multi-image2image/%s", req.method, req.path, klingImageTaskID)
		}
		if task.ID != klingImageTaskID+"%7Ckling-image-v2-1%7C2%7Cmulti-image2image:kling" {
			t.Fatalf("task id = %q, want the id it was queried by", task.ID)
		}
		assertImageUsage(t, task, 2, 16)
	})

	t.Run("a route mark on a model without the route is refused", func(t *testing.T) {
		provider, captured := newMockKling(t, nil, http.StatusOK, legacyDoneBody)
		_, bifrostErr := provider.ImageTaskRetrieve(testContext(t), testKey(), &schemas.BifrostImageTaskRetrieveRequest{
			Provider: schemas.Kling, ID: klingImageTaskID + "%7Ckling-image-v3%7C2%7Cmulti-image2image:kling",
		})
		if bifrostErr == nil || bifrostErr.StatusCode == nil || *bifrostErr.StatusCode != http.StatusBadRequest {
			t.Fatalf("error = %+v, want 400", bifrostErr)
		}
		if n := len(captured()); n != 0 {
			t.Fatalf("upstream calls = %d, want 0", n)
		}
	})
}

func TestKlingImage21MultiImageRefusals(t *testing.T) {
	two := []string{"https://example.test/a.png", "https://example.test/b.png"}
	cases := []struct {
		name, model, param string
		params             *schemas.ImageGenerationParameters
	}{
		{"a scene image on Image 4.0", "kling-image-4.0", "scene_image", &schemas.ImageGenerationParameters{SceneImage: schemas.Ptr("https://example.test/s.png")}},
		{"a style image on Image 3.0", "kling-image-v3", "style_image", &schemas.ImageGenerationParameters{StyleImage: schemas.Ptr("https://example.test/s.png")}},
		{"a scene image without a subject image", "kling-image-v2-1", "scene_image", &schemas.ImageGenerationParameters{SceneImage: schemas.Ptr("https://example.test/s.png")}},
		{"a style image without a subject image", "kling-image-v2-1", "style_image", &schemas.ImageGenerationParameters{StyleImage: schemas.Ptr("https://example.test/s.png")}},
		{"an empty scene image", "kling-image-v2-1", "scene_image", &schemas.ImageGenerationParameters{InputImages: two, SceneImage: schemas.Ptr(" ")}},
		{"an empty subject image with a scene image", "kling-image-v2-1", "input_images", &schemas.ImageGenerationParameters{
			InputImages: []string{""}, SceneImage: schemas.Ptr("https://example.test/s.png"),
		}},
		{"a whitespace subject image with a style image", "kling-image-v2-1", "input_images", &schemas.ImageGenerationParameters{
			InputImages: []string{"https://example.test/a.png", "  "}, StyleImage: schemas.Ptr("https://example.test/s.png"),
		}},
		{"an empty data URL on Image 4.0", "kling-image-4.0", "input_images", &schemas.ImageGenerationParameters{InputImages: []string{"data:image/png;base64,"}}},
		{"five subject images", "kling-image-v2-1", "input_images", &schemas.ImageGenerationParameters{InputImages: []string{"a", "b", "c", "d", "e"}}},
		{"a resolution on the multi-image route", "kling-image-v2-1", "resolution", &schemas.ImageGenerationParameters{InputImages: two, Resolution: "2K"}},
		{"a negative prompt on the multi-image route", "kling-image-v2-1", "negative_prompt", &schemas.ImageGenerationParameters{InputImages: two, NegativePrompt: schemas.Ptr("blurry")}},
		{"image_reference on the multi-image route", "kling-image-v2-1", "image_reference", &schemas.ImageGenerationParameters{InputImages: two, ExtraParams: map[string]any{"image_reference": "subject"}}},
		{"image_fidelity on the multi-image route", "kling-image-v2-1", "image_fidelity", &schemas.ImageGenerationParameters{InputImages: two, ExtraParams: map[string]any{"image_fidelity": 0.5}}},
		{"an aspect ratio of auto on the multi-image route", "kling-image-v2-1", "aspect_ratio", &schemas.ImageGenerationParameters{InputImages: two, AspectRatio: schemas.Ptr("auto")}},
		{"n of 10 on the multi-image route", "kling-image-v2-1", "n", &schemas.ImageGenerationParameters{InputImages: two, N: schemas.Ptr(10)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider, captured := newMockKling(t, nil, http.StatusOK, legacyCreateBody)
			_, bifrostErr := provider.ImageGenerationTask(testContext(t), testKey(), imageTaskRequest(tc.model, tc.params))
			assertRefusal(t, bifrostErr, schemas.ErrorTypeCallerUnsupportedParameter, tc.param)
			if n := len(captured()); n != 0 {
				t.Fatalf("upstream calls = %d, want 0 for a refused request", n)
			}
		})
	}

	t.Run("an empty image on the edit route is refused, not dropped", func(t *testing.T) {
		provider, captured := newMockKling(t, nil, http.StatusOK, legacyCreateBody)
		control := tokunControl()
		_, bifrostErr := provider.ImageEditTask(testContext(t), testKey(), &schemas.BifrostImageEditRequest{
			Provider: schemas.Kling, Model: "kling-image-v2-1",
			Input: &schemas.ImageEditInput{Prompt: "both of them on a beach", Images: []schemas.ImageInput{
				{URL: "https://example.test/a.png"}, {URL: " "},
			}},
			TaskControl: &control,
		})
		assertRefusal(t, bifrostErr, schemas.ErrorTypeCallerUnsupportedParameter, "images")
		if n := len(captured()); n != 0 {
			t.Fatalf("upstream calls = %d, want 0", n)
		}
	})

	t.Run("core refuses scene_image and style_image for a provider that does not declare them", func(t *testing.T) {
		for _, params := range []*schemas.ImageGenerationParameters{
			{SceneImage: schemas.Ptr("https://example.test/s.png")}, {StyleImage: schemas.Ptr("https://example.test/s.png")},
		} {
			req := &schemas.BifrostRequest{RequestType: schemas.ImageGenerationTaskRequest, ImageGenerationRequest: imageTaskRequest("kling-image-4.0", params)}
			if err := schemas.CheckUnifiedFields(req, []string{"n"}); err == nil {
				t.Fatalf("CheckUnifiedFields accepted %+v from a provider that does not declare it", params)
			}
		}
		provider, _ := newMockKling(t, nil, http.StatusOK, legacyCreateBody)
		fields, _ := provider.SupportedUnifiedFields(schemas.ImageGenerationTaskRequest)
		if !slices.Contains(fields, "scene_image") || !slices.Contains(fields, "style_image") {
			t.Fatalf("kling declares %v, want scene_image and style_image", fields)
		}
	})
}

// Kling Image 4.0's long image (api/image/4-0/long-image-generation, read 2026-12-01): one image
// per request on POST /long-image-generation/kling-4.0, a skill, each skill's own inputs.
func TestKlingLongImageCreate(t *testing.T) {
	cases := []struct {
		name        string
		params      *schemas.ImageGenerationParameters
		want        string
		skill, size string
		length      string
		inputs      int
	}{
		{
			name: "an ecommerce detail page with two references at 2K",
			params: &schemas.ImageGenerationParameters{
				Resolution:     "2K",
				InputImages:    []string{"https://example.test/product.png", "data:image/png;base64,iVBORw0KGgo="},
				LongImageSkill: schemas.Ptr("ecommerce"), LongImageLength: schemas.Ptr("long"),
				ExtraParams: map[string]any{"resolution": "2K"},
			},
			want: `{"contents":[{"type":"prompt","text":"a red fox in the snow, @image_1 as the style"},` +
				`{"type":"refer_image","url":"https://example.test/product.png","id":"image_1"},` +
				`{"type":"refer_image","url":"iVBORw0KGgo=","id":"image_2"}],` +
				`"settings":{"skill":"ecommerce","length":"long","resolution":"2k"},` +
				`"options":{"callback_url":"https://hooks.tokun.sh/v/` + klingReferenceID + `","external_task_id":"` + klingReferenceID + `"}}`,
			skill: "ecommerce", length: "long", size: "2K", inputs: 2,
		},
		{
			name: "an ecommerce detail page with no length is sent and billed as medium, at the default tier",
			params: &schemas.ImageGenerationParameters{
				InputImages: []string{"https://example.test/product.png"}, LongImageSkill: schemas.Ptr("ecommerce"),
			},
			want: `{"contents":[{"type":"prompt","text":"a red fox in the snow, @image_1 as the style"},` +
				`{"type":"refer_image","url":"https://example.test/product.png","id":"image_1"}],` +
				`"settings":{"skill":"ecommerce","length":"medium"},` +
				`"options":{"callback_url":"https://hooks.tokun.sh/v/` + klingReferenceID + `","external_task_id":"` + klingReferenceID + `"}}`,
			skill: "ecommerce", length: "medium", size: "1K", inputs: 1,
		},
		{
			name: "a webpage design with a style and a subject reference",
			params: &schemas.ImageGenerationParameters{
				LongImageSkill: schemas.Ptr("webpage"),
				StyleImage:     schemas.Ptr("https://example.test/style.png"), SubjectImage: schemas.Ptr("data:image/png;base64,c3ViamVjdA=="),
				ExtraParams: map[string]any{"watermark": false},
			},
			want: `{"contents":[{"type":"prompt","text":"a red fox in the snow, @image_1 as the style"},` +
				`{"type":"style_refer_image","url":"https://example.test/style.png","id":"style_image"},` +
				`{"type":"subject_refer_image","url":"c3ViamVjdA==","id":"subject_image"}],` +
				`"settings":{"skill":"webpage"},` +
				`"options":{"callback_url":"https://hooks.tokun.sh/v/` + klingReferenceID + `","external_task_id":"` + klingReferenceID + `","watermark_info":{"enabled":false}}}`,
			skill: "webpage", size: "1K", inputs: 2,
		},
		{
			name:   "a request with no skill is sent and billed as a webpage design",
			params: &schemas.ImageGenerationParameters{StyleImage: schemas.Ptr("https://example.test/style.png")},
			want: `{"contents":[{"type":"prompt","text":"a red fox in the snow, @image_1 as the style"},` +
				`{"type":"style_refer_image","url":"https://example.test/style.png","id":"style_image"}],` +
				`"settings":{"skill":"webpage"},` +
				`"options":{"callback_url":"https://hooks.tokun.sh/v/` + klingReferenceID + `","external_task_id":"` + klingReferenceID + `"}}`,
			skill: "webpage", size: "1K", inputs: 1,
		},
		{
			name:   "a text-only webpage design at 2K",
			params: &schemas.ImageGenerationParameters{N: schemas.Ptr(1), Resolution: "2K", LongImageSkill: schemas.Ptr("webpage"), ExtraParams: map[string]any{"resolution": "2K"}},
			want: `{"contents":[{"type":"prompt","text":"a red fox in the snow, @image_1 as the style"}],"settings":{"skill":"webpage","resolution":"2k"},` +
				`"options":{"callback_url":"https://hooks.tokun.sh/v/` + klingReferenceID + `","external_task_id":"` + klingReferenceID + `"}}`,
			skill: "webpage", size: "2K",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider, captured := newMockKling(t, nil, http.StatusOK, image40CreateBody)
			task, bifrostErr := provider.ImageGenerationTask(testContext(t), testKey(), imageTaskRequest("kling-image-4.0-long", tc.params))
			if bifrostErr != nil {
				t.Fatalf("ImageGenerationTask: %+v", bifrostErr.Error)
			}
			req := onlyRequest(t, captured)
			if req.method != http.MethodPost || req.path != "/long-image-generation/kling-4.0" || req.auth != "Bearer test-key" {
				t.Fatalf("upstream = %s %s (%s), want POST /long-image-generation/kling-4.0 with the Bearer key", req.method, req.path, req.auth)
			}
			jsonEqual(t, string(req.body), tc.want)
			if task.ID != klingImageTaskID+"%7Ckling-image-4.0-long%7C1:kling" {
				t.Fatalf("task id = %q, want one image of kling-image-4.0-long", task.ID)
			}
			if task.BilledImages != 1 || task.BilledInputImages != tc.inputs {
				t.Fatalf("billed images %d, inputs %d; want 1 and %d", task.BilledImages, task.BilledInputImages, tc.inputs)
			}
			p := task.BilledParameters
			if p == nil || p.LongImageSkill != tc.skill || p.LongImageLength != tc.length || p.Resolution != tc.size {
				t.Fatalf("billed parameters = %+v, want skill %s, length %q, resolution %s", p, tc.skill, tc.length, tc.size)
			}
		})
	}

	t.Run("a long image task is queried by task id on the new API", func(t *testing.T) {
		provider, captured := newMockKling(t, nil, http.StatusOK, image40QueryBody)
		task, bifrostErr := provider.ImageTaskRetrieve(testContext(t), testKey(), &schemas.BifrostImageTaskRetrieveRequest{
			Provider: schemas.Kling, ID: klingImageTaskID + "%7Ckling-image-4.0-long%7C1:kling",
		})
		if bifrostErr != nil {
			t.Fatalf("ImageTaskRetrieve: %+v", bifrostErr.Error)
		}
		if req := onlyRequest(t, captured); req.path != "/tasks" || req.query != "task_ids="+klingImageTaskID {
			t.Fatalf("upstream = %s?%s, want /tasks?task_ids=%s", req.path, req.query, klingImageTaskID)
		}
		if task.Status != schemas.VideoStatusCompleted || task.Model != "kling-image-4.0-long" || len(task.Data) == 0 {
			t.Fatalf("task = %+v, want completed with its image", task)
		}
	})
}

func TestKlingLongImageRefusals(t *testing.T) {
	product := []string{"https://example.test/product.png"}
	ecommerce, webpage := schemas.Ptr("ecommerce"), schemas.Ptr("webpage")
	cases := []struct {
		name, model, param string
		params             *schemas.ImageGenerationParameters
	}{
		{"reference images with no skill, which is a webpage", "kling-image-4.0-long", "input_images", &schemas.ImageGenerationParameters{InputImages: product}},
		{"an empty skill", "kling-image-4.0-long", "long_image_skill", &schemas.ImageGenerationParameters{LongImageSkill: schemas.Ptr(" ")}},
		{"an unknown skill", "kling-image-4.0-long", "long_image_skill", &schemas.ImageGenerationParameters{LongImageSkill: schemas.Ptr("poster")}},
		{"ecommerce with no reference image", "kling-image-4.0-long", "input_images", &schemas.ImageGenerationParameters{LongImageSkill: ecommerce}},
		{"ecommerce with four reference images", "kling-image-4.0-long", "input_images", &schemas.ImageGenerationParameters{
			LongImageSkill: ecommerce, InputImages: []string{"a", "b", "c", "d"},
		}},
		{"ecommerce with a style image", "kling-image-4.0-long", "style_image", &schemas.ImageGenerationParameters{
			LongImageSkill: ecommerce, InputImages: product, StyleImage: schemas.Ptr("https://example.test/s.png"),
		}},
		{"ecommerce with a subject image", "kling-image-4.0-long", "subject_image", &schemas.ImageGenerationParameters{
			LongImageSkill: ecommerce, InputImages: product, SubjectImage: schemas.Ptr("https://example.test/s.png"),
		}},
		{"an unknown length", "kling-image-4.0-long", "long_image_length", &schemas.ImageGenerationParameters{
			LongImageSkill: ecommerce, InputImages: product, LongImageLength: schemas.Ptr("huge"),
		}},
		{"a length on a webpage", "kling-image-4.0-long", "long_image_length", &schemas.ImageGenerationParameters{
			LongImageSkill: webpage, LongImageLength: schemas.Ptr("short"),
		}},
		{"reference images on a webpage", "kling-image-4.0-long", "input_images", &schemas.ImageGenerationParameters{
			LongImageSkill: webpage, InputImages: product,
		}},
		{"n of 2", "kling-image-4.0-long", "n", &schemas.ImageGenerationParameters{LongImageSkill: webpage, N: schemas.Ptr(2)}},
		{"an aspect ratio", "kling-image-4.0-long", "aspect_ratio", &schemas.ImageGenerationParameters{LongImageSkill: webpage, AspectRatio: schemas.Ptr("9:16")}},
		{"4K", "kling-image-4.0-long", "resolution", &schemas.ImageGenerationParameters{LongImageSkill: webpage, Resolution: "4K"}},
		{"a series", "kling-image-4.0-long", "series_amount", &schemas.ImageGenerationParameters{LongImageSkill: webpage, ExtraParams: map[string]any{"series_amount": float64(3)}}},
		{"elements", "kling-image-4.0-long", "element_ids", &schemas.ImageGenerationParameters{LongImageSkill: webpage, ExtraParams: map[string]any{"element_ids": []any{"e1"}}}},
		{"a scene image", "kling-image-4.0-long", "scene_image", &schemas.ImageGenerationParameters{LongImageSkill: webpage, SceneImage: schemas.Ptr("https://example.test/s.png")}},
		{"a negative prompt", "kling-image-4.0-long", "negative_prompt", &schemas.ImageGenerationParameters{LongImageSkill: webpage, NegativePrompt: schemas.Ptr("blurry")}},
		{"a skill on Image 4.0", "kling-image-4.0", "long_image_skill", &schemas.ImageGenerationParameters{LongImageSkill: webpage}},
		{"a length on Image 3.0", "kling-image-v3", "long_image_length", &schemas.ImageGenerationParameters{LongImageLength: schemas.Ptr("short")}},
		{"a subject image on Image 2.1", "kling-image-v2-1", "subject_image", &schemas.ImageGenerationParameters{
			InputImages: []string{"https://example.test/a.png", "https://example.test/b.png"}, SubjectImage: schemas.Ptr("https://example.test/s.png"),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider, captured := newMockKling(t, nil, http.StatusOK, image40CreateBody)
			_, bifrostErr := provider.ImageGenerationTask(testContext(t), testKey(), imageTaskRequest(tc.model, tc.params))
			assertRefusal(t, bifrostErr, schemas.ErrorTypeCallerUnsupportedParameter, tc.param)
			if n := len(captured()); n != 0 {
				t.Fatalf("upstream calls = %d, want 0 for a refused request", n)
			}
		})
	}

	t.Run("core refuses the long image fields for a provider that does not declare them", func(t *testing.T) {
		for field, params := range map[string]*schemas.ImageGenerationParameters{
			"long_image_skill":  {LongImageSkill: webpage},
			"long_image_length": {LongImageLength: schemas.Ptr("short")},
			"subject_image":     {SubjectImage: schemas.Ptr("https://example.test/s.png")},
		} {
			req := &schemas.BifrostRequest{RequestType: schemas.ImageGenerationRequest, ImageGenerationRequest: imageTaskRequest("gpt-image-1.5", params)}
			err := schemas.CheckDeclaredUnifiedFields(struct{}{}, req)
			if err == nil || err.Error == nil || err.Error.Param != field {
				t.Fatalf("%s: %+v, want caller_unsupported_parameter naming it", field, err)
			}
		}
		provider, _ := newMockKling(t, nil, http.StatusOK, image40CreateBody)
		fields, _ := provider.SupportedUnifiedFields(schemas.ImageGenerationTaskRequest)
		for _, field := range []string{"long_image_skill", "long_image_length", "subject_image", "style_image"} {
			if !slices.Contains(fields, field) {
				t.Fatalf("kling declares %v, want %s", fields, field)
			}
		}
	})
}

func BenchmarkToKlingImageGenerationRequest(b *testing.B) {
	request := imageTaskRequest("kling-image-4.0", &schemas.ImageGenerationParameters{
		N: schemas.Ptr(4), Resolution: "4K", AspectRatio: schemas.Ptr("16:9"),
		InputImages: []string{"https://example.test/a.png"}, ExtraParams: map[string]any{"resolution": "4K", "element_ids": []any{"e1"}},
	})
	b.ReportAllocs()
	for b.Loop() {
		if _, err := kling.ToKlingImageGenerationRequest(request); err != nil {
			b.Fatal(err)
		}
	}
}

// The long image converter (TXE-9319): an ecommerce page with two references, and a webpage design
// with a style and a subject image.
func BenchmarkToKlingLongImageGenerationRequest(b *testing.B) {
	requests := map[string]*schemas.BifrostImageGenerationRequest{
		"ecommerce": imageTaskRequest("kling-image-4.0-long", &schemas.ImageGenerationParameters{
			Resolution: "2K", LongImageSkill: schemas.Ptr("ecommerce"), LongImageLength: schemas.Ptr("long"),
			InputImages: []string{"https://example.test/a.png", "https://example.test/b.png"}, ExtraParams: map[string]any{"resolution": "2K"},
		}),
		"webpage": imageTaskRequest("kling-image-4.0-long", &schemas.ImageGenerationParameters{
			LongImageSkill: schemas.Ptr("webpage"),
			StyleImage:     schemas.Ptr("https://example.test/s.png"), SubjectImage: schemas.Ptr("https://example.test/p.png"),
		}),
	}
	for name, request := range requests {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := kling.ToKlingImageGenerationRequest(request); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkKlingLongImageTaskRoundTrip(b *testing.B) {
	provider, _ := newMockKling(b, nil, http.StatusOK, image40CreateBody)
	request := imageTaskRequest("kling-image-4.0-long", &schemas.ImageGenerationParameters{
		LongImageSkill: schemas.Ptr("ecommerce"), InputImages: []string{"https://example.test/a.png"},
	})
	key := testKey()
	b.ReportAllocs()
	for b.Loop() {
		if _, bifrostErr := provider.ImageGenerationTask(testContext(b), key, request); bifrostErr != nil {
			b.Fatal(bifrostErr.Error.Message)
		}
	}
}

func BenchmarkKlingImageTaskRoundTrip(b *testing.B) {
	provider, _ := newMockKling(b, nil, http.StatusOK, image40CreateBody)
	request := imageTaskRequest("kling-image-4.0", &schemas.ImageGenerationParameters{N: schemas.Ptr(2), Resolution: "2K"})
	key := testKey()
	b.ReportAllocs()
	for b.Loop() {
		if _, bifrostErr := provider.ImageGenerationTask(testContext(b), key, request); bifrostErr != nil {
			b.Fatal(bifrostErr.Error.Message)
		}
	}
}
