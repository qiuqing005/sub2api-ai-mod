package repository

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/cespare/xxhash/v2"
	"github.com/redis/go-redis/v9"
)

var _ service.StickyBindingAdmin = (*gatewayCache)(nil)

// Only scheduler keys are manageable. Response ownership, video jobs and
// other state share this Redis prefix and must never be listed or removed.
var (
	openAIStickyID  = regexp.MustCompile(`^openai:([0-9a-f]{16}|[0-9a-f]{64})$`)
	geminiStickyID  = regexp.MustCompile(`^gemini:([a-zA-Z0-9_-]{1,128}|digest:[a-zA-Z0-9_-]{1,8}:[a-zA-Z0-9_-]{1,8})$`)
	genericStickyID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
)

func adminStickyBinding(key string) (service.StickyBinding, bool) {
	var row service.StickyBinding
	rest, valid := strings.CutPrefix(key, stickySessionPrefix)
	group, id, ok := strings.Cut(rest, ":")
	gid, err := strconv.ParseInt(group, 10, 64)
	if !valid || !ok || err != nil || gid < 0 || strconv.FormatInt(gid, 10) != group {
		return row, false
	}
	switch {
	case openAIStickyID.MatchString(id):
		row.Kind = "openai"
		if len(id) == len("openai:")+64 {
			row.Kind = "openai_legacy"
		}
	case geminiStickyID.MatchString(id):
		row.Kind = "gemini"
	case genericStickyID.MatchString(id):
		row.Kind = "generic"
	default:
		return row, false
	}
	row.GroupID = gid
	// Only expose an opaque display identifier, never a client session ID.
	row.Session = fmt.Sprintf("%016x", xxhash.Sum64String(key))
	return row, true
}

// Compare against the account shown to the operator. A recently rebound
// session must survive. A primary tombstone suppresses legacy read fallback
// for the remainder of the maximum 10-minute legacy TTL.
const detachStickyBindingLua = `
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 0 end
if ARGV[2] == 'openai' then
  redis.call('SET', KEYS[1], '-1', 'EX', 600)
  return 1
end
return redis.call('DEL', KEYS[1])`

func (c *gatewayCache) ScanStickyBindings(ctx context.Context, f service.StickyBindingFilter) (service.StickyBindingPage, error) {
	return c.walkStickyBindings(ctx, f, false)
}

func (c *gatewayCache) DetachStickyBindings(ctx context.Context, f service.StickyBindingFilter) (service.StickyBindingPage, error) {
	if f.AccountID <= 0 || f.Session != "" && f.GroupID == nil {
		return service.StickyBindingPage{}, errors.New("missing sticky binding owner or group")
	}
	return c.walkStickyBindings(ctx, f, true)
}

func (c *gatewayCache) walkStickyBindings(ctx context.Context, f service.StickyBindingFilter, detach bool) (service.StickyBindingPage, error) {
	page := service.StickyBindingPage{Items: []service.StickyBinding{}}
	cursor := f.Cursor
	pattern := stickySessionPrefix + "*"
	if f.GroupID != nil {
		pattern = buildSessionKey(*f.GroupID, "*")
	}
	// SCAN is incremental. Cap the work even when no keys match the filter.
	for pass := 0; pass < 12; pass++ {
		keys, next, err := c.rdb.Scan(ctx, cursor, pattern, 128).Result()
		if err != nil {
			return page, err
		}
		cursor = next
		pipe := c.rdb.Pipeline()
		type pending struct {
			row service.StickyBinding
			id  *redis.StringCmd
			ttl *redis.DurationCmd
			del *redis.Cmd
		}
		batch := make([]pending, 0, len(keys))
		for _, key := range keys {
			row, ok := adminStickyBinding(key)
			if !ok || f.Session != "" && row.Session != f.Session {
				continue
			}
			p := pending{row: row}
			if detach {
				p.del = pipe.Eval(ctx, detachStickyBindingLua, []string{key}, f.AccountID, row.Kind)
			} else {
				p.id = pipe.Get(ctx, key)
				p.ttl = pipe.TTL(ctx, key)
			}
			batch = append(batch, p)
		}
		if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
			return page, err
		}
		for _, p := range batch {
			if detach {
				deleted, err := p.del.Int()
				if err != nil {
					return page, err
				}
				page.Detached += deleted
				continue
			}
			owner, err := p.id.Int64()
			if err != nil || owner <= 0 || f.AccountID > 0 && f.AccountID != owner {
				continue
			}
			p.row.AccountID = owner
			p.row.TTL = int64(p.ttl.Val() / time.Second)
			page.Items = append(page.Items, p.row)
		}
		if cursor == 0 || len(page.Items) >= 50 || f.Session != "" && page.Detached > 0 {
			break
		}
	}
	if cursor != 0 && !(f.Session != "" && page.Detached > 0) {
		page.Next = strconv.FormatUint(cursor, 10)
	}
	return page, nil
}
