package tables

import (
	"encoding/json"

	"github.com/capsohq/bifrost/core/schemas"
	"gorm.io/gorm"
)

// TableModelPricing represents pricing information for AI models
type TableModelPricing struct {
	ID              uint                  `gorm:"primaryKey;autoIncrement" json:"id"`
	Model           string                `gorm:"type:varchar(255);not null;uniqueIndex:idx_model_provider_mode" json:"model"`
	BaseModel       string                `gorm:"type:varchar(255);default:null" json:"base_model,omitempty"`
	Provider        string                `gorm:"type:varchar(50);not null;uniqueIndex:idx_model_provider_mode" json:"provider"`
	Mode            string                `gorm:"type:varchar(50);not null;uniqueIndex:idx_model_provider_mode" json:"mode"`
	ContextLength   *int                  `gorm:"default:null" json:"context_length,omitempty"`
	MaxInputTokens  *int                  `gorm:"default:null" json:"max_input_tokens,omitempty"`
	MaxOutputTokens *int                  `gorm:"default:null" json:"max_output_tokens,omitempty"`
	Architecture    *schemas.Architecture `gorm:"type:text;serializer:json;default:null" json:"architecture,omitempty"`
	IsDeprecated    bool                  `gorm:"default:false;column:is_deprecated" json:"is_deprecated"`

	// Costs - Text
	InputCostPerToken           *float64 `gorm:"default:null" json:"input_cost_per_token,omitempty"`
	OutputCostPerToken          *float64 `gorm:"default:null" json:"output_cost_per_token,omitempty"`
	InputCostPerTokenBatches    *float64 `gorm:"default:null;column:input_cost_per_token_batches" json:"input_cost_per_token_batches,omitempty"`
	OutputCostPerTokenBatches   *float64 `gorm:"default:null;column:output_cost_per_token_batches" json:"output_cost_per_token_batches,omitempty"`
	InputCostPerTokenPriority   *float64 `gorm:"default:null;column:input_cost_per_token_priority" json:"input_cost_per_token_priority,omitempty"`
	OutputCostPerTokenPriority  *float64 `gorm:"default:null;column:output_cost_per_token_priority" json:"output_cost_per_token_priority,omitempty"`
	InputCostPerTokenUltrafast  *float64 `gorm:"default:null;column:input_cost_per_token_ultrafast" json:"input_cost_per_token_ultrafast,omitempty"`
	OutputCostPerTokenUltrafast *float64 `gorm:"default:null;column:output_cost_per_token_ultrafast" json:"output_cost_per_token_ultrafast,omitempty"`
	InputCostPerTokenFlex       *float64 `gorm:"default:null;column:input_cost_per_token_flex" json:"input_cost_per_token_flex,omitempty"`
	OutputCostPerTokenFlex      *float64 `gorm:"default:null;column:output_cost_per_token_flex" json:"output_cost_per_token_flex,omitempty"`
	// Fast mode (Anthropic research preview, speed:"fast" on Opus 4.6/4.7/4.8).
	// Flat rate across the full context window; cache tokens use the _fast cache columns below.
	InputCostPerTokenFast  *float64 `gorm:"default:null;column:input_cost_per_token_fast" json:"input_cost_per_token_fast,omitempty"`
	OutputCostPerTokenFast *float64 `gorm:"default:null;column:output_cost_per_token_fast" json:"output_cost_per_token_fast,omitempty"`
	InputCostPerCharacter  *float64 `gorm:"default:null;column:input_cost_per_character" json:"input_cost_per_character,omitempty"`
	// Costs - Decisions. Rates for decision requests on a row of another mode
	// (e.g. a chat row served natively on /v1/decisions); see decisionRates.
	InputCostPerTokenDecisions  *float64 `gorm:"default:null;column:input_cost_per_token_decisions" json:"input_cost_per_token_decisions,omitempty"`
	OutputCostPerTokenDecisions *float64 `gorm:"default:null;column:output_cost_per_token_decisions" json:"output_cost_per_token_decisions,omitempty"`
	// Costs - service tiers and the 12h cache write (fork, TXE-7353). Decision rates above 272k
	// and decision cache rates; flex above 200k; 12h cache-write rates by tier and context
	// window; priority image output tokens; audio input tokens by tier.
	InputCostPerTokenAbove272kTokensDecisions                    *float64 `gorm:"default:null;column:input_cost_per_token_above_272k_tokens_decisions" json:"input_cost_per_token_above_272k_tokens_decisions,omitempty"`
	OutputCostPerTokenAbove272kTokensDecisions                   *float64 `gorm:"default:null;column:output_cost_per_token_above_272k_tokens_decisions" json:"output_cost_per_token_above_272k_tokens_decisions,omitempty"`
	CacheReadInputTokenCostDecisions                             *float64 `gorm:"default:null;column:cache_read_input_token_cost_decisions" json:"cache_read_input_token_cost_decisions,omitempty"`
	CacheReadInputTokenCostAbove272kTokensDecisions              *float64 `gorm:"default:null;column:cache_read_input_token_cost_above_272k_tokens_decisions" json:"cache_read_input_token_cost_above_272k_tokens_decisions,omitempty"`
	CacheCreationInputTokenCostDecisions                         *float64 `gorm:"default:null;column:cache_creation_input_token_cost_decisions" json:"cache_creation_input_token_cost_decisions,omitempty"`
	CacheCreationInputTokenCostAbove272kTokensDecisions          *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_272k_tokens_decisions" json:"cache_creation_input_token_cost_above_272k_tokens_decisions,omitempty"`
	InputCostPerTokenAbove200kTokensFlex                         *float64 `gorm:"default:null;column:input_cost_per_token_above_200k_tokens_flex" json:"input_cost_per_token_above_200k_tokens_flex,omitempty"`
	OutputCostPerTokenAbove200kTokensFlex                        *float64 `gorm:"default:null;column:output_cost_per_token_above_200k_tokens_flex" json:"output_cost_per_token_above_200k_tokens_flex,omitempty"`
	CacheReadInputTokenCostAbove200kTokensFlex                   *float64 `gorm:"default:null;column:cache_read_input_token_cost_above_200k_tokens_flex" json:"cache_read_input_token_cost_above_200k_tokens_flex,omitempty"`
	CacheCreationInputTokenCostAbove12hr                         *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_12hr" json:"cache_creation_input_token_cost_above_12hr,omitempty"`
	CacheCreationInputTokenCostAbove12hrAbove272kTokens          *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_12hr_above_272k_tokens" json:"cache_creation_input_token_cost_above_12hr_above_272k_tokens,omitempty"`
	CacheCreationInputTokenCostAbove12hrFlex                     *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_12hr_flex" json:"cache_creation_input_token_cost_above_12hr_flex,omitempty"`
	CacheCreationInputTokenCostAbove12hrAbove272kTokensFlex      *float64 `gorm:"default:null;column:cache_creation_cost_above_12hr_above_272k_tokens_flex" json:"cache_creation_input_token_cost_above_12hr_above_272k_tokens_flex,omitempty"`
	CacheCreationInputTokenCostAbove12hrPriority                 *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_12hr_priority" json:"cache_creation_input_token_cost_above_12hr_priority,omitempty"`
	CacheCreationInputTokenCostAbove12hrAbove272kTokensPriority  *float64 `gorm:"default:null;column:cache_creation_cost_above_12hr_above_272k_tokens_priority" json:"cache_creation_input_token_cost_above_12hr_above_272k_tokens_priority,omitempty"`
	CacheCreationInputTokenCostAbove12hrUltrafast                *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_12hr_ultrafast" json:"cache_creation_input_token_cost_above_12hr_ultrafast,omitempty"`
	CacheCreationInputTokenCostAbove12hrAbove272kTokensUltrafast *float64 `gorm:"default:null;column:cache_creation_cost_above_12hr_above_272k_tokens_ultrafast" json:"cache_creation_input_token_cost_above_12hr_above_272k_tokens_ultrafast,omitempty"`
	OutputCostPerImageTokenPriority                              *float64 `gorm:"default:null;column:output_cost_per_image_token_priority" json:"output_cost_per_image_token_priority,omitempty"`
	InputCostPerAudioTokenFlex                                   *float64 `gorm:"default:null;column:input_cost_per_audio_token_flex" json:"input_cost_per_audio_token_flex,omitempty"`
	InputCostPerAudioTokenPriority                               *float64 `gorm:"default:null;column:input_cost_per_audio_token_priority" json:"input_cost_per_audio_token_priority,omitempty"`
	// Costs - explicit batch rates by token category and context tier (fork, TXE-7354).
	InputCostPerTokenAbove100kTokensBatches                    *float64 `gorm:"default:null;column:input_cost_per_token_above_100k_tokens_batches" json:"input_cost_per_token_above_100k_tokens_batches,omitempty"`
	OutputCostPerTokenAbove100kTokensBatches                   *float64 `gorm:"default:null;column:output_cost_per_token_above_100k_tokens_batches" json:"output_cost_per_token_above_100k_tokens_batches,omitempty"`
	InputCostPerTokenAbove200kTokensBatches                    *float64 `gorm:"default:null;column:input_cost_per_token_above_200k_tokens_batches" json:"input_cost_per_token_above_200k_tokens_batches,omitempty"`
	OutputCostPerTokenAbove200kTokensBatches                   *float64 `gorm:"default:null;column:output_cost_per_token_above_200k_tokens_batches" json:"output_cost_per_token_above_200k_tokens_batches,omitempty"`
	InputCostPerTokenAbove272kTokensBatches                    *float64 `gorm:"default:null;column:input_cost_per_token_above_272k_tokens_batches" json:"input_cost_per_token_above_272k_tokens_batches,omitempty"`
	OutputCostPerTokenAbove272kTokensBatches                   *float64 `gorm:"default:null;column:output_cost_per_token_above_272k_tokens_batches" json:"output_cost_per_token_above_272k_tokens_batches,omitempty"`
	CacheReadInputTokenCostBatches                             *float64 `gorm:"default:null;column:cache_read_input_token_cost_batches" json:"cache_read_input_token_cost_batches,omitempty"`
	CacheReadInputTokenCostAbove100kTokensBatches              *float64 `gorm:"default:null;column:cache_read_input_token_cost_above_100k_tokens_batches" json:"cache_read_input_token_cost_above_100k_tokens_batches,omitempty"`
	CacheReadInputTokenCostAbove200kTokensBatches              *float64 `gorm:"default:null;column:cache_read_input_token_cost_above_200k_tokens_batches" json:"cache_read_input_token_cost_above_200k_tokens_batches,omitempty"`
	CacheReadInputTokenCostAbove272kTokensBatches              *float64 `gorm:"default:null;column:cache_read_input_token_cost_above_272k_tokens_batches" json:"cache_read_input_token_cost_above_272k_tokens_batches,omitempty"`
	CacheCreationInputTokenCostBatches                         *float64 `gorm:"default:null;column:cache_creation_input_token_cost_batches" json:"cache_creation_input_token_cost_batches,omitempty"`
	CacheCreationInputTokenCostAbove100kTokensBatches          *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_100k_tokens_batches" json:"cache_creation_input_token_cost_above_100k_tokens_batches,omitempty"`
	CacheCreationInputTokenCostAbove272kTokensBatches          *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_272k_tokens_batches" json:"cache_creation_input_token_cost_above_272k_tokens_batches,omitempty"`
	CacheCreationInputTokenCostBatches1h                       *float64 `gorm:"default:null;column:cache_creation_input_token_cost_batches_1h" json:"cache_creation_input_token_cost_batches_1h,omitempty"`
	CacheCreationInputTokenCostAbove12hrBatches                *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_12hr_batches" json:"cache_creation_input_token_cost_above_12hr_batches,omitempty"`
	CacheCreationInputTokenCostAbove12hrAbove272kTokensBatches *float64 `gorm:"default:null;column:cache_creation_cost_above_12hr_above_272k_tokens_batches" json:"cache_creation_input_token_cost_above_12hr_above_272k_tokens_batches,omitempty"`
	InputCostPerAudioTokenBatches                              *float64 `gorm:"default:null;column:input_cost_per_audio_token_batches" json:"input_cost_per_audio_token_batches,omitempty"`
	InputCostPerImageTokenBatches                              *float64 `gorm:"default:null;column:input_cost_per_image_token_batches" json:"input_cost_per_image_token_batches,omitempty"`
	OutputCostPerImageTokenBatches                             *float64 `gorm:"default:null;column:output_cost_per_image_token_batches" json:"output_cost_per_image_token_batches,omitempty"`
	// Costs - 32k, 256k and 512k tiers, and cache reads above 128k (fork, TXE-7355).
	InputCostPerTokenAbove32kTokens        *float64 `gorm:"default:null;column:input_cost_per_token_above_32k_tokens" json:"input_cost_per_token_above_32k_tokens,omitempty"`
	OutputCostPerTokenAbove32kTokens       *float64 `gorm:"default:null;column:output_cost_per_token_above_32k_tokens" json:"output_cost_per_token_above_32k_tokens,omitempty"`
	CacheReadInputTokenCostAbove32kTokens  *float64 `gorm:"default:null;column:cache_read_input_token_cost_above_32k_tokens" json:"cache_read_input_token_cost_above_32k_tokens,omitempty"`
	CacheReadInputTokenCostAbove128kTokens *float64 `gorm:"default:null;column:cache_read_input_token_cost_above_128k_tokens" json:"cache_read_input_token_cost_above_128k_tokens,omitempty"`
	InputCostPerTokenAbove256kTokens       *float64 `gorm:"default:null;column:input_cost_per_token_above_256k_tokens" json:"input_cost_per_token_above_256k_tokens,omitempty"`
	OutputCostPerTokenAbove256kTokens      *float64 `gorm:"default:null;column:output_cost_per_token_above_256k_tokens" json:"output_cost_per_token_above_256k_tokens,omitempty"`
	CacheReadInputTokenCostAbove256kTokens *float64 `gorm:"default:null;column:cache_read_input_token_cost_above_256k_tokens" json:"cache_read_input_token_cost_above_256k_tokens,omitempty"`
	InputCostPerTokenAbove512kTokens       *float64 `gorm:"default:null;column:input_cost_per_token_above_512k_tokens" json:"input_cost_per_token_above_512k_tokens,omitempty"`
	OutputCostPerTokenAbove512kTokens      *float64 `gorm:"default:null;column:output_cost_per_token_above_512k_tokens" json:"output_cost_per_token_above_512k_tokens,omitempty"`
	CacheReadInputTokenCostAbove512kTokens *float64 `gorm:"default:null;column:cache_read_input_token_cost_above_512k_tokens" json:"cache_read_input_token_cost_above_512k_tokens,omitempty"`
	// Costs - cached audio input tokens, by tier and in a batch (fork, TXE-7361).
	CacheReadInputAudioTokenCost         *float64 `gorm:"default:null;column:cache_read_input_audio_token_cost" json:"cache_read_input_audio_token_cost,omitempty"`
	CacheReadInputAudioTokenCostFlex     *float64 `gorm:"default:null;column:cache_read_input_audio_token_cost_flex" json:"cache_read_input_audio_token_cost_flex,omitempty"`
	CacheReadInputAudioTokenCostPriority *float64 `gorm:"default:null;column:cache_read_input_audio_token_cost_priority" json:"cache_read_input_audio_token_cost_priority,omitempty"`
	CacheReadInputAudioTokenCostBatches  *float64 `gorm:"default:null;column:cache_read_input_audio_token_cost_batches" json:"cache_read_input_audio_token_cost_batches,omitempty"`
	// Costs - 128k Tier
	InputCostPerTokenAbove128kTokens          *float64 `gorm:"default:null;column:input_cost_per_token_above_128k_tokens" json:"input_cost_per_token_above_128k_tokens,omitempty"`
	InputCostPerImageAbove128kTokens          *float64 `gorm:"default:null;column:input_cost_per_image_above_128k_tokens" json:"input_cost_per_image_above_128k_tokens,omitempty"`
	InputCostPerVideoPerSecondAbove128kTokens *float64 `gorm:"default:null;column:input_cost_per_video_per_second_above_128k_tokens" json:"input_cost_per_video_per_second_above_128k_tokens,omitempty"`
	InputCostPerAudioPerSecondAbove128kTokens *float64 `gorm:"default:null;column:input_cost_per_audio_per_second_above_128k_tokens" json:"input_cost_per_audio_per_second_above_128k_tokens,omitempty"`
	OutputCostPerTokenAbove128kTokens         *float64 `gorm:"default:null;column:output_cost_per_token_above_128k_tokens" json:"output_cost_per_token_above_128k_tokens,omitempty"`
	// Costs - 100k Tier
	InputCostPerTokenAbove100kTokens  *float64 `gorm:"default:null;column:input_cost_per_token_above_100k_tokens" json:"input_cost_per_token_above_100k_tokens,omitempty"`
	OutputCostPerTokenAbove100kTokens *float64 `gorm:"default:null;column:output_cost_per_token_above_100k_tokens" json:"output_cost_per_token_above_100k_tokens,omitempty"`
	// Costs - 200k Tier
	InputCostPerTokenAbove200kTokens          *float64 `gorm:"default:null;column:input_cost_per_token_above_200k_tokens" json:"input_cost_per_token_above_200k_tokens,omitempty"`
	InputCostPerTokenAbove200kTokensPriority  *float64 `gorm:"default:null;column:input_cost_per_token_above_200k_tokens_priority" json:"input_cost_per_token_above_200k_tokens_priority,omitempty"`
	OutputCostPerTokenAbove200kTokens         *float64 `gorm:"default:null;column:output_cost_per_token_above_200k_tokens" json:"output_cost_per_token_above_200k_tokens,omitempty"`
	OutputCostPerTokenAbove200kTokensPriority *float64 `gorm:"default:null;column:output_cost_per_token_above_200k_tokens_priority" json:"output_cost_per_token_above_200k_tokens_priority,omitempty"`
	// Costs - 272k Tier
	InputCostPerTokenAbove272kTokens           *float64 `gorm:"default:null;column:input_cost_per_token_above_272k_tokens" json:"input_cost_per_token_above_272k_tokens,omitempty"`
	InputCostPerTokenAbove272kTokensPriority   *float64 `gorm:"default:null;column:input_cost_per_token_above_272k_tokens_priority" json:"input_cost_per_token_above_272k_tokens_priority,omitempty"`
	InputCostPerTokenFlexAbove272kTokens       *float64 `gorm:"default:null;column:input_cost_per_token_flex_above_272k_tokens" json:"input_cost_per_token_flex_above_272k_tokens,omitempty"`
	OutputCostPerTokenAbove272kTokens          *float64 `gorm:"default:null;column:output_cost_per_token_above_272k_tokens" json:"output_cost_per_token_above_272k_tokens,omitempty"`
	OutputCostPerTokenAbove272kTokensPriority  *float64 `gorm:"default:null;column:output_cost_per_token_above_272k_tokens_priority" json:"output_cost_per_token_above_272k_tokens_priority,omitempty"`
	OutputCostPerTokenFlexAbove272kTokens      *float64 `gorm:"default:null;column:output_cost_per_token_flex_above_272k_tokens" json:"output_cost_per_token_flex_above_272k_tokens,omitempty"`
	InputCostPerTokenAbove272kTokensUltrafast  *float64 `gorm:"default:null;column:input_cost_per_token_above_272k_tokens_ultrafast" json:"input_cost_per_token_above_272k_tokens_ultrafast,omitempty"`
	OutputCostPerTokenAbove272kTokensUltrafast *float64 `gorm:"default:null;column:output_cost_per_token_above_272k_tokens_ultrafast" json:"output_cost_per_token_above_272k_tokens_ultrafast,omitempty"`

	// Costs - Cache
	CacheCreationInputTokenCost                        *float64 `gorm:"default:null;column:cache_creation_input_token_cost" json:"cache_creation_input_token_cost,omitempty"`
	CacheReadInputTokenCost                            *float64 `gorm:"default:null;column:cache_read_input_token_cost" json:"cache_read_input_token_cost,omitempty"`
	CacheCreationInputTokenCostAbove200kTokens         *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_200k_tokens" json:"cache_creation_input_token_cost_above_200k_tokens,omitempty"`
	CacheReadInputTokenCostAbove200kTokens             *float64 `gorm:"default:null;column:cache_read_input_token_cost_above_200k_tokens" json:"cache_read_input_token_cost_above_200k_tokens,omitempty"`
	CacheReadInputTokenCostAbove200kTokensPriority     *float64 `gorm:"default:null;column:cache_read_input_token_cost_above_200k_tokens_priority" json:"cache_read_input_token_cost_above_200k_tokens_priority,omitempty"`
	CacheCreationInputTokenCostAbove1hr                *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_1hr" json:"cache_creation_input_token_cost_above_1hr,omitempty"`
	CacheCreationInputTokenCostAbove1hrAbove200kTokens *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_1hr_above_200k_tokens" json:"cache_creation_input_token_cost_above_1hr_above_200k_tokens,omitempty"`
	CacheCreationInputTokenCostAbove100kTokens         *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_100k_tokens" json:"cache_creation_input_token_cost_above_100k_tokens,omitempty"`
	CacheReadInputTokenCostAbove100kTokens             *float64 `gorm:"default:null;column:cache_read_input_token_cost_above_100k_tokens" json:"cache_read_input_token_cost_above_100k_tokens,omitempty"`
	CacheCreationInputTokenCostAbove1hrAbove100kTokens *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_1hr_above_100k_tokens" json:"cache_creation_input_token_cost_above_1hr_above_100k_tokens,omitempty"`
	CacheCreationInputAudioTokenCost                   *float64 `gorm:"default:null;column:cache_creation_input_audio_token_cost" json:"cache_creation_input_audio_token_cost,omitempty"`
	CacheReadInputTokenCostPriority                    *float64 `gorm:"default:null;column:cache_read_input_token_cost_priority" json:"cache_read_input_token_cost_priority,omitempty"`
	CacheReadInputTokenCostUltrafast                   *float64 `gorm:"default:null;column:cache_read_input_token_cost_ultrafast" json:"cache_read_input_token_cost_ultrafast,omitempty"`
	CacheReadInputTokenCostFlex                        *float64 `gorm:"default:null;column:cache_read_input_token_cost_flex" json:"cache_read_input_token_cost_flex,omitempty"`
	CacheReadInputImageTokenCost                       *float64 `gorm:"default:null;column:cache_read_input_image_token_cost" json:"cache_read_input_image_token_cost,omitempty"`
	CacheReadInputTokenCostAbove272kTokens             *float64 `gorm:"default:null;column:cache_read_input_token_cost_above_272k_tokens" json:"cache_read_input_token_cost_above_272k_tokens,omitempty"`
	CacheReadInputTokenCostAbove272kTokensPriority     *float64 `gorm:"default:null;column:cache_read_input_token_cost_above_272k_tokens_priority" json:"cache_read_input_token_cost_above_272k_tokens_priority,omitempty"`
	CacheReadInputTokenCostFlexAbove272kTokens         *float64 `gorm:"default:null;column:cache_read_input_token_cost_flex_above_272k_tokens" json:"cache_read_input_token_cost_flex_above_272k_tokens,omitempty"`
	CacheReadInputTokenCostAbove272kTokensUltrafast    *float64 `gorm:"default:null;column:cache_read_input_token_cost_above_272k_tokens_ultrafast" json:"cache_read_input_token_cost_above_272k_tokens_ultrafast,omitempty"`
	// OpenAI cache-write (cache-creation) tiered rates, added with gpt-5.6.
	CacheCreationInputTokenCostAbove272kTokens          *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_272k_tokens" json:"cache_creation_input_token_cost_above_272k_tokens,omitempty"`
	CacheCreationInputTokenCostFlex                     *float64 `gorm:"default:null;column:cache_creation_input_token_cost_flex" json:"cache_creation_input_token_cost_flex,omitempty"`
	CacheCreationInputTokenCostFlexAbove272kTokens      *float64 `gorm:"default:null;column:cache_creation_input_token_cost_flex_above_272k_tokens" json:"cache_creation_input_token_cost_flex_above_272k_tokens,omitempty"`
	CacheCreationInputTokenCostPriority                 *float64 `gorm:"default:null;column:cache_creation_input_token_cost_priority" json:"cache_creation_input_token_cost_priority,omitempty"`
	CacheCreationInputTokenCostAbove272kTokensPriority  *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_272k_tokens_priority" json:"cache_creation_input_token_cost_above_272k_tokens_priority,omitempty"`
	CacheCreationInputTokenCostUltrafast                *float64 `gorm:"default:null;column:cache_creation_input_token_cost_ultrafast" json:"cache_creation_input_token_cost_ultrafast,omitempty"`
	CacheCreationInputTokenCostAbove272kTokensUltrafast *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_272k_tokens_ultrafast" json:"cache_creation_input_token_cost_above_272k_tokens_ultrafast,omitempty"`
	// Fast mode (Anthropic) cache rates — flat across the full context window, no tiering.
	CacheCreationInputTokenCostFast         *float64 `gorm:"default:null;column:cache_creation_input_token_cost_fast" json:"cache_creation_input_token_cost_fast,omitempty"`
	CacheCreationInputTokenCostAbove1hrFast *float64 `gorm:"default:null;column:cache_creation_input_token_cost_above_1hr_fast" json:"cache_creation_input_token_cost_above_1hr_fast,omitempty"`
	CacheReadInputTokenCostFast             *float64 `gorm:"default:null;column:cache_read_input_token_cost_fast" json:"cache_read_input_token_cost_fast,omitempty"`

	// Costs - Image
	InputCostPerImage                             *float64 `gorm:"default:null;column:input_cost_per_image" json:"input_cost_per_image,omitempty"`
	InputCostPerPixel                             *float64 `gorm:"default:null;column:input_cost_per_pixel" json:"input_cost_per_pixel,omitempty"`
	OutputCostPerImage                            *float64 `gorm:"default:null;column:output_cost_per_image" json:"output_cost_per_image,omitempty"`
	OutputCostPerPixel                            *float64 `gorm:"default:null;column:output_cost_per_pixel" json:"output_cost_per_pixel,omitempty"`
	OutputCostPerImagePremiumImage                *float64 `gorm:"default:null;column:output_cost_per_image_premium_image" json:"output_cost_per_image_premium_image,omitempty"`
	OutputCostPerImageAbove512x512Pixels          *float64 `gorm:"default:null;column:output_cost_per_image_above_512_and_512_pixels" json:"output_cost_per_image_above_512_and_512_pixels,omitempty"`
	OutputCostPerImageAbove512x512PixelsPremium   *float64 `gorm:"default:null;column:output_cost_per_image_above_512x512_pixels_premium" json:"output_cost_per_image_above_512_and_512_pixels_and_premium_image,omitempty"`
	OutputCostPerImageAbove1024x1024Pixels        *float64 `gorm:"default:null;column:output_cost_per_image_above_1024_and_1024_pixels" json:"output_cost_per_image_above_1024_and_1024_pixels,omitempty"`
	OutputCostPerImageAbove1024x1024PixelsPremium *float64 `gorm:"default:null;column:output_cost_per_image_above_1024x1024_pixels_premium" json:"output_cost_per_image_above_1024_and_1024_pixels_and_premium_image,omitempty"`
	OutputCostPerImageAbove1024x1536Pixels        *float64 `gorm:"default:null;column:output_cost_per_image_above_1024_and_1536_pixels" json:"output_cost_per_image_above_1024_and_1536_pixels,omitempty"`
	OutputCostPerImageAbove1536x1024Pixels        *float64 `gorm:"default:null;column:output_cost_per_image_above_1536_and_1024_pixels" json:"output_cost_per_image_above_1536_and_1024_pixels,omitempty"`
	OutputCostPerImageAbove2048x2048Pixels        *float64 `gorm:"default:null;column:output_cost_per_image_above_2048_and_2048_pixels" json:"output_cost_per_image_above_2048_and_2048_pixels,omitempty"`
	OutputCostPerImageAbove4096x4096Pixels        *float64 `gorm:"default:null;column:output_cost_per_image_above_4096_and_4096_pixels" json:"output_cost_per_image_above_4096_and_4096_pixels,omitempty"`
	OutputCostPerImageAbove4Megapixels            *float64 `gorm:"default:null;column:output_cost_per_image_above_4_megapixels" json:"output_cost_per_image_above_4_megapixels,omitempty"`
	OutputCostPerImageAbove8Megapixels            *float64 `gorm:"default:null;column:output_cost_per_image_above_8_megapixels" json:"output_cost_per_image_above_8_megapixels,omitempty"`
	OutputCostPerImageAbove16Megapixels           *float64 `gorm:"default:null;column:output_cost_per_image_above_16_megapixels" json:"output_cost_per_image_above_16_megapixels,omitempty"`
	OutputCostPerImageAbove32Megapixels           *float64 `gorm:"default:null;column:output_cost_per_image_above_32_megapixels" json:"output_cost_per_image_above_32_megapixels,omitempty"`
	OutputCostPerImageAbove64Megapixels           *float64 `gorm:"default:null;column:output_cost_per_image_above_64_megapixels" json:"output_cost_per_image_above_64_megapixels,omitempty"`
	OutputCostPerImageLowQuality                  *float64 `gorm:"default:null;column:output_cost_per_image_low_quality" json:"output_cost_per_image_low_quality,omitempty"`
	OutputCostPerImageMediumQuality               *float64 `gorm:"default:null;column:output_cost_per_image_medium_quality" json:"output_cost_per_image_medium_quality,omitempty"`
	OutputCostPerImageHighQuality                 *float64 `gorm:"default:null;column:output_cost_per_image_high_quality" json:"output_cost_per_image_high_quality,omitempty"`
	OutputCostPerImageAutoQuality                 *float64 `gorm:"default:null;column:output_cost_per_image_auto_quality" json:"output_cost_per_image_auto_quality,omitempty"`
	InputCostPerImageToken                        *float64 `gorm:"default:null;column:input_cost_per_image_token" json:"input_cost_per_image_token,omitempty"`
	OutputCostPerImageToken                       *float64 `gorm:"default:null;column:output_cost_per_image_token" json:"output_cost_per_image_token,omitempty"`

	// Costs - Image, joint size and quality. The standard-quality columns use
	// the compact WxH form because the full name exceeds the 63-byte Postgres
	// identifier limit.
	OutputCostPerImageAbove1024x1024PixelsLowQuality      *float64 `gorm:"default:null;column:output_cost_per_image_above_1024_and_1024_pixels_low_quality" json:"output_cost_per_image_above_1024_and_1024_pixels_low_quality,omitempty"`
	OutputCostPerImageAbove1024x1536PixelsLowQuality      *float64 `gorm:"default:null;column:output_cost_per_image_above_1024_and_1536_pixels_low_quality" json:"output_cost_per_image_above_1024_and_1536_pixels_low_quality,omitempty"`
	OutputCostPerImageAbove1536x1024PixelsLowQuality      *float64 `gorm:"default:null;column:output_cost_per_image_above_1536_and_1024_pixels_low_quality" json:"output_cost_per_image_above_1536_and_1024_pixels_low_quality,omitempty"`
	OutputCostPerImageAbove1024x1024PixelsMediumQuality   *float64 `gorm:"default:null;column:output_cost_per_image_above_1024_and_1024_pixels_medium_quality" json:"output_cost_per_image_above_1024_and_1024_pixels_medium_quality,omitempty"`
	OutputCostPerImageAbove1024x1536PixelsMediumQuality   *float64 `gorm:"default:null;column:output_cost_per_image_above_1024_and_1536_pixels_medium_quality" json:"output_cost_per_image_above_1024_and_1536_pixels_medium_quality,omitempty"`
	OutputCostPerImageAbove1536x1024PixelsMediumQuality   *float64 `gorm:"default:null;column:output_cost_per_image_above_1536_and_1024_pixels_medium_quality" json:"output_cost_per_image_above_1536_and_1024_pixels_medium_quality,omitempty"`
	OutputCostPerImageAbove1024x1024PixelsHighQuality     *float64 `gorm:"default:null;column:output_cost_per_image_above_1024_and_1024_pixels_high_quality" json:"output_cost_per_image_above_1024_and_1024_pixels_high_quality,omitempty"`
	OutputCostPerImageAbove1024x1536PixelsHighQuality     *float64 `gorm:"default:null;column:output_cost_per_image_above_1024_and_1536_pixels_high_quality" json:"output_cost_per_image_above_1024_and_1536_pixels_high_quality,omitempty"`
	OutputCostPerImageAbove1536x1024PixelsHighQuality     *float64 `gorm:"default:null;column:output_cost_per_image_above_1536_and_1024_pixels_high_quality" json:"output_cost_per_image_above_1536_and_1024_pixels_high_quality,omitempty"`
	OutputCostPerImageAbove1024x1024PixelsStandardQuality *float64 `gorm:"default:null;column:output_cost_per_image_above_1024x1024_pixels_standard_quality" json:"output_cost_per_image_above_1024_and_1024_pixels_standard_quality,omitempty"`
	OutputCostPerImageAbove1024x1536PixelsStandardQuality *float64 `gorm:"default:null;column:output_cost_per_image_above_1024x1536_pixels_standard_quality" json:"output_cost_per_image_above_1024_and_1536_pixels_standard_quality,omitempty"`
	OutputCostPerImageAbove1536x1024PixelsStandardQuality *float64 `gorm:"default:null;column:output_cost_per_image_above_1536x1024_pixels_standard_quality" json:"output_cost_per_image_above_1536_and_1024_pixels_standard_quality,omitempty"`

	// Fork (TXE-7356): hd, xhigh and max quality grids, the 768, 1792, 1080, 1440 and 2160
	// thresholds, resolution tiers and inference-step rates. Column names use the compact
	// <W>x<H> form (and 0_5k for 0.5K) so they stay within PostgreSQL's 63-byte identifier limit.
	OutputCostPerImageAbove1024x1024PixelsHDQuality       *float64 `gorm:"default:null;column:output_cost_per_image_above_1024x1024_pixels_hd_quality" json:"output_cost_per_image_above_1024_and_1024_pixels_hd_quality,omitempty"`
	OutputCostPerImageAbove1024x1792PixelsHDQuality       *float64 `gorm:"default:null;column:output_cost_per_image_above_1024x1792_pixels_hd_quality" json:"output_cost_per_image_above_1024_and_1792_pixels_hd_quality,omitempty"`
	OutputCostPerImageAbove1792x1024PixelsHDQuality       *float64 `gorm:"default:null;column:output_cost_per_image_above_1792x1024_pixels_hd_quality" json:"output_cost_per_image_above_1792_and_1024_pixels_hd_quality,omitempty"`
	OutputCostPerImageAbove1024x1792PixelsStandardQuality *float64 `gorm:"default:null;column:output_cost_per_image_above_1024x1792_pixels_standard_quality" json:"output_cost_per_image_above_1024_and_1792_pixels_standard_quality,omitempty"`
	OutputCostPerImageAbove1792x1024PixelsStandardQuality *float64 `gorm:"default:null;column:output_cost_per_image_above_1792x1024_pixels_standard_quality" json:"output_cost_per_image_above_1792_and_1024_pixels_standard_quality,omitempty"`
	OutputCostPerImageAbove1024x1024PixelsXHighQuality    *float64 `gorm:"default:null;column:output_cost_per_image_above_1024x1024_pixels_xhigh_quality" json:"output_cost_per_image_above_1024_and_1024_pixels_xhigh_quality,omitempty"`
	OutputCostPerImageAbove1024x1536PixelsXHighQuality    *float64 `gorm:"default:null;column:output_cost_per_image_above_1024x1536_pixels_xhigh_quality" json:"output_cost_per_image_above_1024_and_1536_pixels_xhigh_quality,omitempty"`
	OutputCostPerImageAbove1024x768PixelsXHighQuality     *float64 `gorm:"default:null;column:output_cost_per_image_above_1024x768_pixels_xhigh_quality" json:"output_cost_per_image_above_1024_and_768_pixels_xhigh_quality,omitempty"`
	OutputCostPerImageAbove1920x1080PixelsXHighQuality    *float64 `gorm:"default:null;column:output_cost_per_image_above_1920x1080_pixels_xhigh_quality" json:"output_cost_per_image_above_1920_and_1080_pixels_xhigh_quality,omitempty"`
	OutputCostPerImageAbove2560x1440PixelsXHighQuality    *float64 `gorm:"default:null;column:output_cost_per_image_above_2560x1440_pixels_xhigh_quality" json:"output_cost_per_image_above_2560_and_1440_pixels_xhigh_quality,omitempty"`
	OutputCostPerImageAbove3840x2160PixelsXHighQuality    *float64 `gorm:"default:null;column:output_cost_per_image_above_3840x2160_pixels_xhigh_quality" json:"output_cost_per_image_above_3840_and_2160_pixels_xhigh_quality,omitempty"`
	OutputCostPerImageAbove1024x1024PixelsMaxQuality      *float64 `gorm:"default:null;column:output_cost_per_image_above_1024x1024_pixels_max_quality" json:"output_cost_per_image_above_1024_and_1024_pixels_max_quality,omitempty"`
	OutputCostPerImageAbove1024x1536PixelsMaxQuality      *float64 `gorm:"default:null;column:output_cost_per_image_above_1024x1536_pixels_max_quality" json:"output_cost_per_image_above_1024_and_1536_pixels_max_quality,omitempty"`
	OutputCostPerImageAbove1024x768PixelsMaxQuality       *float64 `gorm:"default:null;column:output_cost_per_image_above_1024x768_pixels_max_quality" json:"output_cost_per_image_above_1024_and_768_pixels_max_quality,omitempty"`
	OutputCostPerImageAbove1920x1080PixelsMaxQuality      *float64 `gorm:"default:null;column:output_cost_per_image_above_1920x1080_pixels_max_quality" json:"output_cost_per_image_above_1920_and_1080_pixels_max_quality,omitempty"`
	OutputCostPerImageAbove2560x1440PixelsMaxQuality      *float64 `gorm:"default:null;column:output_cost_per_image_above_2560x1440_pixels_max_quality" json:"output_cost_per_image_above_2560_and_1440_pixels_max_quality,omitempty"`
	OutputCostPerImageAbove3840x2160PixelsMaxQuality      *float64 `gorm:"default:null;column:output_cost_per_image_above_3840x2160_pixels_max_quality" json:"output_cost_per_image_above_3840_and_2160_pixels_max_quality,omitempty"`
	OutputCostPerImageAbove1024x768PixelsLowQuality       *float64 `gorm:"default:null;column:output_cost_per_image_above_1024x768_pixels_low_quality" json:"output_cost_per_image_above_1024_and_768_pixels_low_quality,omitempty"`
	OutputCostPerImageAbove1920x1080PixelsLowQuality      *float64 `gorm:"default:null;column:output_cost_per_image_above_1920x1080_pixels_low_quality" json:"output_cost_per_image_above_1920_and_1080_pixels_low_quality,omitempty"`
	OutputCostPerImageAbove2560x1440PixelsLowQuality      *float64 `gorm:"default:null;column:output_cost_per_image_above_2560x1440_pixels_low_quality" json:"output_cost_per_image_above_2560_and_1440_pixels_low_quality,omitempty"`
	OutputCostPerImageAbove3840x2160PixelsLowQuality      *float64 `gorm:"default:null;column:output_cost_per_image_above_3840x2160_pixels_low_quality" json:"output_cost_per_image_above_3840_and_2160_pixels_low_quality,omitempty"`
	OutputCostPerImageAbove1024x768PixelsMediumQuality    *float64 `gorm:"default:null;column:output_cost_per_image_above_1024x768_pixels_medium_quality" json:"output_cost_per_image_above_1024_and_768_pixels_medium_quality,omitempty"`
	OutputCostPerImageAbove1920x1080PixelsMediumQuality   *float64 `gorm:"default:null;column:output_cost_per_image_above_1920x1080_pixels_medium_quality" json:"output_cost_per_image_above_1920_and_1080_pixels_medium_quality,omitempty"`
	OutputCostPerImageAbove2560x1440PixelsMediumQuality   *float64 `gorm:"default:null;column:output_cost_per_image_above_2560x1440_pixels_medium_quality" json:"output_cost_per_image_above_2560_and_1440_pixels_medium_quality,omitempty"`
	OutputCostPerImageAbove3840x2160PixelsMediumQuality   *float64 `gorm:"default:null;column:output_cost_per_image_above_3840x2160_pixels_medium_quality" json:"output_cost_per_image_above_3840_and_2160_pixels_medium_quality,omitempty"`
	OutputCostPerImageAbove1024x768PixelsHighQuality      *float64 `gorm:"default:null;column:output_cost_per_image_above_1024x768_pixels_high_quality" json:"output_cost_per_image_above_1024_and_768_pixels_high_quality,omitempty"`
	OutputCostPerImageAbove1920x1080PixelsHighQuality     *float64 `gorm:"default:null;column:output_cost_per_image_above_1920x1080_pixels_high_quality" json:"output_cost_per_image_above_1920_and_1080_pixels_high_quality,omitempty"`
	OutputCostPerImageAbove2560x1440PixelsHighQuality     *float64 `gorm:"default:null;column:output_cost_per_image_above_2560x1440_pixels_high_quality" json:"output_cost_per_image_above_2560_and_1440_pixels_high_quality,omitempty"`
	OutputCostPerImageAbove3840x2160PixelsHighQuality     *float64 `gorm:"default:null;column:output_cost_per_image_above_3840x2160_pixels_high_quality" json:"output_cost_per_image_above_3840_and_2160_pixels_high_quality,omitempty"`
	OutputCostPerImageHalfK                               *float64 `gorm:"default:null;column:output_cost_per_image_0_5k" json:"output_cost_per_image_0.5K,omitempty"`
	OutputCostPerImage1K                                  *float64 `gorm:"default:null;column:output_cost_per_image_1k" json:"output_cost_per_image_1K,omitempty"`
	OutputCostPerImage2K                                  *float64 `gorm:"default:null;column:output_cost_per_image_2k" json:"output_cost_per_image_2K,omitempty"`
	OutputCostPerImage4K                                  *float64 `gorm:"default:null;column:output_cost_per_image_4k" json:"output_cost_per_image_4K,omitempty"`
	OutputCostPerImage8K                                  *float64 `gorm:"default:null;column:output_cost_per_image_8k" json:"output_cost_per_image_8K,omitempty"`
	OutputCostPerImageWithInputImages                     *float64 `gorm:"default:null;column:output_cost_per_image_with_input_images" json:"output_cost_per_image_with_input_images,omitempty"`
	OutputCostPerImageWithMultipleInputImages             *float64 `gorm:"default:null;column:output_cost_per_image_with_multiple_input_images" json:"output_cost_per_image_with_multiple_input_images,omitempty"`
	OutputCostPerImageWebpage1K                           *float64 `gorm:"default:null;column:output_cost_per_image_webpage_1k" json:"output_cost_per_image_webpage_1K,omitempty"`
	OutputCostPerImageWebpage2K                           *float64 `gorm:"default:null;column:output_cost_per_image_webpage_2k" json:"output_cost_per_image_webpage_2K,omitempty"`
	OutputCostPerImageEcommerceShort1K                    *float64 `gorm:"default:null;column:output_cost_per_image_ecommerce_short_1k" json:"output_cost_per_image_ecommerce_short_1K,omitempty"`
	OutputCostPerImageEcommerceShort2K                    *float64 `gorm:"default:null;column:output_cost_per_image_ecommerce_short_2k" json:"output_cost_per_image_ecommerce_short_2K,omitempty"`
	OutputCostPerImageEcommerceMedium1K                   *float64 `gorm:"default:null;column:output_cost_per_image_ecommerce_medium_1k" json:"output_cost_per_image_ecommerce_medium_1K,omitempty"`
	OutputCostPerImageEcommerceMedium2K                   *float64 `gorm:"default:null;column:output_cost_per_image_ecommerce_medium_2k" json:"output_cost_per_image_ecommerce_medium_2K,omitempty"`
	OutputCostPerImageEcommerceLong1K                     *float64 `gorm:"default:null;column:output_cost_per_image_ecommerce_long_1k" json:"output_cost_per_image_ecommerce_long_1K,omitempty"`
	OutputCostPerImageEcommerceLong2K                     *float64 `gorm:"default:null;column:output_cost_per_image_ecommerce_long_2k" json:"output_cost_per_image_ecommerce_long_2K,omitempty"`
	OutputCostPerImageRes512                              *float64 `gorm:"default:null;column:output_cost_per_image_512" json:"output_cost_per_image_512,omitempty"`
	OutputCostPerImageRes1024                             *float64 `gorm:"default:null;column:output_cost_per_image_1024" json:"output_cost_per_image_1024,omitempty"`
	OutputCostPerImageRes1536                             *float64 `gorm:"default:null;column:output_cost_per_image_1536" json:"output_cost_per_image_1536,omitempty"`
	OutputCostPerImageAbove512x512Pixels50Steps           *float64 `gorm:"default:null;column:output_cost_per_image_above_512x512_pixels_50_steps" json:"output_cost_per_image_above_512_and_512_pixels_50_steps,omitempty"`
	OutputCostPerImageAbove512x512PixelsMaxSteps          *float64 `gorm:"default:null;column:output_cost_per_image_above_512x512_pixels_max_steps" json:"output_cost_per_image_above_512_and_512_pixels_max_steps,omitempty"`
	OutputCostPerImageAbove1024x1024Pixels50Steps         *float64 `gorm:"default:null;column:output_cost_per_image_above_1024x1024_pixels_50_steps" json:"output_cost_per_image_above_1024_and_1024_pixels_50_steps,omitempty"`
	OutputCostPerImageAbove1024x1024PixelsMaxSteps        *float64 `gorm:"default:null;column:output_cost_per_image_above_1024x1024_pixels_max_steps" json:"output_cost_per_image_above_1024_and_1024_pixels_max_steps,omitempty"`
	OutputCostPerImageAboveMaxPixels50Steps               *float64 `gorm:"default:null;column:output_cost_per_image_above_max_pixels_50_steps" json:"output_cost_per_image_above_max_and_max_pixels_50_steps,omitempty"`
	OutputCostPerImageAboveMaxPixelsMaxSteps              *float64 `gorm:"default:null;column:output_cost_per_image_above_max_pixels_max_steps" json:"output_cost_per_image_above_max_and_max_pixels_max_steps,omitempty"`

	// Costs - Audio/Video
	InputCostPerAudioToken     *float64 `gorm:"default:null;column:input_cost_per_audio_token" json:"input_cost_per_audio_token,omitempty"`
	InputCostPerAudioPerSecond *float64 `gorm:"default:null;column:input_cost_per_audio_per_second" json:"input_cost_per_audio_per_second,omitempty"`
	InputCostPerSecond         *float64 `gorm:"default:null;column:input_cost_per_second" json:"input_cost_per_second,omitempty"` // Only for transcription models
	// Realtime voice text messages, per message (fork, TXE-7363).
	InputCostPerTextMessage     *float64 `gorm:"default:null;column:input_cost_per_text_message" json:"input_cost_per_text_message,omitempty"`
	InputCostPerVideoPerSecond  *float64 `gorm:"default:null;column:input_cost_per_video_per_second" json:"input_cost_per_video_per_second,omitempty"`
	OutputCostPerAudioToken     *float64 `gorm:"default:null;column:output_cost_per_audio_token" json:"output_cost_per_audio_token,omitempty"`
	OutputCostPerVideoPerSecond *float64 `gorm:"default:null;column:output_cost_per_video_per_second" json:"output_cost_per_video_per_second,omitempty"`
	OutputCostPerSecond         *float64 `gorm:"default:null;column:output_cost_per_second" json:"output_cost_per_second,omitempty"` // For both speech and video models

	// Resolution-banded video output rates, matched on the short edge of the generated
	// video's size. Absent band falls back to OutputCostPerVideoPerSecond, then OutputCostPerSecond.
	OutputCostPerVideoPerSecond360p  *float64 `gorm:"default:null;column:output_cost_per_video_per_second_360p" json:"output_cost_per_video_per_second_360p,omitempty"`
	OutputCostPerVideoPerSecond480p  *float64 `gorm:"default:null;column:output_cost_per_video_per_second_480p" json:"output_cost_per_video_per_second_480p,omitempty"`
	OutputCostPerVideoPerSecond540p  *float64 `gorm:"default:null;column:output_cost_per_video_per_second_540p" json:"output_cost_per_video_per_second_540p,omitempty"`
	OutputCostPerVideoPerSecond720p  *float64 `gorm:"default:null;column:output_cost_per_video_per_second_720p" json:"output_cost_per_video_per_second_720p,omitempty"`
	OutputCostPerVideoPerSecond1024p *float64 `gorm:"default:null;column:output_cost_per_video_per_second_1024p" json:"output_cost_per_video_per_second_1024p,omitempty"`
	OutputCostPerVideoPerSecond1080p *float64 `gorm:"default:null;column:output_cost_per_video_per_second_1080p" json:"output_cost_per_video_per_second_1080p,omitempty"`
	OutputCostPerVideoPerSecond4k    *float64 `gorm:"default:null;column:output_cost_per_video_per_second_4k" json:"output_cost_per_video_per_second_4k,omitempty"`

	// Video output rates with generated audio, per resolution band (fork, TXE-7306).
	OutputCostPerVideoPerSecond360pAudio  *float64 `gorm:"default:null;column:output_cost_per_video_per_second_360p_audio" json:"output_cost_per_video_per_second_360p_audio,omitempty"`
	OutputCostPerVideoPerSecond540pAudio  *float64 `gorm:"default:null;column:output_cost_per_video_per_second_540p_audio" json:"output_cost_per_video_per_second_540p_audio,omitempty"`
	OutputCostPerVideoPerSecond720pAudio  *float64 `gorm:"default:null;column:output_cost_per_video_per_second_720p_audio" json:"output_cost_per_video_per_second_720p_audio,omitempty"`
	OutputCostPerVideoPerSecond1080pAudio *float64 `gorm:"default:null;column:output_cost_per_video_per_second_1080p_audio" json:"output_cost_per_video_per_second_1080p_audio,omitempty"`
	OutputCostPerVideoPerSecond4kAudio    *float64 `gorm:"default:null;column:output_cost_per_video_per_second_4k_audio" json:"output_cost_per_video_per_second_4k_audio,omitempty"`
	UnmeasuredVideoSeconds                *float64 `gorm:"default:null;column:unmeasured_video_seconds" json:"unmeasured_video_seconds,omitempty"` // fork: seconds an unmeasurable video is charged up to (TXE-7401)
	// Upstream's resolution-banded output rates (TXE-7349). Read after the video-specific band
	// of the same resolution and before either unbanded rate.
	OutputCostPerSecond480p  *float64 `gorm:"default:null;column:output_cost_per_second_480p" json:"output_cost_per_second_480p,omitempty"`
	OutputCostPerSecond720p  *float64 `gorm:"default:null;column:output_cost_per_second_720p" json:"output_cost_per_second_720p,omitempty"`
	OutputCostPerSecond768p  *float64 `gorm:"default:null;column:output_cost_per_second_768p" json:"output_cost_per_second_768p,omitempty"`
	OutputCostPerSecond1080p *float64 `gorm:"default:null;column:output_cost_per_second_1080p" json:"output_cost_per_second_1080p,omitempty"`
	OutputCostPerSecond2k    *float64 `gorm:"default:null;column:output_cost_per_second_2k" json:"output_cost_per_second_2k,omitempty"`
	OutputCostPerSecond4k    *float64 `gorm:"default:null;column:output_cost_per_second_4k" json:"output_cost_per_second_4k,omitempty"`

	// Fork (TXE-7357): video tokens, per-clip rates, Kling's mode, Seedance's video-input rates
	// and Vertex's embedding interval tiers. See datasheet.Options.
	InputCostPerVideoToken                     *float64 `gorm:"default:null;column:input_cost_per_video_token" json:"input_cost_per_video_token,omitempty"`
	InputCostPerVideoTokenBatches              *float64 `gorm:"default:null;column:input_cost_per_video_token_batches" json:"input_cost_per_video_token_batches,omitempty"`
	InputCostPerVideoPerSecondAbove8sInterval  *float64 `gorm:"default:null;column:input_cost_per_video_per_second_above_8s_interval" json:"input_cost_per_video_per_second_above_8s_interval,omitempty"`
	InputCostPerVideoPerSecondAbove15sInterval *float64 `gorm:"default:null;column:input_cost_per_video_per_second_above_15s_interval" json:"input_cost_per_video_per_second_above_15s_interval,omitempty"`
	OutputCostPerVideoToken                    *float64 `gorm:"default:null;column:output_cost_per_video_token" json:"output_cost_per_video_token,omitempty"`
	OutputCostPerVideo                         *float64 `gorm:"default:null;column:output_cost_per_video" json:"output_cost_per_video,omitempty"`
	OutputCostPerVideo768p6s                   *float64 `gorm:"default:null;column:output_cost_per_video_768p_6s" json:"output_cost_per_video_768p_6s,omitempty"`
	OutputCostPerVideo768p10s                  *float64 `gorm:"default:null;column:output_cost_per_video_768p_10s" json:"output_cost_per_video_768p_10s,omitempty"`
	OutputCostPerVideo1080p6s                  *float64 `gorm:"default:null;column:output_cost_per_video_1080p_6s" json:"output_cost_per_video_1080p_6s,omitempty"`
	OutputCostPerVideoPerSecond480pVideoIn     *float64 `gorm:"default:null;column:output_cost_per_video_per_second_480p_video_in" json:"output_cost_per_video_per_second_480p_video_in,omitempty"`
	OutputCostPerVideoPerSecond720pVideoIn     *float64 `gorm:"default:null;column:output_cost_per_video_per_second_720p_video_in" json:"output_cost_per_video_per_second_720p_video_in,omitempty"`
	OutputCostPerVideoPerSecond1080pVideoIn    *float64 `gorm:"default:null;column:output_cost_per_video_per_second_1080p_video_in" json:"output_cost_per_video_per_second_1080p_video_in,omitempty"`
	OutputCostPerVideoPerSecond4kVideoIn       *float64 `gorm:"default:null;column:output_cost_per_video_per_second_4k_video_in" json:"output_cost_per_video_per_second_4k_video_in,omitempty"`
	OutputCostPerVideoPerSecondPro             *float64 `gorm:"default:null;column:output_cost_per_video_per_second_pro" json:"output_cost_per_video_per_second_pro,omitempty"`
	OutputCostPerVideoPerSecondProAudio        *float64 `gorm:"default:null;column:output_cost_per_video_per_second_pro_audio" json:"output_cost_per_video_per_second_pro_audio,omitempty"`
	OutputCostPerVideoPerSecondStandard        *float64 `gorm:"default:null;column:output_cost_per_video_per_second_standard" json:"output_cost_per_video_per_second_standard,omitempty"`
	OutputCostPerVideoPerSecondStandardAudio   *float64 `gorm:"default:null;column:output_cost_per_video_per_second_standard_audio" json:"output_cost_per_video_per_second_standard_audio,omitempty"`
	// Input images of a video job included before input_cost_per_image applies (fork, TXE-7409).
	FreeInputImages *float64 `gorm:"default:null;column:free_input_images" json:"free_input_images,omitempty"`
	// Kling's HDR surcharges, voice-reference rate and input-video billing rule (fork, TXE-9110).
	OutputCostPerVideoPerSecond1080pHDR           *float64 `gorm:"default:null;column:output_cost_per_video_per_second_1080p_hdr" json:"output_cost_per_video_per_second_1080p_hdr,omitempty"`
	OutputCostPerVideoPerSecond4kHDR              *float64 `gorm:"default:null;column:output_cost_per_video_per_second_4k_hdr" json:"output_cost_per_video_per_second_4k_hdr,omitempty"`
	OutputCostPerVideoPerSecond1080pAudioVoice    *float64 `gorm:"default:null;column:output_cost_per_video_per_second_1080p_audio_voice" json:"output_cost_per_video_per_second_1080p_audio_voice,omitempty"`
	InputVideoMinimumBilledSecondsPerOutputSecond *float64 `gorm:"default:null;column:input_video_minimum_billed_seconds_per_output_second" json:"input_video_minimum_billed_seconds_per_output_second,omitempty"`

	// Costs - Other
	SearchContextCostPerQuery *float64 `gorm:"default:null;column:search_context_cost_per_query" json:"search_context_cost_per_query,omitempty"`
	WebSearchCostPerRequest   *float64 `gorm:"default:null;column:web_search_cost_per_request" json:"web_search_cost_per_request,omitempty"`
	// GoogleMapsGroundingCostPerQuery prices each Gemini prompt grounded with Google Maps (fork, TXE-7362).
	GoogleMapsGroundingCostPerQuery *float64 `gorm:"default:null;column:google_maps_grounding_cost_per_query" json:"google_maps_grounding_cost_per_query,omitempty"`
	InputCostPerQuery               *float64 `gorm:"default:null;column:input_cost_per_query" json:"input_cost_per_query,omitempty"`
	CodeInterpreterCostPerSession   *float64 `gorm:"default:null;column:code_interpreter_cost_per_session" json:"code_interpreter_cost_per_session,omitempty"`

	// Bedrock Guardrails rates, per policy unit (fork, TXE-7365).
	GuardrailCostPerContentPolicyUnit                  *float64 `gorm:"default:null;column:guardrail_cost_per_content_policy_unit" json:"guardrail_cost_per_content_policy_unit,omitempty"`
	GuardrailCostPerContentPolicyImageUnit             *float64 `gorm:"default:null;column:guardrail_cost_per_content_policy_image_unit" json:"guardrail_cost_per_content_policy_image_unit,omitempty"`
	GuardrailCostPerTopicPolicyUnit                    *float64 `gorm:"default:null;column:guardrail_cost_per_topic_policy_unit" json:"guardrail_cost_per_topic_policy_unit,omitempty"`
	GuardrailCostPerWordPolicyUnit                     *float64 `gorm:"default:null;column:guardrail_cost_per_word_policy_unit" json:"guardrail_cost_per_word_policy_unit,omitempty"`
	GuardrailCostPerSensitiveInformationPolicyUnit     *float64 `gorm:"default:null;column:guardrail_cost_per_sensitive_information_policy_unit" json:"guardrail_cost_per_sensitive_information_policy_unit,omitempty"`
	GuardrailCostPerSensitiveInformationPolicyFreeUnit *float64 `gorm:"default:null;column:guardrail_cost_per_sensitive_information_policy_free_unit" json:"guardrail_cost_per_sensitive_information_policy_free_unit,omitempty"`
	GuardrailCostPerContextualGroundingPolicyUnit      *float64 `gorm:"default:null;column:guardrail_cost_per_contextual_grounding_policy_unit" json:"guardrail_cost_per_contextual_grounding_policy_unit,omitempty"`
	GuardrailCostPerAutomatedReasoningPolicyUnit       *float64 `gorm:"default:null;column:guardrail_cost_per_automated_reasoning_policy_unit" json:"guardrail_cost_per_automated_reasoning_policy_unit,omitempty"`
	// Data-residency multiplier scaling all token/cache costs when Anthropic serves inference_geo:"us" (1.1x); nil = no multiplier.
	InferenceGeoUSMultiplier *float64 `gorm:"default:null;column:inference_geo_us_multiplier" json:"inference_geo_us_multiplier,omitempty"`
	// CostPerRequest is a flat fee added once per billed request, regardless of request type or usage.
	CostPerRequest *float64 `gorm:"default:null;column:cost_per_request" json:"cost_per_request,omitempty"`

	// Costs - OCR
	OCRCostPerPage        *float64 `gorm:"default:null;column:ocr_cost_per_page" json:"ocr_cost_per_page,omitempty"`
	AnnotationCostPerPage *float64 `gorm:"default:null;column:annotation_cost_per_page" json:"annotation_cost_per_page,omitempty"`

	// Costs - Time of day
	//
	// Some providers (e.g. DeepSeek) bill the same model at different rates
	// depending on when the request is made. The convention is that every base
	// rate above is the PEAK (higher) price and OffPeakCostMultiplier scales it
	// down outside the windows declared in PeakHours. Holding the base at peak
	// means a row that carries a schedule but no multiplier — or one whose
	// schedule fails to evaluate — bills at the higher rate rather than
	// silently under-billing.
	OffPeakCostMultiplier *float64           `gorm:"default:null;column:off_peak_cost_multiplier" json:"off_peak_cost_multiplier,omitempty"`
	PeakHours             *PeakHoursSchedule `gorm:"type:text;serializer:json;default:null;column:peak_hours" json:"peak_hours,omitempty"`

	// AdditionalAttributes holds editorial per-model metadata (e.g. description,
	// tags). Persisted as a JSON string in the additional_attributes column and
	// surfaced as a typed map via BeforeSave/AfterFind. This column is
	// intentionally excluded from the pricing-sync upsert path so the 24-hour
	// datasheet sync never overwrites user-set values.
	AdditionalAttributesJSON string            `gorm:"type:text;column:additional_attributes" json:"-"`
	AdditionalAttributes     map[string]string `gorm:"-" json:"additional_attributes,omitempty"`
}

