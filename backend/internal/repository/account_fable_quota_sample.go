package repository

import "github.com/Wei-Shaw/sub2api/internal/service"

// PostgreSQL compares observations under the same row lock as the JSONB merge.
// Other windows in a delayed update can still be merged.
const fableSampleExtraMergeSQL = `COALESCE(extra, '{}'::jsonb) || CASE
	WHEN (extra->'` + service.AnthropicFableQuotaSampleKey + `'->'sampled_us')
	   > ($1::jsonb->'` + service.AnthropicFableQuotaSampleKey + `'->'sampled_us')
	THEN $1::jsonb - ARRAY['` + service.AnthropicFableQuotaSampleKey + `','passive_usage_7d_oi_utilization','passive_usage_7d_oi_reset']
	ELSE $1::jsonb END`
