package datasheet

import (
	"github.com/capsohq/bifrost/core/schemas"
	configstoreTables "github.com/capsohq/bifrost/framework/configstore/tables"
)

// forkRow is a pricing row the fork publishes for a model the upstream datasheet has no row for
// in that mode (fork, TXE-9111). It joins the parsed datasheet at sync (datasheetRows) only while
// upstream has no row of the same model, provider and mode, so a row upstream later publishes
// replaces it. TestForkRowsAreMissingUpstream fails once the committed upstream snapshot carries
// one of them, so it is removed instead of left behind. Operator pricing overrides patch a fork
// row like any other.
type forkRow struct {
	model string
	entry Entry // Provider and Mode name where the row is filed
	// proxyName marks a model name only a proxy serves, filed under the provider the proxy is
	// configured as. Such a row prices requests but never joins the provider's model list
	// (rebuildDatasheetViewUnsafe), so a deployment that calls the vendor itself is not offered
	// a name the vendor refuses.
	proxyName bool
	evidence  string // the source, the date it was read, and why upstream's rows do not cover it
}

// forkRows is every pricing row the fork adds to the upstream datasheet.
var forkRows = []forkRow{
	{
		model: "gemini-omni-1.2-flash",
		entry: Entry{BaseModel: "gemini-omni-1.2-flash", Provider: "gemini", Mode: "video_generation", Options: Options{
			InputCostPerToken:       schemas.Ptr(1.5e-06),
			OutputCostPerVideoToken: schemas.Ptr(1.2e-05),
		}},
		evidence: "TXE-9111. aistudio.google.com/docs/pricing and /docs/omni, read 2026-11-30: Gemini Omni Flash 1.2 input $1.50 per 1M tokens, video output $12.00 per 1M tokens; cloud.google.com/vertex-ai/generative-ai/pricing says the output video tokens include audio. Upstream files the model in chat mode only, and a video create is priced in video_generation mode.",
	},
	{
		model: "dreamina-seedance-2-5-flash-261115",
		entry: Entry{BaseModel: "dreamina-seedance-2-5-flash", Provider: "byteplus", Mode: "video_generation", Options: Options{
			OutputCostPerVideoToken: schemas.Ptr(7e-06),
		}},
		evidence: "TXE-9111. ai.byteplus.com/ark/region:ap-southeast-1/docs/model-pricing.md, read 2026-11-30: dreamina-seedance-2-5-flash-261115, 480p and 720p, $7.0 per 1M tokens for input without video ($4.3 with video; a row carries one video token rate, as upstream's Seedance rows do). Upstream has no row for the model.",
	},
	{
		model: "jimeng-video-seedance-2.5-flash",
		entry: Entry{BaseModel: "dreamina-seedance-2-5-flash", Provider: "byteplus", Mode: "video_generation", Options: Options{
			OutputCostPerVideoToken: schemas.Ptr(7e-06),
		}},
		proxyName: true,
		evidence:  "TXE-9111. The Jimeng proxy serves Seedance 2.5 Flash under this name on BytePlus's video API, so a deployment configures the proxy as its byteplus provider (txe sitecatalog fliq.json upstream_model). Priced as dreamina-seedance-2-5-flash-261115: ai.byteplus.com/ark/region:ap-southeast-1/docs/model-pricing.md, read 2026-11-30, $7.0 per 1M tokens.",
	},
	{
		model: "dola-seedream-5-5-261028",
		entry: Entry{BaseModel: "dola-seedream-5-5", Provider: "byteplus", Mode: "image_generation", Options: Options{
			OutputCostPerImage:   schemas.Ptr(0.035),
			OutputCostPerImage1K: schemas.Ptr(0.02),
			OutputCostPerImage2K: schemas.Ptr(0.035),
			OutputCostPerImage4K: schemas.Ptr(0.079),
			InputCostPerImage:    schemas.Ptr(0.008),
		}},
		evidence: "TXE-10000. Seedream 5.5 on BytePlus, which fliq's official-API fallback buys on the modelark provider (datasheetProviderNames). ai.byteplus.com/ark/region:ap-southeast-1/docs/model-pricing.md, read 2026-12-04: $0.020 an image up to 2,601,123.84 pixels, $0.035 up to 4,624,220.16, $0.079 up to 8,294,400; $0.008 an input image. Upstream files the model under volcengine only.",
	},
	{
		model: "jimeng-image-5.5",
		entry: Entry{BaseModel: "dola-seedream-5-5", Provider: "jimeng", Mode: "image_generation", Options: Options{
			OutputCostPerImage:   schemas.Ptr(0.035),
			OutputCostPerImage1K: schemas.Ptr(0.02),
			OutputCostPerImage2K: schemas.Ptr(0.035),
			OutputCostPerImage4K: schemas.Ptr(0.079),
			InputCostPerImage:    schemas.Ptr(0.008),
		}},
		proxyName: true,
		evidence:  "TXE-9111. The Jimeng proxy's name for Seedream 5.5 (dola-seedream-5-5-261028) on its image endpoint, configured as a custom provider named jimeng (txe tokun/runbooks/multimodal/provider-config.md). ai.byteplus.com/ark/region:ap-southeast-1/docs/model-pricing.md, read 2026-11-30: $0.020 an image up to 2,601,123.84 pixels, $0.035 up to 4,624,220.16, $0.079 up to 8,294,400; $0.008 an input image.",
	},
	{
		model: "jimeng-image-5.0-pro",
		entry: Entry{BaseModel: "dola-seedream-5-0-pro", Provider: "jimeng", Mode: "image_generation", Options: Options{
			OutputCostPerImage:   schemas.Ptr(0.09),
			OutputCostPerImage1K: schemas.Ptr(0.045),
			OutputCostPerImage2K: schemas.Ptr(0.09),
			InputCostPerImage:    schemas.Ptr(0.003),
			FreeInputImages:      schemas.Ptr(1.0),
		}},
		proxyName: true,
		evidence:  "TXE-9111. The Jimeng proxy's name for Seedream 5.0 Pro (dola-seedream-5-0-pro-260628). ai.byteplus.com/ark/region:ap-southeast-1/docs/model-pricing.md, read 2026-11-30: single-image generation $0.045 up to 2.61 million pixels (1.5K or lower), $0.09 above; first input image free, $0.003 from the second.",
	},
	{
		model: "jimeng-image-5.0-flash",
		entry: Entry{BaseModel: "dola-seedream-5-0-flash", Provider: "jimeng", Mode: "image_generation", Options: Options{
			OutputCostPerImage: schemas.Ptr(0.018),
		}},
		proxyName: true,
		evidence:  "TXE-9111. The Jimeng proxy's name for Seedream 5.0 Flash (dola-seedream-5-0-flash-260915). ai.byteplus.com/ark/region:ap-southeast-1/docs/model-pricing.md, read 2026-11-30: $0.018 an image, input images free.",
	},
	{
		model: "jimeng-image-5.0-lite",
		entry: Entry{BaseModel: "seedream-5-0-lite", Provider: "jimeng", Mode: "image_generation", Options: Options{
			OutputCostPerImage: schemas.Ptr(0.035),
		}},
		proxyName: true,
		evidence:  "TXE-9111. The Jimeng proxy's name for Seedream 5.0 Lite (seedream-5-0-lite-260128). ai.byteplus.com/ark/region:ap-southeast-1/docs/model-pricing.md, read 2026-11-30: $0.035 an image, input images free.",
	},
	klingVideoRow("kling-4.0", Options{
		OutputCostPerVideoPerSecond720p: schemas.Ptr(0.157), OutputCostPerVideoPerSecond1080p: schemas.Ptr(0.235), OutputCostPerVideoPerSecond4k: schemas.Ptr(0.549),
		OutputCostPerVideoPerSecond720pVideoIn: schemas.Ptr(0.094), OutputCostPerVideoPerSecond1080pVideoIn: schemas.Ptr(0.141), OutputCostPerVideoPerSecond4kVideoIn: schemas.Ptr(0.329),
		OutputCostPerVideoPerSecond1080pHDR: schemas.Ptr(0.047), OutputCostPerVideoPerSecond4kHDR: schemas.Ptr(0.078),
		InputVideoMinimumBilledSecondsPerOutputSecond: schemas.Ptr(1.0),
	}, "Kling 4.0: $0.157/$0.235/$0.549 a second at 720p/1080p/4K; with an input video $0.094/$0.141/$0.329 a second for the output × 2 when the input is no longer than the output, else for input + output; HDR $0.047/$0.078 more a second of output at 1080p/4K."),
	klingVideoRow("kling-4.0-flash", Options{
		OutputCostPerVideoPerSecond720p: schemas.Ptr(0.094), OutputCostPerVideoPerSecond720pVideoIn: schemas.Ptr(0.063),
		InputVideoMinimumBilledSecondsPerOutputSecond: schemas.Ptr(1.0),
	}, "Kling 4.0 Flash: 720p only, $0.094 a second; with an input video $0.063 a second billed as Kling 4.0's."),
	klingVideoRow("kling-3.0-turbo", Options{
		OutputCostPerVideoPerSecond720p: schemas.Ptr(0.112), OutputCostPerVideoPerSecond1080p: schemas.Ptr(0.14),
	}, "Kling 3.0 Turbo: with native audio, its only price, $0.112/$0.14 a second at 720p/1080p."),
	klingVideoRow("kling-3.0", Options{
		OutputCostPerVideoPerSecond720p: schemas.Ptr(0.084), OutputCostPerVideoPerSecond1080p: schemas.Ptr(0.112), OutputCostPerVideoPerSecond4k: schemas.Ptr(0.42),
		OutputCostPerVideoPerSecond720pAudio: schemas.Ptr(0.126), OutputCostPerVideoPerSecond1080pAudio: schemas.Ptr(0.168), OutputCostPerVideoPerSecond4kAudio: schemas.Ptr(0.42),
	}, "Kling 3.0: $0.084/$0.112/$0.42 a second at 720p/1080p/4K without native audio, $0.126/$0.168/$0.42 with."),
	klingVideoRow("kling-3.0-omni", Options{
		OutputCostPerVideoPerSecond720p: schemas.Ptr(0.084), OutputCostPerVideoPerSecond1080p: schemas.Ptr(0.112), OutputCostPerVideoPerSecond4k: schemas.Ptr(0.42),
		OutputCostPerVideoPerSecond720pAudio: schemas.Ptr(0.112), OutputCostPerVideoPerSecond1080pAudio: schemas.Ptr(0.14), OutputCostPerVideoPerSecond4kAudio: schemas.Ptr(0.42),
		OutputCostPerVideoPerSecond720pVideoIn: schemas.Ptr(0.126), OutputCostPerVideoPerSecond1080pVideoIn: schemas.Ptr(0.168), OutputCostPerVideoPerSecond4kVideoIn: schemas.Ptr(0.42),
	}, "Kling 3.0 Omni: no reference video and no native audio $0.084/$0.112/$0.42 a second at 720p/1080p/4K, with native audio $0.112/$0.14/$0.42, with a reference video (no native audio) $0.126/$0.168/$0.42."),
	klingVideoRow("kling-o1", Options{
		OutputCostPerVideoPerSecond720p: schemas.Ptr(0.084), OutputCostPerVideoPerSecond1080p: schemas.Ptr(0.112),
		OutputCostPerVideoPerSecond720pVideoIn: schemas.Ptr(0.126), OutputCostPerVideoPerSecond1080pVideoIn: schemas.Ptr(0.168),
	}, "Kling O1: $0.084/$0.112 a second at 720p/1080p, with a reference video $0.126/$0.168."),
	klingVideoRow("kling-2.6", Options{
		OutputCostPerVideoPerSecond720p: schemas.Ptr(0.042), OutputCostPerVideoPerSecond1080p: schemas.Ptr(0.07),
		OutputCostPerVideoPerSecond1080pAudio: schemas.Ptr(0.14), OutputCostPerVideoPerSecond1080pAudioVoice: schemas.Ptr(0.168),
	}, "Kling 2.6: $0.042/$0.07 a second at 720p/1080p without native audio; native audio is 1080p only, $0.14 a second, $0.168 with a voice reference."),
	klingVideoRow("kling-2.5-turbo", Options{
		OutputCostPerVideoPerSecond720p: schemas.Ptr(0.042), OutputCostPerVideoPerSecond1080p: schemas.Ptr(0.07),
	}, "Kling 2.5 Turbo: $0.042/$0.07 a second at 720p/1080p."),
	// Kling's image models, under the caller names the kling provider serves on the image task
	// routes (TXE-9122, research TXE-9104 §6.3). An image task create is priced in image_generation
	// mode, and an edit task create falls back to it. Upstream has no row under kling.
	{
		model: "kling-image-4.0",
		entry: Entry{BaseModel: "kling-image-4.0", Provider: "kling", Mode: "image_generation", Options: Options{
			InputCostPerImage:    schemas.Ptr(0.003),
			OutputCostPerImage2K: schemas.Ptr(0.063),
			OutputCostPerImage4K: schemas.Ptr(0.094),
			OutputCostPerImage8K: schemas.Ptr(0.157),
		}},
		evidence: "TXE-9122. kling.ai/document-api/pricing/base/image, Balance view, read 2026-11-30: Kling Image 4.0, single images and series alike, $0.063 an image at 2K, $0.094 at 4K, $0.157 at 8K, and $0.003 for each reference image or element.",
	},
	{
		model: "kling-image-4.0-long",
		entry: Entry{BaseModel: "kling-image-4.0-long", Provider: "kling", Mode: "image_generation", Options: Options{
			OutputCostPerImageWebpage1K:         schemas.Ptr(0.549),
			OutputCostPerImageWebpage2K:         schemas.Ptr(0.596),
			OutputCostPerImageEcommerceShort1K:  schemas.Ptr(0.235),
			OutputCostPerImageEcommerceShort2K:  schemas.Ptr(0.282),
			OutputCostPerImageEcommerceMedium1K: schemas.Ptr(0.470),
			OutputCostPerImageEcommerceMedium2K: schemas.Ptr(0.549),
			OutputCostPerImageEcommerceLong1K:   schemas.Ptr(0.784),
			OutputCostPerImageEcommerceLong2K:   schemas.Ptr(0.862),
		}},
		evidence: "TXE-9319. kling.ai/document-api/pricing/base/image, Balance view, read 2026-11-30: Kling Image 4.0 long image, one image per request; webpage design $0.549 at 1K, $0.596 at 2K; ecommerce detail page short $0.235/$0.282, medium $0.470/$0.549, long $0.784/$0.862 at 1K/2K.",
	},
	{
		model: "kling-image-v3",
		entry: Entry{BaseModel: "kling-image-v3", Provider: "kling", Mode: "image_generation", Options: Options{
			OutputCostPerImage: schemas.Ptr(0.028),
		}},
		evidence: "TXE-9122. kling.ai/document-api/pricing/base/image, Balance view, read 2026-11-30: Kling Image 3.0, text-to-image and image-to-image, $0.028 an image at 1K and 2K.",
	},
	{
		model: "kling-image-v3-omni",
		entry: Entry{BaseModel: "kling-image-v3-omni", Provider: "kling", Mode: "image_generation", Options: Options{
			OutputCostPerImage1K: schemas.Ptr(0.028),
			OutputCostPerImage2K: schemas.Ptr(0.028),
			OutputCostPerImage4K: schemas.Ptr(0.056),
		}},
		evidence: "TXE-9122. kling.ai/document-api/pricing/base/image, Balance view, read 2026-11-30: Kling Image 3.0 Omni $0.028 an image at 1K and 2K, $0.056 at 4K.",
	},
	{
		model: "kling-image-o1",
		entry: Entry{BaseModel: "kling-image-o1", Provider: "kling", Mode: "image_generation", Options: Options{
			OutputCostPerImage: schemas.Ptr(0.028),
		}},
		evidence: "TXE-9122. kling.ai/document-api/pricing/base/image, Balance view, read 2026-11-30: Kling Image O1, text-to-image and image-to-image, $0.028 an image at 1K and 2K.",
	},
	{
		model: "kling-image-v2-1",
		entry: Entry{BaseModel: "kling-image-v2-1", Provider: "kling", Mode: "image_generation", Options: Options{
			OutputCostPerImage:                        schemas.Ptr(0.014),
			OutputCostPerImageWithInputImages:         schemas.Ptr(0.028),
			OutputCostPerImageWithMultipleInputImages: schemas.Ptr(0.056),
		}},
		evidence: "TXE-9122. kling.ai/document-api/pricing/base/image, Balance view, read 2026-11-30: Kling Image 2.1 text-to-image $0.014 an image, image-to-image $0.028 an image, multi-image to image $0.056 an image, at 1K and 2K.",
	},
}

