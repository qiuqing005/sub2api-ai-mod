package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

// 在途请求展示，和余额预留不是同一组 key。
//
//	usage:inflight:{uid}           HASH  field=requestID value=JSON
//	usage:inflight:live:{uid}      ZSET  requestID -> heartbeat deadline (ms)
//	usage:inflight:filter:{uid}    HASH  requestID -> filter fields only
//	usage:inflight:users           SET   有在途请求的 userID，管理员列表只读这个集合
//	usage:inflight:done:{uid}:{id} STRING 结束墓碑，挡住迟到的刷新把行写回来
//
// 管理员单次读取最多 500 个用户。分页和计数只遍历在途用户集合，不扫描 Redis 键空间。
const (
	usageInflightUsersKey = "usage:inflight:users"
	usageInflightTTL      = time.Hour
	usageInflightDoneTTL  = 2 * time.Minute
	usageInflightUserCap  = 500
)

type usageInflightCache struct {
	rdb *redis.Client
}

func NewUsageInflightCache(rdb *redis.Client) service.UsageInflightStore {
	return &usageInflightCache{rdb: rdb}
}

const usageInflightHeartbeatStale = 60 * time.Second

// A heartbeat may race completion on another goroutine. The tombstone check,
// row write and membership update must be one Redis operation.
var inflightSave = redis.NewScript(`
if redis.call('EXISTS', KEYS[5]) ~= 0 then return 0 end
redis.call('HSET', KEYS[1], ARGV[1], ARGV[2])
redis.call('ZADD', KEYS[2], ARGV[5], ARGV[1])
redis.call('HSET', KEYS[3], ARGV[1], ARGV[6])
for i=1,3 do redis.call('PEXPIRE', KEYS[i], ARGV[3]) end
redis.call('SADD', KEYS[4], ARGV[4])
return 1`)
var inflightDelete = redis.NewScript(`
redis.call('SET', KEYS[5], '1', 'PX', ARGV[2])
redis.call('HDEL', KEYS[1], ARGV[1])
redis.call('ZREM', KEYS[2], ARGV[1])
redis.call('HDEL', KEYS[3], ARGV[1])
if redis.call('HLEN', KEYS[1]) == 0 then redis.call('SREM', KEYS[4], ARGV[3]) end
return 1`)
var inflightPrune = redis.NewScript(`
for i=2,#ARGV,2 do
  if redis.call('HGET', KEYS[1], ARGV[i]) == ARGV[i+1] then
    redis.call('HDEL', KEYS[1], ARGV[i])
    redis.call('ZREM', KEYS[2], ARGV[i])
    redis.call('HDEL', KEYS[3], ARGV[i])
  end
end
if redis.call('HLEN', KEYS[1]) == 0 then redis.call('SREM', KEYS[4], ARGV[1]) end
return 1`)

// Bound the response before it crosses the wire. SSCAN's COUNT is only a
// hint, and a compact set may be returned in one batch.
var inflightIndexMembers = redis.NewScript(`
local cap = tonumber(ARGV[1])
local cursor, members, seen = '0', {}, {}
repeat
  local batch = redis.call('SSCAN', KEYS[1], cursor, 'COUNT', cap)
  cursor = batch[1]
  for _, id in ipairs(batch[2]) do
    if not seen[id] then
      seen[id] = true
      members[#members + 1] = id
      if #members == cap then return members end
    end
  end
until cursor == '0'
return members`)

// usageInflightLive 超过 1 分钟没有心跳的行当结束。旧数据没有 updated_at，就用开始时间。
func usageInflightDeadline(snap service.UsageInflightSnapshot) time.Time {
	stamp := snap.UpdatedAt
	if stamp.IsZero() {
		stamp = snap.StartedAt
	}
	return stamp.Add(usageInflightHeartbeatStale)
}

func usageInflightLive(snap service.UsageInflightSnapshot, now time.Time) bool {
	return (snap.ExpiresAtMs <= 0 || snap.ExpiresAtMs > now.UnixMilli()) && !usageInflightDeadline(snap).Before(now)
}

func usageInflightHashKey(userID int64) string {
	return fmt.Sprintf("usage:inflight:{%d}", userID)
}

func usageInflightKeys(userID int64) []string {
	return []string{usageInflightHashKey(userID), fmt.Sprintf("usage:inflight:live:{%d}", userID),
		fmt.Sprintf("usage:inflight:filter:{%d}", userID), usageInflightUsersKey}
}

func usageInflightDoneKey(userID int64, requestID string) string {
	return fmt.Sprintf("usage:inflight:done:{%d}:%s", userID, requestID)
}

func (c *usageInflightCache) Save(ctx context.Context, snap service.UsageInflightSnapshot) error {
	if c == nil || c.rdb == nil || snap.UserID <= 0 || snap.RequestID == "" {
		return nil
	}
	snap.ExpiresAtMs = time.Now().Add(usageInflightTTL).UnixMilli()
	payload, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	fields, err := json.Marshal(inflightFilterFields{snap.APIKeyID, snap.GroupID, snap.AccountID, snap.Model, snap.Stream, snap.WebSocket})
	if err != nil {
		return err
	}
	keys := append(usageInflightKeys(snap.UserID), usageInflightDoneKey(snap.UserID, snap.RequestID))
	deadline := min(usageInflightDeadline(snap).UnixMilli(), snap.ExpiresAtMs-1)
	return inflightSave.Run(ctx, c.rdb, keys, snap.RequestID, payload, usageInflightTTL.Milliseconds(), snap.UserID, deadline, fields).Err()
}

