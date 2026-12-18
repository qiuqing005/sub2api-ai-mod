//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/browserid"
	"github.com/Wei-Shaw/sub2api/internal/pkg/chatgptcookies"
	"github.com/stretchr/testify/require"
)

type browserSettingsTest struct {
	SettingRepository
	enabled string
}

func (s *browserSettingsTest) GetValue(context.Context, string) (string, error) {
	return s.enabled, nil
}
func (s *browserSettingsTest) Set(_ context.Context, _ string, value string) error {
	s.enabled = value
	return nil
}

type browserAccountsTest struct {
	AccountRepository
	store *browserStoreTest
}

func (r *browserAccountsTest) GetByID(_ context.Context, id int64) (*Account, error) {
	r.store.mu.Lock()
	defer r.store.mu.Unlock()
	if a := r.store.accounts[id]; a != nil {
		return cloneBrowserTestAccount(a), nil
	}
	return nil, ErrAccountNotFound
}

type browserStoreTest struct {
	BrowserIdentityStore
	mu           sync.Mutex
	records      map[string]string
	snapshots    map[string]chatgptcookies.Snapshot
	accounts     map[int64]*Account
	bootstrapped map[string]string
	claims       map[string]int64
	fail         string
}

func newBrowserTestService(t *testing.T) (*BrowserIdentityService, *browserStoreTest) {
	t.Helper()
	store := &browserStoreTest{records: map[string]string{}, snapshots: map[string]chatgptcookies.Snapshot{}, accounts: map[int64]*Account{}, bootstrapped: map[string]string{}, claims: map[string]int64{}}
	cfg := &config.Config{}
	cfg.JWT.Secret = "local-test-signing-key-no-upstream-credentials"
	s, err := NewBrowserIdentityService(store, &browserSettingsTest{enabled: "true"}, &browserAccountsTest{store: store}, nil, cfg)
	require.NoError(t, err)
	return s, store
}
func cloneBrowserTestAccount(a *Account) *Account {
	b := *a
	b.Extra = nil
	raw, _ := json.Marshal(a.Extra)
	_ = json.Unmarshal(raw, &b.Extra)
	b.Credentials = maps.Clone(a.Credentials)
	b.GroupIDs = append([]int64(nil), a.GroupIDs...)
	return &b
}
func (s *browserStoreTest) Load(_ context.Context, key string) (chatgptcookies.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap, ok := s.snapshots[key]
	if !ok {
		snap = chatgptcookies.Snapshot{ScopeKey: key, Epoch: "epoch:" + key, Revision: 1, ValidUntil: time.Now().Add(time.Hour)}
		s.snapshots[key] = snap
	}
	return snap, nil
}
func (s *browserStoreTest) CAS(_ context.Context, old, next chatgptcookies.Snapshot) (chatgptcookies.Snapshot, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.snapshots[old.ScopeKey]
	if current.Epoch != old.Epoch || current.Revision != old.Revision {
		return current, false, nil
	}
	next.Revision = old.Revision + 1
	s.snapshots[old.ScopeKey] = next
	return next, true, nil
}
func (s *browserStoreTest) Record(_ context.Context, id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.records[id], nil
}
func (s *browserStoreTest) SaveRecord(_ context.Context, id, old, next string, _ time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var session browserPreauthSession
	_ = json.Unmarshal([]byte(next), &session)
	if s.fail == "bound" && session.State == "bound" {
		s.fail = ""
		return false, errors.New("injected bound failure")
	}
	if s.records[id] != old {
		return false, nil
	}
	s.records[id] = next
	return true, nil
}
func (s *browserStoreTest) FindPreauthAccount(_ context.Context, id string) (*Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if accountID := s.claims[id]; accountID > 0 {
		return cloneBrowserTestAccount(s.accounts[accountID]), nil
	}
	for _, a := range s.accounts {
		if a.GetExtraString("browser_id_preauth_id") == id {
			return cloneBrowserTestAccount(a), nil
		}
	}
	return nil, nil
}
func (s *browserStoreTest) CreatePending(ctx context.Context, a *Account, groups []int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail == "before_commit" {
		s.fail = ""
		return errors.New("injected rollback")
	}
	for _, old := range s.accounts {
		if old.GetExtraString("browser_id_preauth_id") == a.GetExtraString("browser_id_preauth_id") {
			return errors.New("duplicate preauth")
		}
	}
	if err := NormalizeBrowserIdentityRecord(ctx, nil, a); err != nil {
		return err
	}
	a.ID = int64(len(s.accounts) + 1)
	a.GroupIDs = append([]int64(nil), groups...)
	s.accounts[a.ID] = cloneBrowserTestAccount(a)
	s.claims[a.GetExtraString("browser_id_preauth_id")] = a.ID
	if s.fail == "after_commit" {
		s.fail = ""
		return errors.New("injected lost acknowledgement")
	}
	return nil
}
func (s *browserStoreTest) Bootstrap(_ context.Context, id, scope string, snap chatgptcookies.Snapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail == "bootstrap" {
		s.fail = ""
		return errors.New("injected redis outage")
	}
	if s.bootstrapped[id] == scope {
		return nil
	}
	snap.ScopeKey = scope
	snap.Epoch = "installed:" + id
	snap.Revision = 1
	s.snapshots[scope] = snap
	s.bootstrapped[id] = scope
	return nil
}
func (s *browserStoreTest) RebindPending(ctx context.Context, a *Account, generation int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.accounts[a.ID]
	if old == nil || browserNumber(old.Extra, "browser_id_gen") != generation {
		return ErrBrowserPreauthMismatch
	}
	if err := NormalizeBrowserIdentityRecord(ctx, old, a); err != nil {
		return err
	}
	s.accounts[a.ID] = cloneBrowserTestAccount(a)
	s.claims[a.GetExtraString("browser_id_preauth_id")] = a.ID
	return nil
}
func (s *browserStoreTest) MarkReady(_ context.Context, id int64, preauth string, generation int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.accounts[id]; a.GetExtraString("browser_id_preauth_id") != preauth || browserNumber(a.Extra, "browser_id_gen") != generation {
		return ErrBrowserPreauthMismatch
	}
	if s.fail == "ready" {
		s.fail = ""
		return errors.New("injected ready failure")
	}
	s.accounts[id].Extra["browser_id_handover_status"] = "ready"
	s.accounts[id].Schedulable = true
	return nil
}
func browserTestInput() *Account {
	return &Account{Name: "test", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "test-access", "refresh_token": "test-refresh", "chatgpt_account_id": "stable-subject"}, Extra: map[string]any{}, Schedulable: true, Status: StatusActive, Concurrency: 5}
}
func prepareBrowserTest(t *testing.T, s *BrowserIdentityService) string {
	t.Helper()
	id, err := s.Prepare(context.Background(), "admin:7", BrowserPreauthInput{Platform: PlatformOpenAI, Mode: "auto", Language: "en-US"})
	require.NoError(t, err)
	require.NoError(t, s.RecordAuthorization(context.Background(), id, "admin:7", PlatformOpenAI, nil, browserTestInput().Credentials))
	return id
}
func expireBrowserAttempt(t *testing.T, store *browserStoreTest, id string) {
	t.Helper()
	store.mu.Lock()
	defer store.mu.Unlock()
	var session browserPreauthSession
	require.NoError(t, json.Unmarshal([]byte(store.records[id]), &session))
	session.AttemptExpires = time.Now().Add(-time.Minute)
	raw, _ := json.Marshal(session)
	store.records[id] = string(raw)
}

