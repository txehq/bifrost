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
