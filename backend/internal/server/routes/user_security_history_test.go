package routes

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func (r *ticketRouteUsers) ReadUserSecurity(_ context.Context, id int64, _ string, _ service.UserSecurityCursor) (*service.UserSecurityPage, error) {
	out := &service.UserSecurityPage{AccountStatus: "active", Items: []service.UserSecurityItem{}}
	if id == 7 {
		out.Items = append(out.Items, service.UserSecurityItem{Type: "request_blocked", Reason: "site_policy"})
	}
	return out, nil
}

func TestPersonalSecurityHistoryOnlyUsesJWTSubject(t *testing.T) {
	r, tokens, _ := ticketRouteEnvironment(t)
	const path = "/api/v1/user/security-history"
	require.Equal(t, 401, ticketRouteRequest(r, "GET", path, "", "").Code)
	for _, tc := range []struct {
		id        int64
		forged    string
		hasRecord bool
	}{{7, "8", true}, {8, "7", false}, {1, "7", false}} {
		w := ticketRouteRequest(r, "GET", path+"?user_id="+tc.forged, tokens[tc.id], "")
		require.Equal(t, 200, w.Code)
		require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
		if tc.hasRecord {
			require.Contains(t, w.Body.String(), "request_blocked")
		} else {
			require.NotContains(t, w.Body.String(), "request_blocked")
		}
	}
	for _, invalid := range []string{"?kind=raw", "?before=not-a-cursor", "?before=2026-01-01T00:00:00Z~-5"} {
		require.Equal(t, 400, ticketRouteRequest(r, "GET", path+invalid, tokens[7], "").Code)
	}
}