func (c *usageInflightCache) Delete(ctx context.Context, userID int64, requestID string) error {
	if c == nil || c.rdb == nil || userID <= 0 || requestID == "" {
		return nil
	}
	return inflightDelete.Run(ctx, c.rdb, append(usageInflightKeys(userID), usageInflightDoneKey(userID, requestID)),
		requestID, usageInflightDoneTTL.Milliseconds(), userID).Err()
}

func (c *usageInflightCache) ListUser(ctx context.Context, userID int64) ([]service.UsageInflightSnapshot, error) {
	if c == nil || c.rdb == nil || userID <= 0 {
		return nil, nil
	}
	hashKey := usageInflightHashKey(userID)
	raw, err := c.rdb.HGetAll(ctx, hashKey).Result()
	if err != nil || len(raw) == 0 {
		if err == nil {
			_ = inflightPrune.Run(ctx, c.rdb, usageInflightKeys(userID), userID).Err()
		}
		return nil, err
	}
	now := time.Now()
	out := make([]service.UsageInflightSnapshot, 0, len(raw))
	expired := []any{userID}
	for field, payload := range raw {
		var snap service.UsageInflightSnapshot
		if json.Unmarshal([]byte(payload), &snap) != nil || snap.UserID != userID || !usageInflightLive(snap, now) {
			expired = append(expired, field, payload)
			continue
		}
		out = append(out, snap)
	}
	if len(expired) > 1 {
		_ = inflightPrune.Run(ctx, c.rdb, usageInflightKeys(userID), expired...).Err()
	}
	return out, nil
}

func (c *usageInflightCache) ListAll(ctx context.Context) ([]service.UsageInflightSnapshot, error) {
	if c == nil || c.rdb == nil {
		return nil, nil
	}
	ids, err := inflightIndexMembers.Run(ctx, c.rdb, []string{usageInflightUsersKey}, usageInflightUserCap).StringSlice()
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	return c.listOwners(ctx, ids)
}

// SSCAN can return duplicates and COUNT is a hint, not a hard batch limit.
func (c *usageInflightCache) walkOwners(ctx context.Context, visit func([]string) error) error {
	var cursor uint64
	seen := make(map[string]struct{})
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		ids, next, err := c.rdb.SScan(ctx, usageInflightUsersKey, cursor, "", usageInflightUserCap).Result()
		if err != nil {
			return err
		}
		batch := ids[:0]
		for _, id := range ids {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				batch = append(batch, id)
			}
		}
		for len(batch) > 0 {
			n := min(len(batch), usageInflightUserCap)
			if err := visit(batch[:n]); err != nil {
				return err
			}
			batch = batch[n:]
		}
		if next == 0 {
			return nil
		}
		cursor = next
	}
}

func (c *usageInflightCache) VisitInflightBatches(ctx context.Context, visit func([]service.UsageInflightSnapshot)) error {
	if c == nil || c.rdb == nil {
		return fmt.Errorf("inflight store unavailable")
	}
	return c.walkOwners(ctx, func(ids []string) error {
		rows, err := c.listOwners(ctx, ids)
		if err == nil {
			visit(rows)
		}
		return err
	})
}

func (c *usageInflightCache) listOwners(ctx context.Context, ids []string) ([]service.UsageInflightSnapshot, error) {
	pipe := c.rdb.Pipeline()
	type inflightHashCmd struct {
		userID int64
		cmd    *redis.MapStringStringCmd
	}
	cmds := make([]inflightHashCmd, 0, len(ids))
	for _, id := range ids {
		userID, convErr := strconv.ParseInt(id, 10, 64)
		if convErr != nil || userID <= 0 {
			pipe.SRem(ctx, usageInflightUsersKey, id)
			continue
		}
		cmds = append(cmds, inflightHashCmd{userID: userID, cmd: pipe.HGetAll(ctx, usageInflightHashKey(userID))})
	}
	if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
		return nil, err
	}
	now := time.Now()
	out := make([]service.UsageInflightSnapshot, 0, len(cmds))
	prunes := map[int64][]any{}
	for _, item := range cmds {
		raw, cmdErr := item.cmd.Result()
		if cmdErr != nil || len(raw) == 0 {
			if cmdErr == nil || cmdErr == redis.Nil {
				prunes[item.userID] = []any{item.userID}
			}
			continue
		}
		for field, payload := range raw {
			var snap service.UsageInflightSnapshot
			if json.Unmarshal([]byte(payload), &snap) != nil || snap.UserID != item.userID || !usageInflightLive(snap, now) {
				if prunes[item.userID] == nil {
					prunes[item.userID] = []any{item.userID}
				}
				prunes[item.userID] = append(prunes[item.userID], field, payload)
				continue
			}
			out = append(out, snap)
		}
	}
	if len(prunes) > 0 {
		clean := c.rdb.Pipeline()
		for id, args := range prunes {
			inflightPrune.Eval(ctx, clean, usageInflightKeys(id), args...)
		}
		_, _ = clean.Exec(ctx)
	}
	return out, nil
}
