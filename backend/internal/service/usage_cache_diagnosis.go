package service

import (
	"context"
	"strings"
	"time"
)

// CacheDiagnosisRow contains only data already present in usage_logs. It is not an API response.
type CacheDiagnosisRow struct {
	SessionID          string    `json:"session_id"`
	AccountID          int64     `json:"account_id"`
	ChannelID          *int64    `json:"channel_id"`
	Model              string    `json:"model"`
	UpstreamModel      string    `json:"upstream_model"`
	ResponseModel      string    `json:"response_model"`
	Input              int64     `json:"input"`
	Creation           int64     `json:"creation"`
	Read               int64     `json:"read"`
	MissingTokens      bool      `json:"missing_tokens"`
	BillingMode        string    `json:"billing_mode"`
	ImageCount         int64     `json:"image_count"`
	ImageInput         int64     `json:"image_input"`
	ImageOutput        int64     `json:"image_output"`
	VideoCount         int64     `json:"video_count"`
	MediaDelivered     int64     `json:"media_delivered"`
	MediaProvider      int64     `json:"media_provider"`
	CacheTTLOverridden bool      `json:"cache_ttl_overridden"`
	Compaction         bool      `json:"compaction"`
	RetryCount         int       `json:"retry_count"`
	CreatedAt          time.Time `json:"created_at"`
}

type CacheDiagnosisRows struct {
	Current           CacheDiagnosisRow   `json:"current"`
	Previous          *CacheDiagnosisRow  `json:"previous"`
	History           []CacheDiagnosisRow `json:"history"` // newest first, including Previous
	CompactionBetween bool                `json:"compaction_between"`
}

type CacheDiagnosisPoint struct {
	CreatedAt time.Time `json:"created_at"`
	Total     int64     `json:"total"`
	Read      int64     `json:"read"`
	Miss      int64     `json:"miss"`
	Rate      float64   `json:"rate"`
}

func cachePoint(row CacheDiagnosisRow) CacheDiagnosisPoint {
	miss := row.Input + row.Creation
	total := miss + row.Read
	return CacheDiagnosisPoint{CreatedAt: row.CreatedAt, Total: total, Read: row.Read, Miss: miss,
		Rate: 100 * float64(row.Read) / float64(total)}
}

type CacheDiagnosisResult struct {
	Status             string                `json:"status"`
	CurrentRate        *float64              `json:"current_rate,omitempty"`
	PreviousRate       *float64              `json:"previous_rate,omitempty"`
	PreviousAt         *time.Time            `json:"previous_at,omitempty"`
	DropPP             *float64              `json:"drop_pp,omitempty"`
	Signals            []string              `json:"signals"`
	EstimatedExtraCost *float64              `json:"estimated_extra_cost,omitempty"`
	Trend              []CacheDiagnosisPoint `json:"trend,omitempty"`
	Change             string                `json:"change,omitempty"`
}

func cacheDiagnosisComparable(r CacheDiagnosisRow) bool {
	// Forced cache billing moves all input tokens to cache reads without a stored flag.
	// Excluding zero-input rows with reads avoids treating those rows as observed hits.
	if r.MissingTokens || r.Input < 0 || r.Creation < 0 || r.Read < 0 || (r.Input == 0 && r.Read > 0) || r.CacheTTLOverridden {
		return false
	}
	if r.BillingMode != "" && r.BillingMode != "token" {
		return false
	}
	return r.Input+r.Creation+r.Read > 0 && r.ImageCount == 0 && r.ImageInput == 0 && r.ImageOutput == 0 && r.VideoCount == 0 && r.MediaDelivered == 0 && r.MediaProvider == 0
}

func diagnosisModelPair(a, b CacheDiagnosisRow) (string, string) {
	if a.ResponseModel != "" && b.ResponseModel != "" {
		return a.ResponseModel, b.ResponseModel
	}
	first, second := a.UpstreamModel, b.UpstreamModel
	if first == "" {
		first = a.Model
	}
	if second == "" {
		second = b.Model
	}
	return first, second
}

func DiagnoseUsageCache(rows CacheDiagnosisRows) CacheDiagnosisResult {
	r := CacheDiagnosisResult{Status: "unavailable", Signals: []string{}}
	a := rows.Current
	if a.SessionID == "" || sanitizeSessionID(a.SessionID) != a.SessionID {
		r.Status = "no_session"
		return r
	}
	if !cacheDiagnosisComparable(a) {
		return r
	}
	if rows.Previous == nil {
		r.Status = "no_history"
		return r
	}
	b := *rows.Previous
	if b.SessionID != a.SessionID || !cacheDiagnosisComparable(b) {
		return r
	}
	// Client history is chronological. Keep identity and routing metadata private.
	for i := min(len(rows.History), 5) - 1; i > 0; i-- {
		h := rows.History[i]
		if h.SessionID == a.SessionID && cacheDiagnosisComparable(h) {
			r.Trend = append(r.Trend, cachePoint(h))
		}
	}
	cur, prev := cachePoint(a), cachePoint(b)
	r.Trend = append(r.Trend, prev, cur)
	current, previous := cur.Rate, prev.Rate
	drop := previous - current
	r.Status, r.CurrentRate, r.PreviousRate, r.PreviousAt, r.DropPP = "compared", &current, &previous, &b.CreatedAt, &drop
	switch {
	case cur.Read < prev.Read:
		r.Change = "read_decreased"
	case drop > 0 && cur.Total > prev.Total:
		r.Change = "context_dilution"
	}
	if a.AccountID > 0 && b.AccountID > 0 && a.AccountID != b.AccountID {
		r.Signals = append(r.Signals, "account_changed")
	}
	am, bm := diagnosisModelPair(a, b)
	if strings.TrimSpace(am) != "" && strings.TrimSpace(bm) != "" && am != bm {
		r.Signals = append(r.Signals, "model_changed")
	}
	if rows.CompactionBetween || a.Compaction || b.Compaction {
		r.Signals = append(r.Signals, "compaction")
	}
	if cur.Total < prev.Total {
		r.Signals = append(r.Signals, "context_shrank")
	}
	if a.RetryCount > 0 {
		r.Signals = append(r.Signals, "retried")
	}
	if a.ChannelID != nil && b.ChannelID != nil && *a.ChannelID != *b.ChannelID {
		r.Signals = append(r.Signals, "channel_changed")
	}
	// Usage rows do not preserve the full contemporaneous pricing schedule.
	return r
}

func (s *UsageService) CacheDiagnosis(ctx context.Context, id int64) (*CacheDiagnosisResult, error) {
	repo, ok := s.usageRepo.(interface {
		CacheDiagnosisRows(context.Context, int64) (*CacheDiagnosisRows, error)
	})
	if !ok {
		return &CacheDiagnosisResult{Status: "unavailable", Signals: []string{}}, nil
	}
	rows, err := repo.CacheDiagnosisRows(ctx, id)
	if err != nil {
		return nil, err
	}
	result := DiagnoseUsageCache(*rows)
	return &result, nil
}
