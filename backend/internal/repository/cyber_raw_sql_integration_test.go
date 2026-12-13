package repository

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestCyberRawRepositorySQLIntegration(t *testing.T) {
	dsn := os.Getenv("SUB2API_TEST_DSN")
	if dsn == "" {
		t.Skip("disposable SUB2API_TEST_DSN required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	defer db.Close()
	schema := pq.QuoteIdentifier(newIntegrationSchema(t))
	_, err = db.ExecContext(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	defer db.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
	_, err = db.ExecContext(ctx, "SET search_path TO "+schema)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT, updated_at TIMESTAMPTZ);
CREATE TABLE users (id BIGINT PRIMARY KEY, status TEXT DEFAULT 'active');
CREATE TABLE api_keys (id BIGINT PRIMARY KEY);
CREATE TABLE groups (id BIGINT PRIMARY KEY);`)
	require.NoError(t, err)
	for _, name := range []string{
		"135_content_moderation.sql", "156_content_moderation_matched_keyword.sql",
		"231_content_moderation_raw_input.sql", "234_content_moderation_raw_input_metadata.sql",
		"235_content_moderation_conversation.sql", "238_cyber_audit_raw_retention.sql",
		"239_cyber_audit_raw_expiry_index_notx.sql",
	} {
		body, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, string(body))
		require.NoError(t, err, name)
	}
	repo := NewContentModerationRepository(db)
	boundary := time.Now().UTC().Truncate(time.Second).Add(-7 * 24 * time.Hour)
	body := `{"input":"` + strings.Repeat("原文", 150000) + `ARCHIVE-END"}`
	original := &service.ContentModerationLog{
		Action: "cyber_policy", Flagged: true, CreatedAt: boundary,
		InputRaw: "preview", InputRawFull: body, RequestID: "isolated-archive",
	}
	require.NoError(t, repo.CreateLog(ctx, original))
	require.True(t, original.CreatedAt.Equal(boundary))
	input, err := repo.GetLogInput(ctx, original.ID)
	require.NoError(t, err)
	require.Equal(t, body, input.Content)
	require.True(t, input.FullRequest)
	recent := &service.ContentModerationLog{Action: "cyber_policy", Flagged: true, CreatedAt: boundary.Add(time.Second), InputRawFull: body}
	require.NoError(t, repo.CreateLog(ctx, recent))
	unrelated := &service.ContentModerationLog{Action: "keyword_block", Flagged: true, CreatedAt: boundary, InputRaw: "retained"}
	require.NoError(t, repo.CreateLog(ctx, unrelated))
	count, err := repo.CleanupExpiredCyberRawInput(ctx, boundary)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	input, err = repo.GetLogInput(ctx, original.ID)
	require.NoError(t, err)
	require.Empty(t, input.Content)
	require.NotNil(t, input.PurgedAt)
	input, err = repo.GetLogInput(ctx, recent.ID)
	require.NoError(t, err)
	require.Equal(t, body, input.Content)
	input, err = repo.GetLogInput(ctx, unrelated.ID)
	require.NoError(t, err)
	require.Equal(t, "retained", input.Content)
	var requestID, action string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT request_id, action FROM content_moderation_logs WHERE id=$1", original.ID).Scan(&requestID, &action))
	require.Equal(t, "isolated-archive", requestID)
	require.Equal(t, "cyber_policy", action)
	_, err = db.ExecContext(ctx, `INSERT INTO content_moderation_logs(action, created_at, input_raw) SELECT 'cyber_policy', $1, 'batch' FROM generate_series(1,129)`, boundary)
	require.NoError(t, err)
	count, err = repo.CleanupExpiredCyberRawInput(ctx, boundary)
	require.NoError(t, err)
	require.EqualValues(t, 128, count)
	count, err = repo.CleanupExpiredCyberRawInput(ctx, boundary)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
}
