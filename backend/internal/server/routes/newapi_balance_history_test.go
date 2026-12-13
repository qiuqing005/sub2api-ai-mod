package routes

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNewAPIBalanceHistoryRejectsNonAdmin(t *testing.T) {
	r, tokens, _ := ticketRouteEnvironment(t)
	const path = "/api/v1/admin/accounts/1/newapi-balance-history"
	require.Equal(t, http.StatusUnauthorized, ticketRouteRequest(r, "GET", path, "", "").Code)
	require.Equal(t, http.StatusForbidden, ticketRouteRequest(r, "GET", path, tokens[7], "").Code)
}
