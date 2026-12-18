package dto

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// User-visible fields are allowlisted. Do not serialize Redis snapshots: they
// can carry routing information that belongs only in the admin panel.
type InflightUsageRow struct {
	RequestID      string     `json:"request_id"`
	Model          string     `json:"model"`
	StartedAt      time.Time  `json:"started_at"`
	Stage          string     `json:"stage,omitempty"`
	StageStartedAt *time.Time `json:"stage_started_at,omitempty"`
	UpdatedAt      *time.Time `json:"updated_at,omitempty"`
	SnapshotAt     *time.Time `json:"snapshot_at,omitempty"`
	DisconnectedAt *time.Time `json:"disconnected_at,omitempty"`
	FirstTokenMs   *int       `json:"first_token_ms"`
	InputTokens    *int       `json:"input_tokens"`
	OutputTokens   *int       `json:"output_tokens"`
	AccountID      int64      `json:"account_id,omitempty"`
	UserID         int64      `json:"user_id,omitempty"`
	Reserved       *float64   `json:"reserved_amount,omitempty"`
	APIKeyName     string     `json:"api_key_name,omitempty"`
	GroupName      string     `json:"group_name,omitempty"`
	AccountName    string     `json:"account_name,omitempty"`
	RequestType    string     `json:"request_type,omitempty"`
}

// The authenticated owner is authoritative on the user endpoint.
func ParseInflightFilter(q url.Values, owner int64) (int64, service.UsageInflightFilter, bool) {
	filter := service.UsageInflightFilter{
		PageSize: 10, Model: strings.TrimSpace(q.Get("model")), RequestID: strings.TrimSpace(q.Get("request_id")),
		RequestType: q.Get("request_type"), OldestFirst: q.Get("sort_order") == "asc",
		CountOnly: q.Get("count_only") == "true",
	}
	if size, err := strconv.Atoi(q.Get("page_size")); err == nil && size > 0 {
		filter.PageSize = min(size, 100)
	}
	parse := func(name string, target *int64) bool {
		value := q.Get(name)
		if value == "" {
			return true
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n <= 0 {
			return false
		}
		*target = n
		return true
	}
	valid := len(filter.Model) <= 512 && len(filter.RequestID) <= 256 &&
		parse("api_key_id", &filter.APIKeyID) && parse("group_id", &filter.GroupID)
	if owner == 0 {
		valid = valid && parse("user_id", &owner) && parse("account_id", &filter.AccountID)
	}
	switch filter.RequestType {
	case "", "sync", "stream", "ws_v2":
	default:
		valid = false
	}
	return owner, filter, valid
}

func InflightUsageRows(items []service.UsageInflightSnapshot, admin bool) []InflightUsageRow {
	rows := make([]InflightUsageRow, 0, len(items))
	now := time.Now()
	for _, snap := range items {
		row := InflightUsageRow{RequestID: snap.RequestID, Model: snap.Model, StartedAt: snap.StartedAt, FirstTokenMs: snap.FirstTokenMs}
		row.APIKeyName, row.GroupName = snap.APIKeyName, snap.GroupName
		switch {
		case snap.WebSocket:
			row.RequestType = "ws_v2"
		case snap.Stream:
			row.RequestType = "stream"
		case snap.Model != "":
			row.RequestType = "sync"
		}
		if snap.TokensReported {
			row.InputTokens, row.OutputTokens = &snap.InputTokens, &snap.OutputTokens
		}
		if snap.ReservedAmount > 0 {
			row.Reserved = &snap.ReservedAmount
		}
		if admin {
			row.Stage, row.StageStartedAt, row.SnapshotAt = snap.Stage, snap.StageStartedAt, &now
			if !snap.UpdatedAt.IsZero() {
				row.UpdatedAt = &snap.UpdatedAt
			}
			row.AccountID, row.UserID = snap.AccountID, snap.UserID
			row.AccountName = snap.AccountName
			row.DisconnectedAt = snap.DisconnectedAt
		}
		rows = append(rows, row)
	}
	return rows
}
