package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestContentModerationRawInputMetadataMigration(t *testing.T) {
	content, err := FS.ReadFile("234_content_moderation_raw_input_metadata.sql")
	require.NoError(t, err)
	sql := strings.ToLower(string(content))
	require.Contains(t, sql, "add column if not exists input_raw_truncated boolean not null default false")
	require.Contains(t, sql, "add column if not exists input_raw_original_length bigint not null default 0")
	require.NotContains(t, sql, "update content_moderation_logs")
}
