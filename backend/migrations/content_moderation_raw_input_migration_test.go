package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestContentModerationRawInputMigration(t *testing.T) {
	content, err := FS.ReadFile("231_content_moderation_raw_input.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql, "ALTER TABLE content_moderation_logs")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS input_raw TEXT NOT NULL DEFAULT ''")
}
