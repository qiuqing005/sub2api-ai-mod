package repository

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

type inflightFilterFields struct {
	APIKeyID  int64  `json:"k,omitempty"`
	GroupID   int64  `json:"g,omitempty"`
	AccountID int64  `json:"a,omitempty"`
	Model     string `json:"m,omitempty"`
	Stream    bool   `json:"s,omitempty"`
	WebSocket bool   `json:"w,omitempty"`
}

// Check the index in the same read as the count. Old writers or evicted
// indexes must not turn a nonempty snapshot hash into a successful zero.
var usageInflightCountScript = redis.NewScript(`
local total, fields = 0, {}
for i=2,#KEYS,3 do
  local n = redis.call('HLEN', KEYS[i])
  if n == 0 then
    redis.call('SREM', KEYS[1], ARGV[3+(i-2)/3])
  elseif n ~= redis.call('ZCARD', KEYS[i+1]) then
    return redis.error_reply('inflight index incomplete')
  elseif ARGV[2] == '0' then
    total = total + redis.call('ZCOUNT', KEYS[i+1], ARGV[1], '+inf')
  else
    for _, id in ipairs(redis.call('ZRANGEBYSCORE', KEYS[i+1], ARGV[1], '+inf')) do
      local data = redis.call('HGET', KEYS[i+2], id)
      if not data then return redis.error_reply('inflight filter incomplete') end
      fields[#fields+1] = id
      fields[#fields+1] = data
    end
  end
end
if ARGV[2] == '0' then return total end
return fields`)

func (c *usageInflightCache) Count(ctx context.Context, userID int64, filter service.UsageInflightFilter) (int, error) {
	if c == nil || c.rdb == nil || userID < 0 {
		return 0, errors.New("inflight count unavailable")
	}
	now := time.Now().UnixMilli()
	if userID > 0 {
		return c.countOwners(ctx, []string{strconv.FormatInt(userID, 10)}, filter, now)
	}
	total := 0
	err := c.walkOwners(ctx, func(ids []string) error {
		n, err := c.countOwners(ctx, ids, filter, now)
		total += n
		return err
	})
	if err != nil {
		return 0, err
	}
	return total, nil
}

func (c *usageInflightCache) countOwners(ctx context.Context, ids []string, filter service.UsageInflightFilter, now int64) (int, error) {
	total := 0
	// Bound each script and check cancellation between batches. The common
	// unfiltered read returns one integer, regardless of request volume.
	for len(ids) > 0 {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		size := min(32, len(ids))
		keys := []string{usageInflightUsersKey}
		args := []any{now, filter.HasFilters()}
		for _, id := range ids[:size] {
			uid, err := strconv.ParseInt(id, 10, 64)
			if err != nil || uid <= 0 {
				return 0, errors.New("invalid inflight owner")
			}
			keys = append(keys, usageInflightKeys(uid)[:3]...)
			args = append(args, id)
		}
		batch := ids[:size]
		ids = ids[size:]
		cmd := usageInflightCountScript.Run(ctx, c.rdb, keys, args...)
		// During a rolling update old processes still publish snapshots without
		// indexes. Only re-read this batch, never persist guessed index entries.
		if redis.HasErrorPrefix(cmd.Err(), "inflight index incomplete") {
			n, err := c.countLegacyBatch(ctx, batch, filter, time.UnixMilli(now))
			if err != nil {
				return 0, err
			}
			total += n
			continue
		}
		if !filter.HasFilters() {
			n, err := cmd.Int()
			if err != nil {
				return 0, err
			}
			total += n
			continue
		}
		values, err := cmd.StringSlice()
		if err != nil {
			return 0, err
		}
		for i := 0; i < len(values); i += 2 {
			var f inflightFilterFields
			if err := json.Unmarshal([]byte(values[i+1]), &f); err != nil {
				return 0, err
			}
			if filter.Matches(&service.UsageInflightSnapshot{
				RequestID: values[i], APIKeyID: f.APIKeyID, GroupID: f.GroupID,
				AccountID: f.AccountID, Model: f.Model, Stream: f.Stream, WebSocket: f.WebSocket,
			}) {
				total++
			}
		}
	}
	return total, nil
}

func (c *usageInflightCache) countLegacyBatch(ctx context.Context, owners []string, filter service.UsageInflightFilter, now time.Time) (int, error) {
	pipe := c.rdb.Pipeline()
	queries := make(map[int64]*redis.MapStringStringCmd, len(owners))
	for _, id := range owners {
		uid, err := strconv.ParseInt(id, 10, 64)
		if err != nil || uid <= 0 {
			return 0, errors.New("invalid inflight owner")
		}
		queries[uid] = pipe.HGetAll(ctx, usageInflightHashKey(uid))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return 0, err
	}
	total := 0
	for uid, query := range queries {
		for id, raw := range query.Val() {
			var row service.UsageInflightSnapshot
			if json.Unmarshal([]byte(raw), &row) != nil || row.UserID != uid || row.RequestID != id || id == "" {
				return 0, errors.New("invalid inflight snapshot")
			}
			if usageInflightLive(row, now) && filter.Matches(&row) {
				total++
			}
		}
	}
	return total, nil
}
