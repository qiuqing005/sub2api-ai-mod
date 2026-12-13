package repository

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestV025MigrationSQLIntegration(t *testing.T) {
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
CREATE TABLE user_platform_quotas (
  platform TEXT, daily_limit_usd NUMERIC, weekly_limit_usd NUMERIC, monthly_limit_usd NUMERIC,
  CONSTRAINT user_platform_quotas_platform_check CHECK (platform IN ('openai','minimax'))
);
CREATE TABLE composite_model_routes (
  target_platform TEXT,
  CONSTRAINT composite_model_routes_target_platform_check CHECK (target_platform IN ('openai','minimax'))
);
CREATE TABLE channel_monitors (
  provider TEXT,
  CONSTRAINT channel_monitors_provider_check CHECK (provider IN ('openai','minimax'))
);
CREATE TABLE channel_monitor_request_templates (
  provider TEXT,
  CONSTRAINT channel_monitor_request_templates_provider_check CHECK (provider IN ('openai','minimax'))
);
INSERT INTO user_platform_quotas VALUES ('openai',NULL,NULL,NULL),('minimax',10,100,1000);`)
	require.NoError(t, err)
	for range 2 {
		for _, name := range []string{
			"238_opencode_go_platform.sql",
			"238_purge_unlimited_user_platform_quotas.sql",
		} {
			body, err := migrations.FS.ReadFile(name)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, string(body))
			require.NoError(t, err, name)
		}
	}
	var count int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM user_platform_quotas").Scan(&count))
	require.Equal(t, 2, count)
	_, err = db.ExecContext(ctx, `
INSERT INTO user_platform_quotas (platform) VALUES ('opencode_go');
INSERT INTO composite_model_routes VALUES ('opencode_go'),('minimax');
INSERT INTO channel_monitors VALUES ('opencode_go'),('minimax');
INSERT INTO channel_monitor_request_templates VALUES ('opencode_go'),('minimax');`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "INSERT INTO user_platform_quotas (platform) VALUES ('invalid-platform')")
	require.Error(t, err)
}