// klingVideoRow is the row of one Kling video model on the kling provider (fork, TXE-9110), at the
// retail dollars of Kling's pricing page in the Balance view. Kling's task object reports no size: a
// job that names no resolution is banded at the model's default tier (schemas.DefaultVideoResolution).
func klingVideoRow(model string, options Options, prices string) forkRow {
	return forkRow{
		model: model,
		entry: Entry{BaseModel: model, Provider: string(schemas.Kling), Mode: "video_generation", Options: options},
		evidence: "TXE-9110. kling.ai/document-api/pricing/base/video (Balance view), read 2026-11-30 (research TXE-9104 §4.3): " + prices +
			" The upstream datasheet has no row on the kling provider (research §3.3 item 9).",
	}
}

// proxyNameRows is the row key (makeKey) of every fork row a proxy alone serves, which
// rebuildDatasheetViewUnsafe leaves out of the provider model lists.
var proxyNameRows = func() map[string]struct{} {
	keys := make(map[string]struct{})
	for _, f := range forkRows {
		if f.proxyName {
			row := f.row()
			keys[makeKey(row.Model, row.Provider, row.Mode)] = struct{}{}
		}
	}
	return keys
}()

// row is the fork row as a pricing row.
func (f forkRow) row() configstoreTables.TableModelPricing {
	return convertEntryToTablePricing(f.entry.Provider+"/"+f.model, f.entry)
}

// datasheetRows converts a parsed datasheet into pricing rows, one per model, provider and mode
// (the first of any duplicates), then adds each fork row the datasheet has no row for. It returns
// the fork rows it added, as "provider/model mode".
func datasheetRows(pricingData map[string]Entry) ([]configstoreTables.TableModelPricing, []string) {
	rows := make([]configstoreTables.TableModelPricing, 0, len(pricingData)+len(forkRows))
	seen := make(map[string]struct{}, len(pricingData)+len(forkRows))
	for modelKey, entry := range pricingData {
		row := convertEntryToTablePricing(modelKey, entry)
		key := makeKey(row.Model, row.Provider, row.Mode)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		rows = append(rows, row)
	}
	var added []string
	for _, f := range forkRows {
		row := f.row()
		key := makeKey(row.Model, row.Provider, row.Mode)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		rows = append(rows, row)
		added = append(added, row.Provider+"/"+row.Model+" "+row.Mode)
	}
	return rows, added
}
