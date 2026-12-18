package service

import (
	"context"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/chatgptcookies"
)

type BrowserIdentityStore interface {
	chatgptcookies.SnapshotStore
	Record(context.Context, string) (string, error)
	SaveRecord(context.Context, string, string, string, time.Duration) (bool, error)
	Bootstrap(context.Context, string, string, chatgptcookies.Snapshot) error
	FindPreauthAccount(context.Context, string) (*Account, error)
	CreatePending(context.Context, *Account, []int64) error
	RebindPending(context.Context, *Account, int64) error
	MarkReady(context.Context, int64, string, int64) error
	ResetIdentity(context.Context, int64) (*Account, error)
	RestoreIdentity(context.Context, int64, int64, int64) (*Account, error)
}