func TestBrowserHandoverFaultRecoveryAndIdempotency(t *testing.T) {
	for _, failure := range []string{"", "before_commit", "after_commit", "bootstrap", "ready", "bound"} {
		t.Run(failure, func(t *testing.T) {
			s, store := newBrowserTestService(t)
			id := prepareBrowserTest(t, s)
			store.fail = failure
			a, err := s.ClaimAccount(context.Background(), id, "admin:7", browserTestInput(), []int64{2, 3})
			if err != nil {
				expireBrowserAttempt(t, store, id)
				a, err = s.ClaimAccount(context.Background(), id, "admin:7", browserTestInput(), []int64{2, 3})
			}
			require.NoError(t, err)
			require.Equal(t, "ready", a.GetExtraString("browser_id_handover_status"))
			require.True(t, a.Schedulable)
			require.Equal(t, []int64{2, 3}, a.GroupIDs)
			again, err := s.ClaimAccount(context.Background(), id, "admin:7", browserTestInput(), []int64{3, 2})
			require.NoError(t, err)
			require.Equal(t, a.ID, again.ID)
			require.Len(t, store.accounts, 1)
			delete(store.records, id)
			again, err = s.ClaimAccount(context.Background(), id, "admin:7", browserTestInput(), []int64{2, 3})
			require.NoError(t, err)
			require.Equal(t, a.ID, again.ID)
			require.Len(t, store.accounts, 1)
		})
	}
}

