package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// Rule hits store their JSON state in both stores. Plain refresh reasons
// appear in Redis as the error_message of a status-less state.
var deleteOAuthRefreshCooldown = redis.NewScript(`
	local value = redis.call('GET', KEYS[1])
	if not value then return 0 end
	local ok, state = pcall(cjson.decode, value)
	if not ok or type(state) ~= 'table' or tonumber(state.until_unix) ~= tonumber(ARGV[1]) then return 0 end
	if value == ARGV[2] or (tonumber(state.status_code or 0) == 0 and state.error_message == ARGV[2]) then
		return redis.call('DEL', KEYS[1])
	end
	return 0
`)

func (c *tempUnschedCache) DeleteOAuthRefreshCooldownIfUnchanged(ctx context.Context, id int64, until time.Time, reason string) error {
	key := fmt.Sprintf("%s%d", tempUnschedPrefix, id)
	return deleteOAuthRefreshCooldown.Run(ctx, c.rdb, []string{key}, until.Unix(), reason).Err()
}
