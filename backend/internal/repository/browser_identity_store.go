package repository

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	dbaccount "github.com/Wei-Shaw/sub2api/ent/account"
	"github.com/Wei-Shaw/sub2api/internal/pkg/chatgptcookies"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

type browserIdentityStore struct {
	client   *dbent.Client
	redis    *redis.Client
	accounts service.AccountRepository
}

func NewBrowserIdentityStore(client *dbent.Client, rdb *redis.Client, accounts service.AccountRepository) service.BrowserIdentityStore {
	return &browserIdentityStore{client: client, redis: rdb, accounts: accounts}
}

func browserStoreKey(kind, scope string) string {
	sum := sha256.Sum256([]byte(scope))
	return fmt.Sprintf("browser_identity:%s:%x", kind, sum)
}

func (s *browserIdentityStore) Load(ctx context.Context, scope string) (chatgptcookies.Snapshot, error) {
	key := browserStoreKey("cookies", scope)
	for i := 0; i < 3; i++ {
		raw, err := s.redis.Get(ctx, key).Result()
		if err == nil {
			var snap chatgptcookies.Snapshot
			if err = json.Unmarshal([]byte(raw), &snap); err != nil {
				return snap, err
			}
			if snap.ScopeKey != scope {
				return snap, chatgptcookies.ErrSnapshotConflict
			}
			if snap.ValidUntil.After(time.Now()) {
				return snap, nil
			}
			// Delete only the expired value we observed, never a concurrent update.
			_, err = s.redis.Eval(ctx, `if redis.call('GET',KEYS[1])==ARGV[1] then return redis.call('DEL',KEYS[1]) end return 0`, []string{key}, raw).Result()
			if err != nil {
				return snap, err
			}
		} else if !errors.Is(err, redis.Nil) {
			return chatgptcookies.Snapshot{}, err
		}
		now := time.Now()
		snap := chatgptcookies.Snapshot{ScopeKey: scope, Epoch: uuid.NewString(), Revision: 1, CapturedAt: now, ValidUntil: now.Add(30 * time.Minute)}
		data, _ := json.Marshal(snap)
		ok, err := s.redis.SetNX(ctx, key, data, 30*time.Minute).Result()
		if err != nil {
			return snap, err
		}
		if ok {
			return snap, nil
		}
	}
	return chatgptcookies.Snapshot{}, chatgptcookies.ErrSnapshotConflict
}

func (s *browserIdentityStore) CAS(ctx context.Context, old, next chatgptcookies.Snapshot) (chatgptcookies.Snapshot, bool, error) {
	if old.ScopeKey != next.ScopeKey || old.Epoch != next.Epoch {
		return next, false, chatgptcookies.ErrSnapshotConflict
	}
	next.Revision = old.Revision + 1
	data, err := json.Marshal(next)
	if err != nil {
		return next, false, err
	}
	ttl := time.Until(next.ValidUntil).Milliseconds()
	if ttl <= 0 {
		return next, false, chatgptcookies.ErrSnapshotConflict
	}
	const script = `local raw=redis.call('GET',KEYS[1]); if not raw then return 0 end; local s=cjson.decode(raw); if s.Epoch~=ARGV[1] or s.Revision~=tonumber(ARGV[2]) then return 0 end; redis.call('SET',KEYS[1],ARGV[3],'PX',ARGV[4]); return 1`
	result, err := s.redis.Eval(ctx, script, []string{browserStoreKey("cookies", old.ScopeKey)}, old.Epoch, old.Revision, data, ttl).Int()
	return next, result == 1, err
}

