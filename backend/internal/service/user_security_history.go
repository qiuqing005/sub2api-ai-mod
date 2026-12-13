package service

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const UserSecurityPageSize = 25

type UserSecurityCursor struct {
	At time.Time
	ID int64
}

func (c UserSecurityCursor) String() string {
	return c.At.UTC().Format(time.RFC3339Nano) + "~" + strconv.FormatInt(c.ID, 10)
}

type UserSecurityItem struct {
	Type                   string     `json:"type"`
	Reason                 string     `json:"reason"`
	OccurredAt             *time.Time `json:"occurred_at"`
	ReleasedAt             *time.Time `json:"released_at"`
	AccountDisabledAtEvent bool       `json:"account_disabled_at_event,omitempty"`
}

type UserSecurityPage struct {
	AccountStatus string             `json:"account_status"`
	Items         []UserSecurityItem `json:"items"`
	NextCursor    string             `json:"next_cursor,omitempty"`
}

type UserSecurityReader interface {
	ReadUserSecurity(context.Context, int64, string, UserSecurityCursor) (*UserSecurityPage, error)
}

func (s *UserService) SecurityHistory(ctx context.Context, id int64, kind, before string) (*UserSecurityPage, error) {
	if id <= 0 || (kind != "requests" && kind != "account") {
		return nil, infraerrors.BadRequest("INVALID_SECURITY_QUERY", "Invalid security history query")
	}
	var cursor UserSecurityCursor
	if before != "" {
		stamp, number, ok := strings.Cut(before, "~")
		at, err := time.Parse(time.RFC3339Nano, stamp)
		n, numErr := strconv.ParseInt(number, 10, 64)
		if !ok || len(before) > 64 || err != nil || at.IsZero() || numErr != nil || n <= 0 {
			return nil, infraerrors.BadRequest("INVALID_SECURITY_CURSOR", "Invalid security history cursor")
		}
		cursor = UserSecurityCursor{At: at, ID: n}
	}
	reader, ok := s.userRepo.(UserSecurityReader)
	if !ok {
		return nil, errors.New("user security history unavailable")
	}
	return reader.ReadUserSecurity(ctx, id, kind, cursor)
}
