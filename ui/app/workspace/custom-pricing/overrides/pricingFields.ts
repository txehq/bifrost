import type { RequestType } from "@/lib/types/config";
import type { PricingOverrideMatchType, PricingOverridePatch } from "@/lib/types/governance";

// Shared pricing-field metadata for override editing and display.
//
// Extracted from pricingOverrideSheet.tsx so read-only consumers (e.g. the
// model-catalog detail sheet) can reuse the labels without pulling that
// component's form/mutation dependencies into their bundle.

export const REQUEST_TYPE_GROUPS = [
	{
		label: "Chat / Text / Responses",
		types: ["chat_completion", "text_completion", "responses"],
	},
	{
		label: "Embedding",
		types: ["embedding"],
	},
	{
		label: "Rerank",
		types: ["rerank"],
	},
	{
		label: "Decisions",
		types: ["decisions"],
	},
	{
		label: "Audio",
		types: ["speech", "transcription", "live"],
	},
	{
		label: "Image",
		types: ["image_generation", "image_variation", "image_edit"],
	},
	{
		label: "Video",
		types: ["video_generation", "video_remix"],
	},
	{
		label: "OCR",
		types: ["ocr"],
	},
] as const;

export const REQUEST_TYPE_OPTIONS = REQUEST_TYPE_GROUPS.flatMap((g) => g.types);

export function getRequestTypeGroup(rt: string): string | undefined {
	return REQUEST_TYPE_GROUPS.find((g) => (g.types as readonly string[]).includes(rt))?.label;
}