func TestBrowserHandoverContextTampering(t *testing.T) {
	s, _ := newBrowserTestService(t)
	id := prepareBrowserTest(t, s)
	_, err := s.ClaimAccount(context.Background(), id, "admin:8", browserTestInput(), nil)
	require.ErrorIs(t, err, ErrBrowserPreauthMismatch)
	wrong := browserTestInput()
	wrong.Credentials["access_token"] = "other-account"
	_, err = s.ClaimAccount(context.Background(), id, "admin:7", wrong, nil)
	require.ErrorIs(t, err, ErrBrowserPreauthMismatch)
	_, err = s.ClaimAccount(context.Background(), id, "admin:7", browserTestInput(), []int64{2})
	require.NoError(t, err)
	_, err = s.ClaimAccount(context.Background(), id, "admin:7", browserTestInput(), []int64{3})
	require.ErrorIs(t, err, ErrBrowserPreauthMismatch)
}

func TestBrowserIdentityManagedFieldsAndRefresh(t *testing.T) {
	ctx := context.Background()
	a := browserTestInput()
	a.ID = 7
	a.Extra = map[string]any{"browser_id_mode": "auto", "browser_id_seed": "spoofed", "browser_id_gen": 999, "browser_id_template": "chrome120-win11"}
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, nil, a))
	require.NotEqual(t, "spoofed", a.GetExtraString("browser_id_seed"))
	require.Equal(t, int64(1), browserNumber(a.Extra, "browser_id_gen"))
	require.Equal(t, browserid.ChooseTemplate(a.GetExtraString("browser_id_seed")).ID, a.GetExtraString("browser_id_template"))
	refreshed, err := PreserveBrowserRefreshSubject(a, map[string]any{"access_token": "refreshed"})
	require.NoError(t, err)
	require.Equal(t, "stable-subject", refreshed["chatgpt_account_id"])
	next := cloneBrowserTestAccount(a)
	next.Credentials = refreshed
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, a, next))
	require.Equal(t, int64(1), browserNumber(next.Extra, "browser_id_gen"))
	next.Credentials["chatgpt_account_id"] = "other-subject"
	require.NoError(t, NormalizeBrowserIdentityRecord(WithBrowserIdentityEdit(ctx), a, next))
	require.Equal(t, int64(2), browserNumber(next.Extra, "browser_id_gen"))
	require.NotEqual(t, a.GetExtraString("browser_id_seed"), next.GetExtraString("browser_id_seed"))
	_, err = PreserveBrowserRefreshSubject(a, map[string]any{"chatgpt_account_id": map[string]any{"bad": true}})
	require.Error(t, err)
	_, err = PreserveBrowserRefreshSubject(a, map[string]any{"chatgpt_account_id": "other"})
	require.Error(t, err)
}

func TestBrowserDisabledKeepsNativeAndPendingDoesNotAcquire(t *testing.T) {
	s, store := newBrowserTestService(t)
	a := browserTestInput()
	a.ID = 1
	store.accounts[1] = a
	ctx, release, err := s.AcquireAccount(context.Background(), a)
	require.NoError(t, err)
	release()
	require.Nil(t, browserid.Operation(ctx))
	a.Extra = map[string]any{"browser_id_mode": "auto"}
	require.NoError(t, NormalizeBrowserIdentityRecord(context.Background(), nil, a))
	a.Extra["browser_id_handover_status"] = "pending"
	store.accounts[1] = a
	_, _, err = s.AcquireAccount(context.Background(), a)
	require.ErrorIs(t, err, ErrBrowserHandoverExpired)
	require.NoError(t, s.SetEnabled(context.Background(), false))
	ctx, release, err = s.AcquireAccount(context.Background(), a)
	require.NoError(t, err)
	release()
	require.Nil(t, browserid.Operation(ctx))
	require.Zero(t, s.Stats().Leases)
}
