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
//	usage:inflight:users           SET   有在途请求的 userID，管理员列表只读这个集合
//	usage:inflight:done:{uid}:{id} STRING 结束墓碑，挡住迟到的刷新把行写回来
//
// ponytail: 管理员一次最多展开 500 个用户。超过再改成按用户分页，不要 SCAN。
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
if redis.call('EXISTS', KEYS[2]) ~= 0 then return 0 end
redis.call('HSET', KEYS[1], ARGV[1], ARGV[2])
redis.call('PEXPIRE', KEYS[1], ARGV[3])
redis.call('SADD', KEYS[3], ARGV[4])
return 1`)
var inflightDelete = redis.NewScript(`
redis.call('SET', KEYS[2], '1', 'PX', ARGV[2])
redis.call('HDEL', KEYS[1], ARGV[1])
if redis.call('HLEN', KEYS[1]) == 0 then redis.call('SREM', KEYS[3], ARGV[3]) end
return 1`)
var inflightPrune = redis.NewScript(`
for i=2,#ARGV,2 do
  if redis.call('HGET', KEYS[1], ARGV[i]) == ARGV[i+1] then redis.call('HDEL', KEYS[1], ARGV[i]) end
end
if redis.call('HLEN', KEYS[1]) == 0 then redis.call('SREM', KEYS[2], ARGV[1]) end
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
func usageInflightLive(snap service.UsageInflightSnapshot, now time.Time) bool {
	if snap.ExpiresAtMs > 0 && snap.ExpiresAtMs <= now.UnixMilli() {
		return false
	}
	stamp := snap.UpdatedAt
	if stamp.IsZero() {
		stamp = snap.StartedAt
	}
	return !stamp.IsZero() && now.Sub(stamp) <= usageInflightHeartbeatStale
}

func usageInflightHashKey(userID int64) string {
	return fmt.Sprintf("usage:inflight:{%d}", userID)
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
	hashKey := usageInflightHashKey(snap.UserID)
	return inflightSave.Run(ctx, c.rdb, []string{hashKey, usageInflightDoneKey(snap.UserID, snap.RequestID), usageInflightUsersKey},
		snap.RequestID, payload, usageInflightTTL.Milliseconds(), snap.UserID).Err()
}

func (c *usageInflightCache) Delete(ctx context.Context, userID int64, requestID string) error {
	if c == nil || c.rdb == nil || userID <= 0 || requestID == "" {
		return nil
	}
	return inflightDelete.Run(ctx, c.rdb, []string{usageInflightHashKey(userID), usageInflightDoneKey(userID, requestID), usageInflightUsersKey},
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
			_ = inflightPrune.Run(ctx, c.rdb, []string{hashKey, usageInflightUsersKey}, userID).Err()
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
		_ = inflightPrune.Run(ctx, c.rdb, []string{hashKey, usageInflightUsersKey}, expired...).Err()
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
	if _, err = pipe.Exec(ctx); err != nil && err != redis.Nil {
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
			inflightPrune.Eval(ctx, clean, []string{usageInflightHashKey(id), usageInflightUsersKey}, args...)
		}
		_, _ = clean.Exec(ctx)
	}
	return out, nil
}
