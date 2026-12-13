package service

import (
	"math"
	"time"
)

// The scheduling counters can arrive independently. Only a paired observation
// is suitable for matching local spend to an upstream percentage.
const AnthropicFableQuotaSampleKey = "passive_usage_7d_oi_sample"

func putFableQuotaSample(updates map[string]any, percent float64, reset, sampled time.Time) {
	if !finiteQuotaNumber(percent) || percent < 0 || sampled.IsZero() ||
		!reset.After(sampled) || reset.Sub(sampled) > 7*24*time.Hour {
		return
	}
	updates[AnthropicFableQuotaSampleKey] = map[string]any{
		"percent": percent, "reset_us": reset.UnixMicro(), "sampled_us": sampled.UnixMicro(),
	}
}

func storedFableQuotaWindow(extra map[string]any) *UsageProgress {
	sample, _ := extra[AnthropicFableQuotaSampleKey].(map[string]any)
	percent, hasPercent := resolveAccountExtraNumber(sample, "percent")
	resetUS, hasReset := resolveAccountExtraNumber(sample, "reset_us")
	sampledUS, hasTime := resolveAccountExtraNumber(sample, "sampled_us")
	if !hasPercent || !finiteQuotaNumber(percent) || percent < 0 || !hasTime || !hasReset ||
		!finiteQuotaNumber(resetUS) || !finiteQuotaNumber(sampledUS) ||
		sampledUS <= 0 || resetUS <= sampledUS {
		return buildPassiveUsageWindow(extra, "passive_usage_7d_oi_utilization", "passive_usage_7d_oi_reset")
	}
	reset, sampled := time.UnixMicro(int64(resetUS)).UTC(), time.UnixMicro(int64(sampledUS)).UTC()
	// A partial header may already describe a different observation.
	rawReset := int64(parseExtraFloat64(extra["passive_usage_7d_oi_reset"]))
	rawRatio, hasRatio := resolveAccountExtraNumber(extra, "passive_usage_7d_oi_utilization")
	if (rawReset > 0 && rawReset != reset.Unix()) || (hasRatio && math.Abs(rawRatio*100-percent) > 1e-8) {
		return buildPassiveUsageWindow(extra, "passive_usage_7d_oi_utilization", "passive_usage_7d_oi_reset")
	}
	return &UsageProgress{Utilization: percent, ResetsAt: &reset, SampledAt: &sampled,
		RemainingSeconds: max(0, int(time.Until(reset).Seconds()))}
}
