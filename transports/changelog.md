## 🍴 Fork changes (txehq/bifrost)

- chore: v2.4.0-sync.16 is a prerelease on top of v2.4.0-sync.15 with no upstream commits taken. It carries the fork PRs merged since v2.4.0-sync.15 (`git log --first-parent transports/v2.4.0-sync.15..<release commit>`, #428 through #442). v2.3.5 stays the stable release and `latest`. The Helm chart is 2.1.52-sync.16.

### Kling video
- fork: **TXE-9110** (#442) the `kling` provider serves all eight on-sale Kling video models (4.0, 4.0 Flash, 3.0 Turbo, 3.0, 3.0 Omni, O1, 2.6, 2.5 Turbo) on every path Kling documents for them (text-to-video, image-to-video, omni-video), with each path's seconds, resolutions, aspect ratios (21:9, 4:3, 3:4 and `adaptive` on 4.0 and 4.0 Flash), audio and `dynamic_range`. New inputs: `reference_images`, `video_uri` (the video to edit), and the extra params `middle_frames`, `reference_videos`, `elements`, `voices`, `dynamic_range` and `original_audio`. A value outside a path's range, or a combination Kling rules out, is refused 400 `caller_unsupported_parameter` naming the field before any upstream call. Kling 4.0 and 4.0 Flash report the two durations Kling bills by. Every Kling job is priced at Kling's retail price by fork pricing rows, with new datasheet dimensions for the HDR surcharge (1080p, 4K), Kling 2.6's voice-reference rate and 4.0's input-video billing; Kling's audio default is off.

### Billing and pricing
- fork: **TXE-9111** (#440) the fork adds pricing rows the upstream datasheet lacks, at sync (`framework/modelcatalog/datasheet/forkrows.go`), each only while upstream has no row of the same model, provider and mode: `gemini/gemini-omni-1.2-flash` video ($1.50 per 1M input tokens, $12.00 per 1M output video tokens), `byteplus/dreamina-seedance-2-5-flash-261115` and the Jimeng proxy's `byteplus/jimeng-video-seedance-2.5-flash` ($7.00 per 1M video tokens), and Seedream on a custom provider named `jimeng` (`jimeng-image-5.5`, `jimeng-image-5.0-pro`, `jimeng-image-5.0-flash`, `jimeng-image-5.0-lite`, at BytePlus's per-image prices). For a key with a dollar budget these are now admitted where sync.15 refused them 403 `model_unpriced`. A name only the proxy serves prices requests and is not listed as a model or base model. Gemini Omni's video input tokens are charged at the row's input token rate, on the answer, at settlement and on reprice; an image row's `free_input_images` are not charged.
- fork: **TXE-7946** (#430) Azure and OpenRouter GPT cache writes are priced at the requested TTL tier, and every long-lived cache-write rate upstream publishes has a recorded decision.
- fork: **TXE-8086** (#436) an OpenRouter Claude cache write is priced at its blocks' `cache_control.ttl`.
- fork: **TXE-8087** (#432) Databricks Claude's top-level cache counts reach unified usage and cost.
- fork: **TXE-8179** (#437) Databricks Claude receives per-block `cache_control`; one table decides every provider.

### Images and logs
- fork: **TXE-8077** (#429) a streamed replicate or huggingface image request for more than one image is refused 400.
- fork: **TXE-8082** (#435) replicate and huggingface image streams report the images delivered.
- fork: **TXE-8078** (#428) the hybrid logs store warns at startup that insert, MCP and agent uploads are not retried.

### Breaking changes
- breaking: **TXE-8077** (#429) a streamed replicate or huggingface image request with `n` > 1 returns 400; send `n: 1` with `stream`, or drop `stream`.
- breaking: **TXE-9110** (#442) a Kling video's `usage.input_duration` is now `usage.input_seconds`, and `usage.output_duration` is the new `usage.output_billed_seconds`; `usage.output_seconds` stays the length delivered. A Kling request outside its path's documented range is refused 400 where it was sent.
- migrations: one configstore migration, `add_kling_video_pricing_columns` (TXE-9110), adds four nullable columns to the model pricing table (`output_cost_per_video_per_second_1080p_hdr`, `output_cost_per_video_per_second_4k_hdr`, `output_cost_per_video_per_second_1080p_audio_voice`, `input_video_minimum_billed_seconds_per_output_second`). It is expand-only: v2.4.0-sync.15 does not read them, so it runs on this release's schema and a rollback needs no schema step. `framework/logstore/migrations.go` is unchanged.

### CI and tests (no runtime change)
- ci: **TXE-8090** (#434) the core integrations config boots on every PR, and a booted config that names a service its job does not start fails.
- ci: **TXE-8129** (#438) a live-providers job counts its provider keys and says so when it has none. **TXE-8192** (#439) provider keys are scoped to the step that runs the suites.
- test: each ticket ships unit tests in the packages it changes; TXE-9111 adds provider harness folder 665, and TXE-9110 extends folders 416, 519 and 571. No live provider run is part of this release (`--skip-core-test`).
- preserved: everything v2.4.0-sync.15 and earlier releases listed under Fork changes
- note: module versions. This fork publishes no core, framework or plugin module versions: their module paths stay `github.com/capsohq/bifrost/...`, their version files and the transport's requires are unchanged, and the workspace builds them from source
- chore: the Helm chart is 2.1.52-sync.16, a prerelease; `appVersion` is 2.4.0-sync.16, so an empty `image.tag` selects `v2.4.0-sync.16`. Its templates, values and values schema are unchanged from 2.1.52-sync.15
- note: the CLI and Migration CLI are unchanged: v1.0.1 and v0.1.1 remain their stable releases
