package service

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// UsageInflightRequestContextKey publishes immutable request metadata through Gin's locked key store, so background snapshots never read a changing Request pointer.
const UsageInflightRequestContextKey = "usage_inflight_request_context"

// UsageInflightSnapshot 是一条还没写进 usage_logs 的在途请求。
// 只放 Redis。请求结束就删，避免和落库行重复。
type UsageInflightSnapshot struct {
	RequestID        string     `json:"request_id"`
	UserID           int64      `json:"user_id"`
	APIKeyID         int64      `json:"api_key_id"`
	GroupID          int64      `json:"group_id,omitempty"`
	AccountID        int64      `json:"account_id,omitempty"`
	AccountName      string     `json:"account_name,omitempty"`
	GroupName        string     `json:"group_name,omitempty"`
	Email            string     `json:"email,omitempty"`
	APIKeyName       string     `json:"api_key_name,omitempty"`
	Model            string     `json:"model,omitempty"`
	ReasoningEffort  string     `json:"reasoning_effort,omitempty"`
	InboundEndpoint  string     `json:"inbound_endpoint,omitempty"`
	UpstreamEndpoint string     `json:"upstream_endpoint,omitempty"`
	IPAddress        string     `json:"ip_address,omitempty"`
	Stream           bool       `json:"stream,omitempty"`
	WebSocket        bool       `json:"websocket,omitempty"`
	StartedAt        time.Time  `json:"started_at"`
	Stage            string     `json:"stage,omitempty"`
	StageStartedAt   *time.Time `json:"stage_started_at,omitempty"`
	DisconnectedAt   *time.Time `json:"disconnected_at,omitempty"`
	UpdatedAt        time.Time  `json:"updated_at,omitempty"`
	FirstTokenMs     *int       `json:"first_token_ms,omitempty"`
	InputTokens      int        `json:"input_tokens"`
	OutputTokens     int        `json:"output_tokens"`
	TokensReported   bool       `json:"tokens_reported,omitempty"`
	ReservedAmount   float64    `json:"reserved_amount"`
	ExpiresAtMs      int64      `json:"expires_at_ms"`
}

// UsageInflightStore 在途请求的 Redis 读写。Redis 不可用时实现应直接返回，不能挡请求。
type UsageInflightStore interface {
	Save(ctx context.Context, snap UsageInflightSnapshot) error
	Delete(ctx context.Context, userID int64, requestID string) error
	ListUser(ctx context.Context, userID int64) ([]UsageInflightSnapshot, error)
	ListAll(ctx context.Context) ([]UsageInflightSnapshot, error)
	Count(ctx context.Context, userID int64, filter UsageInflightFilter) (int, error)
}

type usageInflightBox struct {
	store UsageInflightStore
}

var usageInflightStore atomic.Pointer[usageInflightBox]

// SetUsageInflightStore 在路由启动时挂上。nil 表示关闭。
func SetUsageInflightStore(store UsageInflightStore) {
	if store == nil {
		usageInflightStore.Store(nil)
		return
	}
	usageInflightStore.Store(&usageInflightBox{store: store})
}

func currentUsageInflightStore() UsageInflightStore {
	if !extensionEnabled(extLiveUsage) {
		return nil
	}
	box := usageInflightStore.Load()
	if box == nil {
		return nil
	}
	return box.store
}

func ListUsageInflightPage(ctx context.Context, userID int64, page int) ([]UsageInflightSnapshot, int, error) {
	// Keep the legacy empty-list contract. The HTTP query needs to distinguish
	// disabled telemetry from a measured zero during a settings change.
	if !extensionEnabled(extLiveUsage) {
		return []UsageInflightSnapshot{}, 0, nil
	}
	return QueryUsageInflight(ctx, userID, page, UsageInflightFilter{})
}

type UsageInflightFilter struct {
	AccountID, APIKeyID, GroupID  int64
	Model, RequestID, RequestType string
	PageSize                      int
	OldestFirst                   bool
	CountOnly                     bool
}

func (f UsageInflightFilter) HasFilters() bool {
	return f.AccountID > 0 || f.APIKeyID > 0 || f.GroupID > 0 || f.Model != "" || f.RequestID != "" || f.RequestType != ""
}

func (f UsageInflightFilter) Matches(s *UsageInflightSnapshot) bool {
	if (f.AccountID > 0 && s.AccountID != f.AccountID) ||
		(f.APIKeyID > 0 && s.APIKeyID != f.APIKeyID) ||
		(f.GroupID > 0 && s.GroupID != f.GroupID) ||
		(f.Model != "" && s.Model != f.Model) ||
		(f.RequestID != "" && f.RequestID != s.RequestID && strings.TrimPrefix(f.RequestID, "client:") != s.RequestID) {
		return false
	}
	switch f.RequestType {
	case "ws_v2":
		return s.WebSocket
	case "stream":
		return !s.WebSocket && s.Stream
	case "sync":
		return !s.WebSocket && !s.Stream && s.Model != ""
	default:
		return true
	}
}

type inflightBatchReader interface {
	VisitInflightBatches(context.Context, func([]UsageInflightSnapshot)) error
}

func QueryUsageInflight(ctx context.Context, userID int64, page int, filter UsageInflightFilter) ([]UsageInflightSnapshot, int, error) {
	store := currentUsageInflightStore()
	if store == nil {
		return nil, 0, errors.New("inflight telemetry unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := time.Second
	if userID > 0 {
		timeout = 300 * time.Millisecond
	}
	listCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if filter.CountOnly {
		total, err := store.Count(listCtx, userID, filter)
		return nil, total, err
	}
	pageSize := min(filter.PageSize, 100)
	if pageSize <= 0 {
		pageSize = 10
	}
	page = max(1, page)
	limit := 0
	if page <= math.MaxInt/pageSize {
		limit = page * pageSize
	}
	compare := func(a, b *UsageInflightSnapshot) int {
		if diff := b.StartedAt.Compare(a.StartedAt); diff != 0 {
			if filter.OldestFirst {
				return -diff
			}
			return diff
		}
		if diff := cmp.Compare(a.UserID, b.UserID); diff != 0 {
			return diff
		}
		return strings.Compare(a.RequestID, b.RequestID)
	}
	// Retain only the sorted prefix needed for this page between Redis batches.
	// Keep the full count independent of the per-batch owner limit.
	total := 0
	var window []UsageInflightSnapshot
	collect := func(rows []UsageInflightSnapshot) {
		order := make([]*UsageInflightSnapshot, 0, len(window)+len(rows))
		for i := range window {
			order = append(order, &window[i])
		}
		for i := range rows {
			if rows[i].RequestID != "" && (userID <= 0 || rows[i].UserID == userID) && filter.Matches(&rows[i]) {
				total++
				order = append(order, &rows[i])
			}
		}
		if limit == 0 || len(order) == len(window) {
			return
		}
		slices.SortFunc(order, compare)
		window = make([]UsageInflightSnapshot, min(limit, len(order)))
		for i := range window {
			window[i] = *order[i]
		}
	}
	if reader, ok := store.(inflightBatchReader); ok && userID == 0 {
		if err := reader.VisitInflightBatches(listCtx, collect); err != nil {
			return nil, 0, err
		}
	} else {
		var rows []UsageInflightSnapshot
		var err error
		if userID > 0 {
			rows, err = store.ListUser(listCtx, userID)
		} else {
			rows, err = store.ListAll(listCtx)
		}
		if err != nil {
			return nil, 0, err
		}
		collect(rows)
	}
	if limit == 0 || limit-pageSize >= total {
		return nil, total, nil
	}
	return window[limit-pageSize:], total, nil
}
