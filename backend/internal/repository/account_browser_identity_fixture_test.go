package repository

import (
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func expectBrowserIdentityAccountLock(mock sqlmock.Sqlmock, id int64, platform string) {
	mock.ExpectQuery(`(?s)SELECT .* FROM "accounts" .*FOR UPDATE`).
		WithArgs(id).
		WillReturnRows(sqlmock.NewRows([]string{"id", "platform", "type", "credentials", "extra"}).
			AddRow(id, platform, service.AccountTypeAPIKey, []byte(`{}`), []byte(`{}`)))
}
