package repository

import (
	"context"
	"database/sql/driver"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestBuildContentModerationLogWhere_BlockedIncludesAllBlockActions(t *testing.T) {
	where, args := buildContentModerationLogWhere(service.ContentModerationLogFilter{Result: "blocked"})

	require.Empty(t, args)
	sql := strings.Join(where, " AND ")
	require.Contains(t, sql, "l.action IN ('block', 'keyword_block', 'hash_block')")
	require.NotContains(t, sql, "l.action = 'block'")
}

func TestBuildContentModerationLogWhere_ErrorExcludesImageSafetyEvidence(t *testing.T) {
	where, args := buildContentModerationLogWhere(service.ContentModerationLogFilter{Result: "error"})

	require.Empty(t, args)
	sql := strings.Join(where, " AND ")
	require.Contains(t, sql, "l.error <> ''")
	require.Contains(t, sql, "l.action NOT IN ('image_safety', 'openai_safety', 'cyber_policy', 'claude_safeguard')")
}

func TestContentModerationRepositoryCountFlaggedByUserSince_ExcludesHashBlock(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := NewContentModerationRepository(db)
	since := time.Now().Add(-time.Hour)
	mock.ExpectQuery(regexp.QuoteMeta("AND action <> 'hash_block'\n  AND action <> 'image_safety'")).
		WithArgs(int64(1001), since, false).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))

	count, err := repo.CountFlaggedByUserSince(context.Background(), 1001, since, false)

	require.NoError(t, err)
	require.Equal(t, 2, count)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestContentModerationRepositoryCountFlaggedByUserSince_ExcludesCyberPolicyWhenRequested(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := NewContentModerationRepository(db)
	since := time.Now().Add(-time.Hour)
	mock.ExpectQuery(regexp.QuoteMeta("AND ($3::bool IS FALSE OR action NOT IN ('cyber_policy', 'claude_safeguard', 'openai_safety'))")).
		WithArgs(int64(1001), since, true).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(3))

	count, err := repo.CountFlaggedByUserSince(context.Background(), 1001, since, true)

	require.NoError(t, err)
	require.Equal(t, 3, count)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestContentModerationRepositoryGetLogInputPrefersRawText(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := NewContentModerationRepository(db)

	mock.ExpectQuery("SELECT input_raw, input_excerpt,[\\s\\S]*AS input_raw_truncated").
		WithArgs(int64(41)).
		WillReturnRows(moderationInputRows().
			AddRow("unredacted secret text", "[已脱敏]", true, int64(90_000), "", "", nil, time.Time{}, "", ""))

	input, err := repo.GetLogInput(context.Background(), 41)
	require.NoError(t, err)
	require.Equal(t, &service.ContentModerationLogInput{
		ID: 41, Content: "unredacted secret text", IsRaw: true, Truncated: true, OriginalLength: 90_000,
	}, input)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestContentModerationRepositoryGetLogInputKeepsConversationSeparate(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := NewContentModerationRepository(db)
	conversation := `{"version":1,"protocol":"responses","messages":[{"role":"user","text":"original"}],"truncated":false}`
	mock.ExpectQuery(`COALESCE\(input_conversation, ''\)`).
		WithArgs(int64(45)).
		WillReturnRows(moderationInputRows().
			AddRow("original raw text", "summary", false, int64(17), conversation, "", nil, time.Time{}, "", ""))
	input, err := repo.GetLogInput(context.Background(), 45)
	require.NoError(t, err)
	require.Equal(t, "original raw text", input.Content)
	require.Equal(t, conversation, input.ConversationJSON)
	require.True(t, input.IsRaw)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestContentModerationRepositoryCreateLogPersistsConversation(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := NewContentModerationRepository(db)
	conversation := `{"version":1,"messages":[{"role":"user","text":"original"}],"truncated":false}`
	args := make([]driver.Value, 31)
	for index := range args {
		args[index] = sqlmock.AnyArg()
	}
	args[28] = conversation
	mock.ExpectQuery(`(?s)INSERT INTO content_moderation_logs.*input_conversation.*NULLIF\(\$29, ''\)`).
		WithArgs(args...).
		WillReturnRows(sqlmock.NewRows([]string{"id", "created_at"}).AddRow(int64(46), time.Now()))
	log := &service.ContentModerationLog{Action: service.ContentModerationActionCyberPolicy, InputRaw: "original", InputConversation: conversation}
	require.NoError(t, repo.CreateLog(context.Background(), log))
	require.Equal(t, int64(46), log.ID)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestContentModerationRepositoryGetLogInputFallsBackForLegacyRows(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := NewContentModerationRepository(db)

	mock.ExpectQuery("SELECT input_raw, input_excerpt,[\\s\\S]*AS input_raw_truncated").
		WithArgs(int64(42)).
		WillReturnRows(moderationInputRows().
			AddRow("", "legacy [已脱敏] preview", false, int64(0), "", "", nil, time.Time{}, "", ""))

	input, err := repo.GetLogInput(context.Background(), 42)
	require.NoError(t, err)
	require.Equal(t, &service.ContentModerationLogInput{
		ID: 42, Content: "legacy [已脱敏] preview", IsRaw: false, Truncated: false, OriginalLength: 0,
	}, input)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestContentModerationRepositoryGetLogInputDerivesLegacyRawLength(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := NewContentModerationRepository(db)

	mock.ExpectQuery("CASE[\\s\\S]*char_length\\(input_raw\\)").
		WithArgs(int64(43)).
		WillReturnRows(moderationInputRows().
			AddRow("legacy unredacted text", "legacy preview", false, int64(22), "", "", nil, time.Time{}, "", ""))

	input, err := repo.GetLogInput(context.Background(), 43)
	require.NoError(t, err)
	require.Equal(t, &service.ContentModerationLogInput{
		ID: 43, Content: "legacy unredacted text", IsRaw: true, Truncated: false, OriginalLength: 22,
	}, input)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestContentModerationRepositoryGetLogInputMarksLegacyCappedRawTextTruncated(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := NewContentModerationRepository(db)

	mock.ExpectQuery("CASE[\\s\\S]*input_raw_original_length = 0[\\s\\S]*char_length\\(input_raw\\) >= 12000[\\s\\S]*THEN TRUE").
		WithArgs(int64(44)).
		WillReturnRows(moderationInputRows().
			AddRow(strings.Repeat("x", 12_000), "legacy preview", true, int64(12_000), "", "", nil, time.Time{}, "", ""))

	input, err := repo.GetLogInput(context.Background(), 44)
	require.NoError(t, err)
	require.Equal(t, &service.ContentModerationLogInput{
		ID: 44, Content: strings.Repeat("x", 12_000), IsRaw: true, Truncated: true, OriginalLength: 12_000,
	}, input)
	require.NoError(t, mock.ExpectationsWereMet())
}

func moderationInputRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{"input_raw", "input_excerpt", "input_raw_truncated", "input_raw_original_length",
		"input_conversation", "input_raw_full", "input_raw_purged_at", "created_at", "action", "endpoint"})
}

func TestContentModerationRepositoryFullRequestAndPurgedRead(t *testing.T) {
	for _, purged := range []bool{false, true} {
		t.Run(fmt.Sprint(purged), func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()
			now := time.Now()
			var purgedAt any
			if purged {
				purgedAt = now
			}
			raw := `{"input":"` + strings.Repeat("x", 100000) + `END"}`
			mock.ExpectQuery("SELECT input_raw, input_excerpt").
				WithArgs(int64(71)).
				WillReturnRows(moderationInputRows().AddRow("preview", "", true, int64(100003),
					"", raw, purgedAt, now, "cyber_policy", "/v1/responses"))
			input, err := NewContentModerationRepository(db).GetLogInput(context.Background(), 71)
			require.NoError(t, err)
			if purged {
				require.Empty(t, input.Content)
				require.False(t, input.IsRaw)
				require.NotNil(t, input.PurgedAt)
			} else {
				require.Equal(t, raw, input.Content)
				require.True(t, input.FullRequest)
				require.False(t, input.Truncated)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestContentModerationRepositoryCleanupCyberRawIsBounded(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	before := time.Now().Add(-7 * 24 * time.Hour)
	mock.ExpectExec(`(?s)WITH expired.*action = 'cyber_policy'.*input_raw_purged_at IS NULL.*created_at <= \$1.*LIMIT 128 FOR UPDATE SKIP LOCKED.*SET input_raw_full = NULL.*input_raw_purged_at = NOW`).
		WithArgs(before).WillReturnResult(sqlmock.NewResult(0, 128))
	count, err := NewContentModerationRepository(db).CleanupExpiredCyberRawInput(context.Background(), before)
	require.NoError(t, err)
	require.EqualValues(t, 128, count)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestContentModerationRepositoryCountFlaggedByUserSince_ExcludesCyberLogOnly(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := NewContentModerationRepository(db)
	since := time.Now().Add(-time.Hour)
	mock.ExpectQuery(regexp.QuoteMeta("AND mode <> 'cyber_log_only'\n  AND mode <> 'risk_control_log_only'")).
		WithArgs(int64(12), since, false).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	count, err := repo.CountFlaggedByUserSince(context.Background(), 12, since, false)
	require.NoError(t, err)
	require.Zero(t, count)
	require.NoError(t, mock.ExpectationsWereMet())
}