func (s *browserIdentityStore) Record(ctx context.Context, id string) (string, error) {
	raw, err := s.redis.Get(ctx, browserStoreKey("session", id)).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return raw, err
}
func (s *browserIdentityStore) SaveRecord(ctx context.Context, id, old, next string, ttl time.Duration) (bool, error) {
	var metadata struct{ Operator, State string }
	if json.Unmarshal([]byte(next), &metadata) != nil || metadata.Operator == "" {
		return false, service.ErrBrowserPreauthMismatch
	}
	const script = `
local value=redis.call('GET',KEYS[1]); if (value or '')~=ARGV[1] then return 0 end
local now=tonumber(ARGV[4]); local active=ARGV[5]~='bound'
redis.call('ZREMRANGEBYSCORE',KEYS[2],'-inf',now); redis.call('ZREMRANGEBYSCORE',KEYS[3],'-inf',now)
if not value and active then
  if redis.call('ZCARD',KEYS[2])>=2048 or redis.call('ZCARD',KEYS[3])>=64 then return -1 end
  local rate=redis.call('INCR',KEYS[4]); if rate==1 then redis.call('EXPIRE',KEYS[4],120) end
  if rate>60 then return -1 end
end
if active then
  local untilAt=now+tonumber(ARGV[3])
  redis.call('ZADD',KEYS[2],untilAt,KEYS[1]); redis.call('ZADD',KEYS[3],untilAt,KEYS[1]); redis.call('EXPIRE',KEYS[3],86400)
else redis.call('ZREM',KEYS[2],KEYS[1]); redis.call('ZREM',KEYS[3],KEYS[1]) end
redis.call('SET',KEYS[1],ARGV[2],'PX',ARGV[3]); return 1`
	now := time.Now()
	n, err := s.redis.Eval(ctx, script, []string{browserStoreKey("session", id), "browser_identity:active", browserStoreKey("active", metadata.Operator), browserStoreKey("rate", metadata.Operator+now.UTC().Format("200601021504"))}, old, next, ttl.Milliseconds(), now.UnixMilli(), metadata.State).Int()
	if err == nil && n == -1 {
		return false, fmt.Errorf("browser authorization capacity reached; retry later")
	}
	return n == 1, err
}
func (s *browserIdentityStore) Bootstrap(ctx context.Context, preauth, scope string, snapshot chatgptcookies.Snapshot) error {
	if !snapshot.ValidUntil.After(time.Now()) {
		return service.ErrBrowserHandoverExpired
	}
	snapshot.ScopeKey = scope
	snapshot.Epoch = uuid.NewString()
	snapshot.Revision = 1
	data, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	const script = `local marker=redis.call('GET',KEYS[2]); if marker then if marker~=ARGV[1] then return -1 end; if redis.call('EXISTS',KEYS[1])==1 then return 1 end; return -1 end; if redis.call('EXISTS',KEYS[1])==1 then return -1 end; redis.call('SET',KEYS[1],ARGV[2],'PX',ARGV[3]); redis.call('SET',KEYS[2],ARGV[1],'EX',86400); return 1`
	n, err := s.redis.Eval(ctx, script, []string{browserStoreKey("cookies", scope), browserStoreKey("bootstrap", preauth)}, scope, data, time.Until(snapshot.ValidUntil).Milliseconds()).Int()
	if err != nil {
		return err
	}
	if n != 1 {
		return chatgptcookies.ErrSnapshotConflict
	}
	return nil
}

