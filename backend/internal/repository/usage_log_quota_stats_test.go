package repository

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

type quotaStatsJSONArg struct{ windows []service.QuotaStatsWindow }

func (arg quotaStatsJSONArg) Match(value driver.Value) bool {
	raw, ok := value.(string)
	if !ok {
		return false
	}
	var actual []service.QuotaStatsWindow
	if json.Unmarshal([]byte(raw), &actual) != nil || len(actual) != len(arg.windows) {
		return false
	}
	for i, expected := range arg.windows {
		if actual[i].Key != expected.Key || !actual[i].StartAt.Equal(expected.StartAt) || !actual[i].EndAt.Equal(expected.EndAt) {
			return false
		}
	}
	return true
}

func TestQuotaWindowStatsParameterizedBatch(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	now := time.Now().UTC()
	windows := []service.QuotaStatsWindow{
		{Key: "sample", StartAt: now.Add(-time.Hour), EndAt: now.Add(-time.Minute)},
		{Key: "weekly", StartAt: now.Add(-7 * 24 * time.Hour), EndAt: now.Add(-time.Minute), Models: []string{"model'quoted"}},
		{Key: "live", StartAt: now.Add(-time.Hour), EndAt: now},
	}
	mock.ExpectQuery(`(?s)WITH windows AS.*jsonb_to_recordset\(\$2::jsonb\).*u.account_id = ANY\(\$1\).*u.created_at >= \$3 AND u.created_at <= \$4.*u.created_at >= w.start_at AND u.created_at <= w.end_at.*NULLIF\(u.upstream_model, ''\).*GROUP BY w.key`).
		WithArgs("{7,8}", quotaStatsJSONArg{windows}, windows[1].StartAt, now).
		WillReturnRows(sqlmock.NewRows([]string{"key", "requests", "tokens", "cost", "standard_cost", "user_cost"}).AddRow("weekly", 10, 25000, 60.0, 30.0, 90.0))
	repo := &usageLogRepository{sql: db}
	stats, err := repo.GetQuotaWindowStats(context.Background(), []int64{7, 8}, windows)
	require.NoError(t, err)
	require.Equal(t, 60.0, stats["weekly"].Cost)
	require.Equal(t, 30.0, stats["weekly"].StandardCost)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestQuotaWindowStatsRejectsUnboundedQueries(t *testing.T) {
	repo := &usageLogRepository{}
	_, err := repo.GetQuotaWindowStats(context.Background(), []int64{1}, nil)
	require.Error(t, err)
}
