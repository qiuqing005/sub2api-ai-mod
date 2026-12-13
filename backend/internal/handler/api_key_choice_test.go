package handler

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyChoiceExcludesSecretAndPrivateFields(t *testing.T) {
	id := int64(8)
	out, err := json.Marshal(apiKeyChoices([]service.APIKey{{ID: 9, UserID: 3, GroupID: &id, Status: "active", Name: "example", Key: "private-fixture", IPWhitelist: []string{"192.0.2.1"}}}))
	require.NoError(t, err)
	require.JSONEq(t, `[{"id":9,"user_id":3,"group_id":8,"status":"active","name":"example"}]`, string(out))
}