func (s *browserIdentityStore) FindPreauthAccount(ctx context.Context, id string) (*service.Account, error) {
	rows, err := s.client.QueryContext(ctx, `SELECT account_id FROM browser_identity_claims WHERE preauth_id=$1`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var accountID int64
	if err := rows.Scan(&accountID); err != nil {
		return nil, err
	}
	_ = rows.Close()
	a, err := s.accounts.GetByID(ctx, accountID)
	if errors.Is(err, service.ErrAccountNotFound) {
		return nil, service.ErrBrowserPreauthMismatch
	}
	return a, err
}
func (s *browserIdentityStore) CreatePending(ctx context.Context, a *service.Account, groups []int64) error {
	repo, ok := s.accounts.(*accountRepository)
	if !ok {
		return fmt.Errorf("atomic account creation unavailable")
	}
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	creator := *repo
	creator.client, creator.sql = tx.Client(), tx.Client()
	txCtx := dbent.NewTxContext(ctx, tx)
	bindings := make([]service.AccountGroup, 0, len(groups))
	for _, id := range groups {
		bindings = append(bindings, service.AccountGroup{GroupID: id, Priority: a.Priority})
	}
	if err := creator.CreateWithAccountGroups(txCtx, a, bindings); err != nil {
		return err
	}
	if _, err := tx.Client().ExecContext(ctx, `INSERT INTO browser_identity_claims(preauth_id,account_id) VALUES($1,$2)`, a.GetExtraString("browser_id_preauth_id"), a.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *browserIdentityStore) RebindPending(ctx context.Context, a *service.Account, generation int64) error {
	repo, ok := s.accounts.(*accountRepository)
	if !ok {
		return fmt.Errorf("atomic browser reauthorization unavailable")
	}
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	row, err := tx.Client().Account.Query().Where(dbaccount.IDEQ(a.ID), dbaccount.DeletedAtIsNil()).ForUpdate().Only(ctx)
	if err != nil {
		return err
	}
	current := accountEntityToService(row)
	proxyChanged := (current.ProxyID == nil) != (a.ProxyID == nil)
	if current.ProxyID != nil && a.ProxyID != nil {
		proxyChanged = *current.ProxyID != *a.ProxyID
	}
	if service.BrowserIdentityForAccount(current).Generation != generation || current.Platform != a.Platform || proxyChanged {
		return service.ErrBrowserPreauthMismatch
	}
	// Merge only authorization data into the locked row. Concurrent quota,
	// suspension, scheduling and group changes keep their current values.
	resume := current.Schedulable
	if current.GetExtraString("browser_id_handover_status") == "pending" {
		resume, _ = current.Extra["browser_id_resume_schedulable"].(bool)
	}
	current.Type, current.Credentials = a.Type, a.Credentials
	if current.Extra == nil {
		current.Extra = map[string]any{}
	}
	for k, v := range a.Extra {
		if strings.HasPrefix(k, "browser_id_") {
			current.Extra[k] = v
		}
	}
	for _, k := range []string{"org_uuid", "account_uuid", "email_address"} {
		if v, ok := a.Extra[k]; ok {
			current.Extra[k] = v
		}
	}
	current.Extra["browser_id_resume_schedulable"] = resume
	current.Schedulable = false
	updater := *repo
	updater.client, updater.sql = tx.Client(), tx.Client()
	if err := updater.Update(dbent.NewTxContext(ctx, tx), current); err != nil {
		return err
	}
	if _, err := tx.Client().ExecContext(ctx, `INSERT INTO browser_identity_claims(preauth_id,account_id) VALUES($1,$2)`, current.GetExtraString("browser_id_preauth_id"), current.ID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	*a = *current
	return nil
}

func (s *browserIdentityStore) MarkReady(ctx context.Context, id int64, preauth string, generation int64) error {
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Client().ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(extra,'{browser_id_handover_status}','"ready"')-'browser_id_resume_schedulable', schedulable=COALESCE((extra->>'browser_id_resume_schedulable'='true' AND status='active'),false), updated_at=NOW() WHERE id=$1 AND extra->>'browser_id_preauth_id'=$2 AND extra->>'browser_id_handover_status'='pending' AND extra->>'browser_id_gen'=$3 AND deleted_at IS NULL`, id, preauth, strconv.FormatInt(generation, 10))
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		a, err := s.accounts.GetByID(ctx, id)
		if err != nil {
			return err
		}
		if a.GetExtraString("browser_id_handover_status") != "ready" || a.GetExtraString("browser_id_preauth_id") != preauth || service.BrowserIdentityForAccount(a).Generation != generation {
			return fmt.Errorf("browser identity handover conflict")
		}
	}
	if err := enqueueSchedulerOutbox(ctx, tx.Client(), service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if r, ok := s.accounts.(*accountRepository); ok {
		r.syncSchedulerAccountSnapshot(ctx, id)
	}
	return nil
}
func (s *browserIdentityStore) ResetIdentity(ctx context.Context, id int64) (*service.Account, error) {
	return s.updateBrowserVersion(ctx, id, service.ResetBrowserIdentityRecord)
}

func (s *browserIdentityStore) RestoreIdentity(ctx context.Context, id, generation, expected int64) (*service.Account, error) {
	return s.updateBrowserVersion(ctx, id, func(ctx context.Context, a *service.Account) error {
		return service.RestoreBrowserIdentityRecord(ctx, a, generation, expected)
	})
}

func (s *browserIdentityStore) updateBrowserVersion(ctx context.Context, id int64, update func(context.Context, *service.Account) error) (*service.Account, error) {
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	current, err := tx.Client().Account.Query().Where(dbaccount.IDEQ(id)).ForUpdate().Only(ctx)
	if err != nil {
		return nil, err
	}
	a := accountEntityToService(current)
	if err := update(ctx, a); err != nil {
		return nil, err
	}
	if _, err := tx.Client().Account.UpdateOneID(id).SetExtra(a.Extra).Save(ctx); err != nil {
		return nil, err
	}
	if err := enqueueSchedulerOutbox(ctx, tx.Client(), service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if r, ok := s.accounts.(*accountRepository); ok {
		r.syncSchedulerAccountSnapshot(ctx, id)
	}
	return s.accounts.GetByID(ctx, id)
}
