package byteplus

import (
	"net/http"

	providerUtils "github.com/capsohq/bifrost/core/providers/utils"
	schemas "github.com/capsohq/bifrost/core/schemas"
	"github.com/valyala/fasthttp"
)

// ArkImageAPI is Seedream's image API on an Ark host: generation and edit, both on
// /images/generations, with the request and the answer read through this package's converters
// (fork, TXE-10000). BytePlus, VolcEngine and ModelArk serve the same API on different hosts, so
// all three use it, as they use ArkVideoAPI for Seedance.
type ArkImageAPI struct {
	// Client sends every call.
	Client *fasthttp.Client
	// NetworkConfig supplies the base URL and the extra headers.
	NetworkConfig schemas.NetworkConfig
	// ImagesPath is the generation endpoint under the base URL, through request_path_overrides like
	// every other call: /api/v3/images/generations on a bare host, or /images/generations on a base
	// URL that already ends in /api/v3.
	ImagesPath string
	// SendBackRawRequest and SendBackRawResponse are the request's resolved raw settings.
	SendBackRawRequest  bool
	SendBackRawResponse bool
}

// Generate performs a Seedream image generation. Extra params pass through so Seedream-only
// fields such as background reach the wire.
func (api *ArkImageAPI) Generate(ctx *schemas.BifrostContext, key schemas.Key, request *schemas.BifrostImageGenerationRequest) (*schemas.BifrostImageGenerationResponse, *schemas.BifrostError) {
	if request.Params != nil {
		if bifrostErr := ValidateBytePlusImageParams(request.Params, nil, len(request.Params.InputImages)); bifrostErr != nil {
			return nil, bifrostErr
		}
	}
	ctx.SetValue(schemas.BifrostContextKeyPassthroughExtraParams, true)
	jsonData, bifrostErr := providerUtils.CheckContextAndGetRequestBody(
		ctx,
		request,
		func() (providerUtils.RequestBodyWithExtraParams, error) {
			return ToBytePlusImageGenerationRequest(request)
		})
	if bifrostErr != nil {
		return nil, bifrostErr
	}
	return api.do(ctx, key, jsonData, request.Model)
}

// Edit performs a Seedream image-to-image request. Seedream edits through the same
// /images/generations endpoint, with the source images sent as reference images.
func (api *ArkImageAPI) Edit(ctx *schemas.BifrostContext, key schemas.Key, request *schemas.BifrostImageEditRequest) (*schemas.BifrostImageGenerationResponse, *schemas.BifrostError) {
	if request.Params != nil {
		if bifrostErr := ValidateBytePlusImageParams(nil, request.Params, bytePlusEditReferenceCount(request)); bifrostErr != nil {
			return nil, bifrostErr
		}
	}
	ctx.SetValue(schemas.BifrostContextKeyPassthroughExtraParams, true)
	jsonData, bifrostErr := providerUtils.CheckContextAndGetRequestBody(
		ctx,
		request,
		func() (providerUtils.RequestBodyWithExtraParams, error) {
			return ToBytePlusImageEditRequest(request)
		})
	if bifrostErr != nil {
		return nil, bifrostErr
	}
	return api.do(ctx, key, jsonData, request.Model)
}

// do posts a Seedream body and converts the answer.
func (api *ArkImageAPI) do(ctx *schemas.BifrostContext, key schemas.Key, jsonData []byte, model string) (*schemas.BifrostImageGenerationResponse, *schemas.BifrostError) {
	body, latency, bifrostErr := doArkRequest(ctx, api.Client, api.NetworkConfig, key, http.MethodPost, api.ImagesPath, "", jsonData, api.SendBackRawRequest, api.SendBackRawResponse)
	if bifrostErr != nil {
		return nil, MarkBytePlusContentFilterError(bifrostErr)
	}

	var bytePlusResp BytePlusImageGenerationResponse
	rawRequest, rawResponse, bifrostErr := providerUtils.HandleProviderResponseCtx(ctx, body, &bytePlusResp, jsonData, api.SendBackRawRequest, api.SendBackRawResponse)
	if bifrostErr != nil {
		return nil, providerUtils.SetErrorLatency(bifrostErr, latency)
	}

	bifrostResp, bifrostErr := ToBifrostImageGenerationResponse(&bytePlusResp, model)
	if bifrostErr != nil {
		return nil, providerUtils.EnrichError(ctx, bifrostErr, jsonData, body, api.SendBackRawRequest, api.SendBackRawResponse, latency)
	}
	bifrostResp.ExtraFields.Latency = latency.Milliseconds()
	if api.SendBackRawRequest {
		bifrostResp.ExtraFields.RawRequest = rawRequest
	}
	if api.SendBackRawResponse {
		bifrostResp.ExtraFields.RawResponse = rawResponse
	}
	return bifrostResp, nil
}
