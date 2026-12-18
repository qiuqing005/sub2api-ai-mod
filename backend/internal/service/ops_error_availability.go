package service

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// The scheduler pool and the configured pool are different populations.
// Keep them separate, including a known zero versus an unavailable snapshot.
type OpsRequestAvailability struct {
	Selection *OpsSelectionSummary      `json:"selection,omitempty"`
	Snapshot  ModelAvailabilitySnapshot `json:"snapshot,omitzero"`
}

type OpsSelectionSummary struct {
	Pool     int                  `json:"pool"`
	Eligible int                  `json:"eligible,omitempty"`
	Filtered []OpsSelectionFilter `json:"filtered,omitempty"`
	Stage    string               `json:"stage,omitempty"`
}

type OpsSelectionFilter struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// ParseSelectionSummary reads only the final scheduler suffix. The prefix can
// contain an arbitrary client model name, and log-only samples can contain IDs.
func ParseSelectionSummary(err error) *OpsSelectionSummary {
	if err == nil {
		return nil
	}
	message := err.Error()
	start := strings.LastIndex(message, " (")
	if start < 0 || !strings.HasSuffix(message, ")") || len(message)-start > 4096 {
		return nil
	}
	summary := message[start+2 : len(message)-1]
	var out OpsSelectionSummary
	var rawPool, filters string
	switch {
	case strings.HasPrefix(summary, "pool="):
		var tail string
		rawPool, tail, _ = strings.Cut(summary[len("pool="):], ", ")
		if strings.HasPrefix(tail, "filtered: ") {
			filters, tail, _ = strings.Cut(tail[len("filtered: "):], ", ")
		}
		switch tail {
		case "selection_order_empty", "selection_order_exhausted", "grok_free_quota_soft_gate",
			"grok_team_model_rate_limit", "grok_model_quota_block":
			out.Stage = strings.Clone(tail)
		}
	case strings.HasPrefix(summary, "total="):
		rawPool, filters, _ = strings.Cut(summary[len("total="):], " ")
		if !strings.HasPrefix(filters, "eligible=") {
			return nil
		}
	default:
		return nil
	}
	pool, err := strconv.ParseUint(rawPool, 10, 31)
	if err != nil {
		return nil
	}
	out.Pool = int(pool)
	remaining := out.Pool
	seen := make(map[string]bool)
	for field := range strings.FieldsSeq(filters) {
		reason, raw, _ := strings.Cut(field, "=")
		switch reason {
		case "unschedulable":
			reason = "not_schedulable"
		case "platform_filtered":
			reason = "platform_mismatch"
		case "model_unsupported":
			reason = "model_not_supported"
		case "eligible", "excluded", "ineligible", "account_nil", "account_model_not_owned",
			"not_schedulable", "platform_mismatch", "model_not_supported", "model_rate_limited",
			"runtime_blocked", "shadow_parent_unhealthy", "privacy_not_set", "proxy_stream_quarantined",
			"channel_restricted", "channel_upstream_restricted", "transport_incompatible",
			"capability_mismatch", "compact_unsupported", "video_read_spark_unsupported",
			"video_read_bridge_disabled", "video_read_plugin_routed", openAIImageSizeTierUnsupportedReason,
			openAIProfitFilterReasonThreshold, openAIProfitFilterReasonInvalidAccountRate,
			"quota_auto_pause", "quota_auto_pause_5h", "quota_auto_pause_7d", "quota_auto_pause_retry_after",
			"quota_auto_pause_requests", "quota_auto_pause_tokens", "quota_auto_reset_pending_5h",
			"quota_auto_reset_pending_7d", "quota_auto_reset_credit_check_5h", "quota_auto_reset_credit_check_7d":
		default:
			continue
		}
		count, err := strconv.ParseUint(raw, 10, 31)
		if err != nil || seen[reason] || int(count) > remaining {
			return nil
		}
		seen[reason] = true
		remaining -= int(count)
		if reason == "eligible" {
			out.Eligible = int(count)
		} else if count > 0 {
			out.Filtered = append(out.Filtered, OpsSelectionFilter{Reason: strings.Clone(reason), Count: int(count)})
		}
	}
	return &out
}

// Local routing failures have no upstream detail. Use its admin-only storage
// slot without changing the user-visible error body or creating a fake attempt.
type opsAvailabilityEnvelope struct {
	Availability *OpsRequestAvailability `json:"ops_account_availability_v1"`
}

func (a OpsRequestAvailability) Attach(entry *OpsInsertErrorLogInput) {
	if entry.StatusCode != http.StatusServiceUnavailable || entry.ErrorPhase != "routing" ||
		entry.UpstreamErrorDetail != nil || entry.UpstreamStatusCode != nil ||
		entry.UpstreamErrorMessage != nil || len(entry.UpstreamErrors) != 0 {
		return
	}
	if !a.Snapshot.EarliestRecoveryAt.After(entry.CreatedAt) {
		a.Snapshot.EarliestRecoveryAt = time.Time{}
	}
	if data, err := json.Marshal(opsAvailabilityEnvelope{Availability: &a}); err == nil {
		value := string(data)
		entry.UpstreamErrorDetail = &value
	}
}

func OpsRequestAvailabilityFromDetail(detail *OpsErrorLogDetail) *OpsRequestAvailability {
	if detail == nil || detail.StatusCode != http.StatusServiceUnavailable || detail.Phase != "routing" ||
		detail.UpstreamStatusCode != nil || detail.UpstreamErrorMessage != "" || detail.UpstreamErrorDetail == "" {
		return nil
	}
	var stored opsAvailabilityEnvelope
	if json.Unmarshal([]byte(detail.UpstreamErrorDetail), &stored) != nil {
		return nil
	}
	return stored.Availability
}