// TableName sets the table name for each model
func (TableModelPricing) TableName() string { return "governance_model_pricing" }

// PeakHoursSchedule declares the windows during which a model is billed at its
// peak (base) rates. Any instant falling outside every window is off-peak and
// is discounted by TableModelPricing.OffPeakCostMultiplier.
//
// Lives in this package rather than in the datasheet package because
// TableModelPricing must reference it and datasheet already imports tables;
// the datasheet package aliases it back out.
type PeakHoursSchedule struct {
	// Timezone is an IANA location name (e.g. "UTC", "Asia/Shanghai"). Empty
	// means UTC.
	Timezone string            `json:"timezone,omitempty"`
	Windows  []PeakHoursWindow `json:"windows,omitempty"`
}

// PeakHoursWindow is one recurring weekly peak-rate window. Start and End are
// "HH:MM" in the schedule's timezone and describe the half-open interval
// [Start, End). An End less than or equal to Start wraps past midnight, in
// which case Days names the weekday the window *starts* on.
type PeakHoursWindow struct {
	// Days uses Go's time.Weekday numbering (0 = Sunday .. 6 = Saturday).
	Days  []int  `json:"days"`
	Start string `json:"start"`
	End   string `json:"end"`
}

// BeforeSave marshals AdditionalAttributes → AdditionalAttributesJSON. A nil
// or empty map serializes to "{}" so the column always holds a valid JSON
// object; reads round-trip back to a nil map via AfterFind. Mirrors the
// convention used by TableMCPClient.HeadersJSON.
func (p *TableModelPricing) BeforeSave(tx *gorm.DB) error {
	if len(p.AdditionalAttributes) == 0 {
		p.AdditionalAttributesJSON = "{}"
		return nil
	}
	data, err := json.Marshal(p.AdditionalAttributes)
	if err != nil {
		return err
	}
	p.AdditionalAttributesJSON = string(data)
	return nil
}

// AfterFind unmarshals AdditionalAttributesJSON → AdditionalAttributes.
// Empty/missing JSON resolves to a nil map so callers can use len() and
// idiomatic nil checks.
func (p *TableModelPricing) AfterFind(tx *gorm.DB) error {
	if p.AdditionalAttributesJSON == "" || p.AdditionalAttributesJSON == "{}" {
		p.AdditionalAttributes = nil
		return nil
	}
	var attrs map[string]string
	if err := json.Unmarshal([]byte(p.AdditionalAttributesJSON), &attrs); err != nil {
		return err
	}
	p.AdditionalAttributes = attrs
	return nil
}