export const PRICING_FIELDS = [
	// Chat / Text / Responses fields
	{
		key: "input_cost_per_token",
		label: "Input / token",
		group: "chat",
		requestTypeGroups: ["chat", "embedding", "rerank", "audio", "image", "video"],
	},
	{
		key: "output_cost_per_token",
		label: "Output / token",
		group: "chat",
		requestTypeGroups: ["chat", "rerank", "audio", "image", "video"],
	},
	{
		key: "input_cost_per_token_batches",
		label: "Input / token (batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_token_batches",
		label: "Output / token (batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "input_cost_per_token_above_32k_tokens",
		label: "Input / token (>32k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_token_above_32k_tokens",
		label: "Output / token (>32k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_above_32k_tokens",
		label: "Cache read / token (>32k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_above_128k_tokens",
		label: "Cache read / token (>128k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "input_cost_per_token_above_256k_tokens",
		label: "Input / token (>256k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_token_above_256k_tokens",
		label: "Output / token (>256k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_above_256k_tokens",
		label: "Cache read / token (>256k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "input_cost_per_token_above_512k_tokens",
		label: "Input / token (>512k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_token_above_512k_tokens",
		label: "Output / token (>512k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_above_512k_tokens",
		label: "Cache read / token (>512k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "input_cost_per_token_above_100k_tokens_batches",
		label: "Input / token (>100k, batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_token_above_100k_tokens_batches",
		label: "Output / token (>100k, batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "input_cost_per_token_above_200k_tokens_batches",
		label: "Input / token (>200k, batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_token_above_200k_tokens_batches",
		label: "Output / token (>200k, batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "input_cost_per_token_above_272k_tokens_batches",
		label: "Input / token (>272k, batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_token_above_272k_tokens_batches",
		label: "Output / token (>272k, batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_batches",
		label: "Cache read / token (batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_above_100k_tokens_batches",
		label: "Cache read / token (>100k, batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_above_200k_tokens_batches",
		label: "Cache read / token (>200k, batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_above_272k_tokens_batches",
		label: "Cache read / token (>272k, batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_batches",
		label: "Cache creation / token (batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_100k_tokens_batches",
		label: "Cache creation / token (>100k, batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_272k_tokens_batches",
		label: "Cache creation / token (>272k, batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_batches_1h",
		label: "Cache creation / token (>1hr, batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_12hr_batches",
		label: "Cache creation / token (>12hr, batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_12hr_above_272k_tokens_batches",
		label: "Cache creation / token (>12hr, >272k, batch)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "input_cost_per_audio_token_batches",
		label: "Input / audio token (batch)",
		group: "audio",
		requestTypeGroups: ["audio"],
	},
	{
		key: "input_cost_per_image_token_batches",
		label: "Input / image token (batch)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_token_batches",
		label: "Output / image token (batch)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "input_cost_per_token_priority",
		label: "Input / token (priority)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_token_priority",
		label: "Output / token (priority)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "input_cost_per_token_ultrafast",
		label: "Input / token (ultrafast)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_token_ultrafast",
		label: "Output / token (ultrafast)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "input_cost_per_token_flex",
		label: "Input / token (flex)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_token_flex",
		label: "Output / token (flex)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "input_cost_per_token_decisions",
		label: "Input / token (decisions)",
		group: "chat",
		requestTypeGroups: ["decisions"],
	},
	{
		key: "output_cost_per_token_decisions",
		label: "Output / token (decisions)",
		group: "chat",
		requestTypeGroups: ["decisions"],
	},
	{
		key: "input_cost_per_token_above_272k_tokens_decisions",
		label: "Input / token (>272k, decisions)",
		group: "chat",
		requestTypeGroups: ["decisions"],
	},
	{
		key: "output_cost_per_token_above_272k_tokens_decisions",
		label: "Output / token (>272k, decisions)",
		group: "chat",
		requestTypeGroups: ["decisions"],
	},
	{
		key: "cache_read_input_token_cost_decisions",
		label: "Cache read / token (decisions)",
		group: "chat",
		requestTypeGroups: ["decisions"],
	},
	{
		key: "cache_read_input_token_cost_above_272k_tokens_decisions",
		label: "Cache read / token (>272k, decisions)",
		group: "chat",
		requestTypeGroups: ["decisions"],
	},
	{
		key: "cache_creation_input_token_cost_decisions",
		label: "Cache creation / token (decisions)",
		group: "chat",
		requestTypeGroups: ["decisions"],
	},
	{
		key: "cache_creation_input_token_cost_above_272k_tokens_decisions",
		label: "Cache creation / token (>272k, decisions)",
		group: "chat",
		requestTypeGroups: ["decisions"],
	},
	{
		key: "input_cost_per_token_above_200k_tokens_flex",
		label: "Input / token (>200k, flex)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_token_above_200k_tokens_flex",
		label: "Output / token (>200k, flex)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_above_200k_tokens_flex",
		label: "Cache read / token (>200k, flex)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_12hr",
		label: "Cache creation / token (>12hr)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_12hr_above_272k_tokens",
		label: "Cache creation / token (>12hr, >272k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_12hr_flex",
		label: "Cache creation / token (>12hr, flex)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_12hr_above_272k_tokens_flex",
		label: "Cache creation / token (>12hr, >272k, flex)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_12hr_priority",
		label: "Cache creation / token (>12hr, priority)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_12hr_above_272k_tokens_priority",
		label: "Cache creation / token (>12hr, >272k, priority)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_12hr_ultrafast",
		label: "Cache creation / token (>12hr, ultrafast)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_12hr_above_272k_tokens_ultrafast",
		label: "Cache creation / token (>12hr, >272k, ultrafast)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "input_cost_per_token_fast",
		label: "Input / token (fast)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_token_fast",
		label: "Output / token (fast)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "input_cost_per_token_above_128k_tokens",
		label: "Input / token (>128k)",
		group: "chat",
		requestTypeGroups: ["chat", "embedding", "rerank"],
	},
	{
		key: "output_cost_per_token_above_128k_tokens",
		label: "Output / token (>128k)",
		group: "chat",
		requestTypeGroups: ["chat", "rerank", "audio"],
	},
	{
		key: "input_cost_per_token_above_100k_tokens",
		label: "Input / token (>100k)",
		group: "chat",
		requestTypeGroups: ["chat", "embedding", "rerank"],
	},
	{
		key: "output_cost_per_token_above_100k_tokens",
		label: "Output / token (>100k)",
		group: "chat",
		requestTypeGroups: ["chat", "rerank", "audio"],
	},
	{
		key: "input_cost_per_token_above_200k_tokens",
		label: "Input / token (>200k)",
		group: "chat",
		requestTypeGroups: ["chat", "embedding", "rerank"],
	},
	{
		key: "input_cost_per_token_above_200k_tokens_priority",
		label: "Input / token (>200k, priority)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_token_above_200k_tokens",
		label: "Output / token (>200k)",
		group: "chat",
		requestTypeGroups: ["chat", "rerank", "audio"],
	},
	{
		key: "output_cost_per_token_above_200k_tokens_priority",
		label: "Output / token (>200k, priority)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "input_cost_per_token_above_272k_tokens",
		label: "Input / token (>272k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "input_cost_per_token_above_272k_tokens_priority",
		label: "Input / token (>272k, priority)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_token_above_272k_tokens",
		label: "Output / token (>272k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_token_above_272k_tokens_priority",
		label: "Output / token (>272k, priority)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "input_cost_per_token_flex_above_272k_tokens",
		label: "Input / token (>272k, flex)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_token_flex_above_272k_tokens",
		label: "Output / token (>272k, flex)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "input_cost_per_token_above_272k_tokens_ultrafast",
		label: "Input / token (>272k, ultrafast)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_token_above_272k_tokens_ultrafast",
		label: "Output / token (>272k, ultrafast)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost",
		label: "Cache creation / token",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost",
		label: "Cache read / token",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_200k_tokens",
		label: "Cache creation / token (>200k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_above_200k_tokens",
		label: "Cache read / token (>200k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_1hr",
		label: "Cache creation / token (>1hr)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_1hr_above_200k_tokens",
		label: "Cache creation / token (>1hr, >200k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_100k_tokens",
		label: "Cache creation / token (>100k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_above_100k_tokens",
		label: "Cache read / token (>100k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_1hr_above_100k_tokens",
		label: "Cache creation / token (>1hr, >100k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_priority",
		label: "Cache read / token (priority)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_ultrafast",
		label: "Cache read / token (ultrafast)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_flex",
		label: "Cache read / token (flex)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_fast",
		label: "Cache creation / token (fast)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_1hr_fast",
		label: "Cache creation / token (>1hr, fast)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_fast",
		label: "Cache read / token (fast)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_above_200k_tokens_priority",
		label: "Cache read / token (>200k, priority)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_above_272k_tokens",
		label: "Cache read / token (>272k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_above_272k_tokens_priority",
		label: "Cache read / token (>272k, priority)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_flex_above_272k_tokens",
		label: "Cache read / token (>272k, flex)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_read_input_token_cost_above_272k_tokens_ultrafast",
		label: "Cache read / token (>272k, ultrafast)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_priority",
		label: "Cache creation / token (priority)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_ultrafast",
		label: "Cache creation / token (ultrafast)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_flex",
		label: "Cache creation / token (flex)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_272k_tokens",
		label: "Cache creation / token (>272k)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_flex_above_272k_tokens",
		label: "Cache creation / token (>272k, flex)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_272k_tokens_ultrafast",
		label: "Cache creation / token (>272k, ultrafast)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cache_creation_input_token_cost_above_272k_tokens_priority",
		label: "Cache creation / token (>272k, priority)",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "web_search_cost_per_request",
		label: "Web search / request",
		group: "chat",
		requestTypeGroups: ["chat", "rerank"],
	},
	{
		key: "google_maps_grounding_cost_per_query",
		label: "Google Maps grounding / prompt",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "input_cost_per_query",
		label: "Rerank / query",
		group: "chat",
		requestTypeGroups: ["rerank"],
	},
	{
		key: "code_interpreter_cost_per_session",
		label: "Code interpreter / session",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	// Bedrock Guardrails, per policy unit (TXE-7365). An override on a chat or Responses model sets
	// the rates its guardrailed requests are charged; otherwise bedrock/guardrails' rates apply.
	{
		key: "guardrail_cost_per_content_policy_unit",
		label: "Guardrail / content policy unit",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "guardrail_cost_per_content_policy_image_unit",
		label: "Guardrail / image content unit",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "guardrail_cost_per_topic_policy_unit",
		label: "Guardrail / topic policy unit",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "guardrail_cost_per_word_policy_unit",
		label: "Guardrail / word policy unit",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "guardrail_cost_per_sensitive_information_policy_unit",
		label: "Guardrail / sensitive information unit",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "guardrail_cost_per_sensitive_information_policy_free_unit",
		label: "Guardrail / free sensitive information unit",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "guardrail_cost_per_contextual_grounding_policy_unit",
		label: "Guardrail / contextual grounding unit",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "guardrail_cost_per_automated_reasoning_policy_unit",
		label: "Guardrail / automated reasoning unit",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "inference_geo_us_multiplier",
		label: "Inference geo US multiplier",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "cost_per_request",
		label: "Flat fee / request",
		group: "chat",
		requestTypeGroups: ["chat", "embedding", "rerank", "audio", "image", "video", "ocr"],
	},
	{
		key: "off_peak_cost_multiplier",
		label: "Off-peak multiplier",
		group: "chat",
		requestTypeGroups: ["chat", "embedding", "rerank", "audio", "image", "video", "ocr"],
	},
	// Audio fields
	{
		key: "input_cost_per_character",
		label: "Input / character",
		group: "audio",
		requestTypeGroups: ["audio"],
	},
	{
		key: "input_cost_per_audio_token",
		label: "Input / audio token",
		group: "audio",
		requestTypeGroups: ["audio"],
	},
	{
		key: "input_cost_per_audio_token_flex",
		label: "Input / audio token (flex)",
		group: "audio",
		requestTypeGroups: ["audio"],
	},
	{
		key: "input_cost_per_audio_token_priority",
		label: "Input / audio token (priority)",
		group: "audio",
		requestTypeGroups: ["audio"],
	},
	{
		key: "input_cost_per_audio_per_second",
		label: "Input / audio second",
		group: "audio",
		requestTypeGroups: ["audio"],
	},
	{
		key: "input_cost_per_audio_per_second_above_128k_tokens",
		label: "Input / audio second (>128k)",
		group: "audio",
		requestTypeGroups: ["audio"],
	},
	{
		key: "input_cost_per_second",
		label: "Input / second",
		group: "audio",
		requestTypeGroups: ["audio", "video"],
	},
	{
		// A realtime turn is priced in the responses mode, so an override reaches it through the
		// Responses request type (TXE-7363).
		key: "input_cost_per_text_message",
		label: "Realtime text message",
		group: "chat",
		requestTypeGroups: ["chat"],
	},
	{
		key: "output_cost_per_audio_token",
		label: "Output / audio token",
		group: "audio",
		requestTypeGroups: ["audio"],
	},
	{
		key: "output_cost_per_second",
		label: "Output / second",
		group: "audio",
		requestTypeGroups: ["audio", "video"],
	},
	{
		key: "cache_creation_input_audio_token_cost",
		label: "Cache creation / audio token",
		group: "audio",
		requestTypeGroups: ["audio"],
	},
	{
		key: "cache_read_input_audio_token_cost",
		label: "Cache read / audio token",
		group: "audio",
		requestTypeGroups: ["chat", "audio"],
	},
	{
		key: "cache_read_input_audio_token_cost_flex",
		label: "Cache read / audio token (flex)",
		group: "audio",
		requestTypeGroups: ["chat", "audio"],
	},
	{
		key: "cache_read_input_audio_token_cost_priority",
		label: "Cache read / audio token (priority)",
		group: "audio",
		requestTypeGroups: ["chat", "audio"],
	},
	{
		key: "cache_read_input_audio_token_cost_batches",
		label: "Cache read / audio token (batch)",
		group: "audio",
		requestTypeGroups: ["chat", "audio"],
	},
	// Image fields
	{
		key: "input_cost_per_image_token",
		label: "Input / image token",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "input_cost_per_image",
		label: "Input / image",
		group: "image",
		requestTypeGroups: ["image", "video"],
	},
	{
		key: "input_cost_per_image_above_128k_tokens",
		label: "Input / image (>128k)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "input_cost_per_pixel",
		label: "Input / pixel",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_token",
		label: "Output / image token",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_token_priority",
		label: "Output / image token (priority)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image",
		label: "Output / image",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_pixel",
		label: "Output / pixel",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_premium_image",
		label: "Output / image (premium)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_512_and_512_pixels",
		label: "Output / image (>512px)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_512_and_512_pixels_and_premium_image",
		label: "Output / image (>512px, premium)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1024_pixels",
		label: "Output / image (>1024px)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1024_pixels_and_premium_image",
		label: "Output / image (>1024px, premium)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1536_pixels",
		label: "Output / image (>1024x1536px)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1536_and_1024_pixels",
		label: "Output / image (>1536x1024px)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_2048_and_2048_pixels",
		label: "Output / image (>2048px)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_4096_and_4096_pixels",
		label: "Output / image (>4096px)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_4_megapixels",
		label: "Output / image (>4MP)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_8_megapixels",
		label: "Output / image (>8MP)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_16_megapixels",
		label: "Output / image (>16MP)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_32_megapixels",
		label: "Output / image (>32MP)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_64_megapixels",
		label: "Output / image (>64MP)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_low_quality",
		label: "Output / image (low quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_medium_quality",
		label: "Output / image (medium quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_high_quality",
		label: "Output / image (high quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_auto_quality",
		label: "Output / image (auto quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1024_pixels_low_quality",
		label: "Output / image (>1024x1024px, low quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1536_pixels_low_quality",
		label: "Output / image (>1024x1536px, low quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1536_and_1024_pixels_low_quality",
		label: "Output / image (>1536x1024px, low quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1024_pixels_medium_quality",
		label: "Output / image (>1024x1024px, medium quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1536_pixels_medium_quality",
		label: "Output / image (>1024x1536px, medium quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1536_and_1024_pixels_medium_quality",
		label: "Output / image (>1536x1024px, medium quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1024_pixels_high_quality",
		label: "Output / image (>1024x1024px, high quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1536_pixels_high_quality",
		label: "Output / image (>1024x1536px, high quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1536_and_1024_pixels_high_quality",
		label: "Output / image (>1536x1024px, high quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1024_pixels_standard_quality",
		label: "Output / image (>1024x1024px, standard quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1536_pixels_standard_quality",
		label: "Output / image (>1024x1536px, standard quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1536_and_1024_pixels_standard_quality",
		label: "Output / image (>1536x1024px, standard quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1792_pixels_standard_quality",
		label: "Output / image (>1024x1792px, standard quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1792_and_1024_pixels_standard_quality",
		label: "Output / image (>1792x1024px, standard quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1024_pixels_hd_quality",
		label: "Output / image (>1024x1024px, hd quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1792_pixels_hd_quality",
		label: "Output / image (>1024x1792px, hd quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1792_and_1024_pixels_hd_quality",
		label: "Output / image (>1792x1024px, hd quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_768_pixels_low_quality",
		label: "Output / image (>1024x768px, low quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1920_and_1080_pixels_low_quality",
		label: "Output / image (>1920x1080px, low quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_2560_and_1440_pixels_low_quality",
		label: "Output / image (>2560x1440px, low quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_3840_and_2160_pixels_low_quality",
		label: "Output / image (>3840x2160px, low quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_768_pixels_medium_quality",
		label: "Output / image (>1024x768px, medium quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1920_and_1080_pixels_medium_quality",
		label: "Output / image (>1920x1080px, medium quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_2560_and_1440_pixels_medium_quality",
		label: "Output / image (>2560x1440px, medium quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_3840_and_2160_pixels_medium_quality",
		label: "Output / image (>3840x2160px, medium quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_768_pixels_high_quality",
		label: "Output / image (>1024x768px, high quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1920_and_1080_pixels_high_quality",
		label: "Output / image (>1920x1080px, high quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_2560_and_1440_pixels_high_quality",
		label: "Output / image (>2560x1440px, high quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_3840_and_2160_pixels_high_quality",
		label: "Output / image (>3840x2160px, high quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_768_pixels_xhigh_quality",
		label: "Output / image (>1024x768px, xhigh quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1024_pixels_xhigh_quality",
		label: "Output / image (>1024x1024px, xhigh quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1536_pixels_xhigh_quality",
		label: "Output / image (>1024x1536px, xhigh quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1920_and_1080_pixels_xhigh_quality",
		label: "Output / image (>1920x1080px, xhigh quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_2560_and_1440_pixels_xhigh_quality",
		label: "Output / image (>2560x1440px, xhigh quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_3840_and_2160_pixels_xhigh_quality",
		label: "Output / image (>3840x2160px, xhigh quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_768_pixels_max_quality",
		label: "Output / image (>1024x768px, max quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1024_pixels_max_quality",
		label: "Output / image (>1024x1024px, max quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1536_pixels_max_quality",
		label: "Output / image (>1024x1536px, max quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1920_and_1080_pixels_max_quality",
		label: "Output / image (>1920x1080px, max quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_2560_and_1440_pixels_max_quality",
		label: "Output / image (>2560x1440px, max quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_3840_and_2160_pixels_max_quality",
		label: "Output / image (>3840x2160px, max quality)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{ key: "output_cost_per_image_0.5K", label: "Output / image (0.5K resolution)", group: "image", requestTypeGroups: ["image"] },
	{ key: "output_cost_per_image_1K", label: "Output / image (1K resolution)", group: "image", requestTypeGroups: ["image"] },
	{ key: "output_cost_per_image_2K", label: "Output / image (2K resolution)", group: "image", requestTypeGroups: ["image"] },
	{ key: "output_cost_per_image_4K", label: "Output / image (4K resolution)", group: "image", requestTypeGroups: ["image"] },
	{ key: "output_cost_per_image_8K", label: "Output / image (8K resolution)", group: "image", requestTypeGroups: ["image"] },
	{
		key: "output_cost_per_image_with_input_images",
		label: "Output / image with input images",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_with_multiple_input_images",
		label: "Output / image with 2+ input images",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{ key: "output_cost_per_image_webpage_1K", label: "Output / long image, webpage (1K)", group: "image", requestTypeGroups: ["image"] },
	{ key: "output_cost_per_image_webpage_2K", label: "Output / long image, webpage (2K)", group: "image", requestTypeGroups: ["image"] },
	{
		key: "output_cost_per_image_ecommerce_short_1K",
		label: "Output / long image, ecommerce short (1K)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_ecommerce_short_2K",
		label: "Output / long image, ecommerce short (2K)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_ecommerce_medium_1K",
		label: "Output / long image, ecommerce medium (1K)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_ecommerce_medium_2K",
		label: "Output / long image, ecommerce medium (2K)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_ecommerce_long_1K",
		label: "Output / long image, ecommerce long (1K)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_ecommerce_long_2K",
		label: "Output / long image, ecommerce long (2K)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{ key: "output_cost_per_image_512", label: "Output / image (512 resolution)", group: "image", requestTypeGroups: ["image"] },
	{ key: "output_cost_per_image_1024", label: "Output / image (1024 resolution)", group: "image", requestTypeGroups: ["image"] },
	{ key: "output_cost_per_image_1536", label: "Output / image (1536 resolution)", group: "image", requestTypeGroups: ["image"] },
	{
		key: "output_cost_per_image_above_512_and_512_pixels_50_steps",
		label: "Output / image (<=512x512px, <=50 steps)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_512_and_512_pixels_max_steps",
		label: "Output / image (<=512x512px, >50 steps)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_max_and_max_pixels_50_steps",
		label: "Output / image (>512x512px, <=50 steps)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_max_and_max_pixels_max_steps",
		label: "Output / image (>512x512px, >50 steps)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1024_pixels_50_steps",
		label: "Output / image (1024x1024px, <=50 steps)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "output_cost_per_image_above_1024_and_1024_pixels_max_steps",
		label: "Output / image (1024x1024px, >50 steps)",
		group: "image",
		requestTypeGroups: ["image"],
	},
	{
		key: "cache_read_input_image_token_cost",
		label: "Cache read / image token",
		group: "image",
		requestTypeGroups: ["image"],
	},
	// Video fields
	{
		key: "input_cost_per_video_per_second",
		label: "Input / video second",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "input_cost_per_video_per_second_above_128k_tokens",
		label: "Input / video second (>128k)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second",
		label: "Output / video second",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_480p",
		label: "Output / video second (480p)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_720p",
		label: "Output / video second (720p)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_1024p",
		label: "Output / video second (1024p)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_1080p",
		label: "Output / video second (1080p)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_4k",
		label: "Output / video second (4K)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_360p",
		label: "Output / video second (360p)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_540p",
		label: "Output / video second (540p)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_360p_audio",
		label: "Output / video second with audio (360p)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_540p_audio",
		label: "Output / video second with audio (540p)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_720p_audio",
		label: "Output / video second with audio (720p)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_1080p_audio",
		label: "Output / video second with audio (1080p)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_4k_audio",
		label: "Output / video second with audio (4K)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "unmeasured_video_seconds",
		label: "Seconds charged for an unmeasurable video",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_second_480p",
		label: "Output / second (480p, upstream)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_second_720p",
		label: "Output / second (720p, upstream)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_second_768p",
		label: "Output / second (768p, upstream)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_second_1080p",
		label: "Output / second (1080p, upstream)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_second_2k",
		label: "Output / second (2K, upstream)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_second_4k",
		label: "Output / second (4K, upstream)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	// TXE-7357: video tokens, per-clip prices, Kling's mode, Seedance's video input, embedding intervals
	{
		key: "input_cost_per_video_token",
		label: "Input / video token",
		group: "video",
		requestTypeGroups: ["chat", "embedding"],
	},
	{
		key: "input_cost_per_video_token_batches",
		label: "Input / video token (batch)",
		group: "video",
		requestTypeGroups: ["chat", "embedding"],
	},
	{
		key: "input_cost_per_video_per_second_above_8s_interval",
		label: "Input / embedded video second (>8s interval)",
		group: "video",
		requestTypeGroups: ["embedding"],
	},
	{
		key: "input_cost_per_video_per_second_above_15s_interval",
		label: "Input / embedded video second (>15s interval)",
		group: "video",
		requestTypeGroups: ["embedding"],
	},
	{
		key: "output_cost_per_video_token",
		label: "Output / video token",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video",
		label: "Output / video clip",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_768p_6s",
		label: "Output / video clip (768p, 6s)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_768p_10s",
		label: "Output / video clip (768p, 10s)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_1080p_6s",
		label: "Output / video clip (1080p, 6s)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_480p_video_in",
		label: "Output / video second with video input (480p)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_720p_video_in",
		label: "Output / video second with video input (720p)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_1080p_video_in",
		label: "Output / video second with video input (1080p)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_4k_video_in",
		label: "Output / video second with video input (4K)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_pro",
		label: "Output / video second (pro mode)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_pro_audio",
		label: "Output / video second with audio (pro mode)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_standard",
		label: "Output / video second (standard mode)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_standard_audio",
		label: "Output / video second with audio (standard mode)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "free_input_images",
		label: "Free input images / video job",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_1080p_hdr",
		label: "HDR add-on / video second (1080p)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_4k_hdr",
		label: "HDR add-on / video second (4K)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "output_cost_per_video_per_second_1080p_audio_voice",
		label: "Output / video second with audio and a voice reference (1080p)",
		group: "video",
		requestTypeGroups: ["video"],
	},
	{
		key: "input_video_minimum_billed_seconds_per_output_second",
		label: "Minimum input video seconds billed / output second",
		group: "video",
		requestTypeGroups: ["video"],
	},
	// OCR fields
	{
		key: "ocr_cost_per_page",
		label: "OCR / page",
		group: "ocr",
		requestTypeGroups: ["ocr"],
	},
	{
		key: "annotation_cost_per_page",
		label: "Annotation / page",
		group: "ocr",
		requestTypeGroups: ["ocr"],
	},
] as const;

/** What a pricing field's number means, which decides how it is rendered. */
export type PricingFieldUnit = "token" | "character" | "currency" | "multiplier";

/**
 * Classifies a pricing field key by unit.
 *
 * Note the `_above_NNNk_tokens` strip: those suffixes name the *context tier* a
 * rate applies above, not the unit being priced. Without removing them first,
 * fields like `input_cost_per_audio_per_second_above_128k_tokens` and
 * `input_cost_per_image_above_128k_tokens` look token-priced when they are
 * priced per second and per image.
 */
export function pricingFieldUnit(key: string): PricingFieldUnit {
	// A count of input seconds per output second, shown as "1×", never as dollars.
	if (key.endsWith("_multiplier") || key === "input_video_minimum_billed_seconds_per_output_second") return "multiplier";
	const withoutContextTier = key.replace(/_above_\d+k_tokens/g, "");
	// Before the token check: character-priced fields are scaled per 1M like
	// token pricing, but naming their unit "tokens" contradicts their label.
	if (withoutContextTier.includes("_per_character")) return "character";
	if (withoutContextTier.includes("token")) return "token";
	return "currency";
}

export type PricingFieldKey = (typeof PRICING_FIELDS)[number]["key"];

export const fieldLabelByKey = Object.fromEntries(PRICING_FIELDS.map((field) => [field.key, field.label])) as Record<
	PricingFieldKey,
	string
>;
export const patchKeys = PRICING_FIELDS.map((field) => field.key) as PricingFieldKey[];

/**
 * Per-field numeric bounds for fields that are not plain "any non-negative
 * cost". Fields absent from this map keep the default `>= 0` rule.
 */
export const FIELD_BOUNDS: Partial<Record<PricingFieldKey, { min?: number; max?: number; message: string }>> = {
	// Every base rate is the peak price, so the off-peak multiplier can only
	// ever scale downward. A value of 0 would make off-peak requests free and a
	// value above 1 would make them cost more than peak; the pricing engine
	// rejects both and bills at peak, so reject them here too rather than
	// silently accepting a setting that will never take effect.
	off_peak_cost_multiplier: { min: 0, max: 1, message: "Must be greater than 0 and at most 1" },
};

/**
 * Validates one raw form value for a pricing field. Returns an error message,
 * or undefined when the value is acceptable. An empty value is not an error —
 * it means "do not override this field".
 */
export function pricingFieldError(key: PricingFieldKey, raw: string | undefined): string | undefined {
	if (raw == null || raw.trim() === "") return undefined;
	const parsed = Number(raw);
	if (!Number.isFinite(parsed)) return "Must be a number";

	const bounds = FIELD_BOUNDS[key];
	if (bounds) {
		if (bounds.min != null && parsed <= bounds.min) return bounds.message;
		if (bounds.max != null && parsed > bounds.max) return bounds.message;
		return undefined;
	}
	if (parsed < 0) return "Must be >= 0";
	return undefined;
}

export type FieldErrors = Partial<Record<PricingFieldKey | "name" | "scope" | "pattern" | "patch", string>>;

// ---------------------------------------------------------------------------
// Override form state
//
// Lives here rather than in pricingOverrideSheet.tsx so the patch-building
// logic can be unit tested without pulling the sheet's React tree in.
// ---------------------------------------------------------------------------

export type ScopeRoot = "global" | "virtual_key" | "user";

export interface FormState {
	name: string;
	scopeRoot: ScopeRoot;
	userID: string;
	virtualKeyID: string;
	providerID: string;
	providerKeyID: string;
	matchType: PricingOverrideMatchType;
	pattern: string;
	requestTypes: RequestType[];
	pricingValues: Partial<Record<PricingFieldKey, string>>;
	/**
	 * Patch fields this form does not render — currently `peak_hours`, which is
	 * a schedule object rather than a number and is set via the API or the
	 * datasheet. Carried through verbatim so opening and saving an override in
	 * the UI never silently drops what the form cannot display.
	 */
	preservedPatch: Record<string, unknown>;
}

export const defaultFormState: FormState = {
	name: "",
	scopeRoot: "global",
	userID: "",
	virtualKeyID: "",
	providerID: "",
	providerKeyID: "",
	matchType: "exact",
	pattern: "",
	requestTypes: [],
	pricingValues: {},
	preservedPatch: {},
};

/**
 * Patch keys the form cannot render as a number but still round-trips. Today
 * only the `peak_hours` schedule object. Anything outside this list that is
 * also outside `patchKeys` is a typo, and the JSON editor rejects it rather
 * than saving a key the pricing engine will ignore forever.
 */
export const PRESERVED_PATCH_KEYS: readonly string[] = ["peak_hours"];

/**
 * `__proto__` and friends are never valid pricing field names, and assigning
 * them onto a plain object walks into `Object.prototype`'s accessor instead of
 * creating an own property: the value is silently dropped and the object's
 * prototype is mutated. JSON.parse does create `__proto__` as an own property,
 * so a patch fetched from the API can carry one. Refuse to carry these keys at
 * every point where an arbitrary patch key is copied.
 */
export function isUnsafePatchKey(key: string): boolean {
	return key === "__proto__" || key === "constructor" || key === "prototype";
}

export function buildPatchFromForm(form: FormState): { patch: PricingOverridePatch; errors: FieldErrors } {
	const errors: FieldErrors = {};
	const patch: PricingOverridePatch = {};

	// Only keys the form cannot render ride through. A key the form does render
	// can still reach preservedPatch when the stored value was not a number, and
	// copying it here would resurrect that stale value even after the user
	// cleared the field. The rendered form stays authoritative for its own keys.
	for (const [key, value] of Object.entries(form.preservedPatch ?? {})) {
		if (isUnsafePatchKey(key) || patchKeys.includes(key as PricingFieldKey)) continue;
		(patch as Record<string, unknown>)[key] = value;
	}

	for (const key of patchKeys) {
		const raw = form.pricingValues[key];
		if (raw == null || raw.trim() === "") continue;
		const err = pricingFieldError(key, raw);
		if (err) {
			errors[key] = err;
			continue;
		}
		(patch as Record<string, number>)[key] = Number(raw);
	}

	return { patch, errors };
}