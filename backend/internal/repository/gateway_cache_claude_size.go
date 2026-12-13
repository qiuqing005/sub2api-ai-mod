package repository

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

const claudeSizeCachePrefix = "claude-size:{recovery-v1}:"
const claudeSizeCacheIndex = claudeSizeCachePrefix + "index"
const claudeSizeCacheMaxKeys = 2048
const claudeSizeRedisIOTimeout = 50 * time.Millisecond

// A fixed key budget bounds recovery memory independently of billing keys.
// Expiry cleanup is bounded per write; no server-wide scans or eviction changes.
const claudeSizeCachePruneLua = `
local expired = redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', ARGV[1], 'LIMIT', 0, 64)
for _, key in ipairs(expired) do
  redis.call('DEL', key)
  redis.call('ZREM', KEYS[1], key)
end
`

// Append trusted metadata without re-encoding the checkpoint: Redis cjson can
// round microsecond timestamps when it serializes existing large integers.
const claudeSizeNoticeMarkerLua = `
local function with_notice(payload, at, prefix_hash, rejected_bytes)
  return string.sub(payload, 1, -2)
    .. ',"notice_at":' .. string.format('%.0f', at)
    .. ',"notice_prefix_hash":' .. cjson.encode(prefix_hash)
    .. ',"rejected_request_bytes":' .. string.format('%.0f', rejected_bytes) .. '}'
end
`

var putClaudeSizeCacheScript = redis.NewScript(claudeSizeCachePruneLua + claudeSizeNoticeMarkerLua + `
local old = redis.call('GET', KEYS[2])
if not old and redis.call('ZCARD', KEYS[1]) >= tonumber(ARGV[4]) then return 0 end
local payload = ARGV[2]
if old and ARGV[5] == 'checkpoint' then
  local ok, decoded = pcall(cjson.decode, old)
  if not ok then return 0 end
  if tonumber(decoded.started_at or 0) >= tonumber(ARGV[6]) then return 0 end
  if tonumber(decoded.notice_at or 0) > 0 then
    local incoming = cjson.decode(payload)
    local reduced = tonumber(incoming.started_at) > tonumber(decoded.notice_at)
      and tonumber(incoming.request_bytes or 0) > 0
      and tonumber(incoming.request_bytes) < tonumber(decoded.rejected_request_bytes or 0)
      and incoming.prefix_hash ~= decoded.notice_prefix_hash
    if not reduced then
      payload = with_notice(payload, decoded.notice_at, decoded.notice_prefix_hash, decoded.rejected_request_bytes)
    end
  end
end
redis.call('SET', KEYS[2], payload, 'PX', ARGV[3])
redis.call('ZADD', KEYS[1], tonumber(ARGV[1]) + tonumber(ARGV[3]), KEYS[2])
redis.call('PEXPIRE', KEYS[1], 3600000)
return 1
`)

var claimClaudeSizeNoticeScript = redis.NewScript(claudeSizeCachePruneLua + claudeSizeNoticeMarkerLua + `
local raw = redis.call('GET', KEYS[2])
local ttl = redis.call('PTTL', KEYS[2])
if not raw or ttl <= 0 or redis.call('EXISTS', KEYS[3]) == 1 then return 0 end
local ok, checkpoint = pcall(cjson.decode, raw)
if not ok or tonumber(checkpoint.notice_at or 0) > 0 then return 0 end
if checkpoint.prefix_hash ~= ARGV[6] or tonumber(checkpoint.started_at) ~= tonumber(ARGV[7]) then return 0 end
if redis.call('ZCARD', KEYS[1]) + 1 > tonumber(ARGV[4]) then return 0 end
local marked = with_notice(raw, tonumber(ARGV[2]), checkpoint.prefix_hash, tonumber(ARGV[3]))
redis.call('SET', KEYS[2], marked, 'PX', ttl)
redis.call('SET', KEYS[3], '1', 'PX', ARGV[5])
redis.call('ZADD', KEYS[1], tonumber(ARGV[1]) + ttl, KEYS[2])
redis.call('ZADD', KEYS[1], tonumber(ARGV[1]) + tonumber(ARGV[5]), KEYS[3])
redis.call('PEXPIRE', KEYS[1], 3600000)
return 1
`)

func claudeSizeCacheKey(kind, digest string) (string, error) {
	if len(digest) != 64 {
		return "", errors.New("invalid Claude recovery digest")
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return "", errors.New("invalid Claude recovery digest")
	}
	return claudeSizeCachePrefix + kind + ":" + digest, nil
}

func (c *gatewayCache) getClaudeSizeCache(ctx context.Context, kind, digest string, out any) error {
	key, err := claudeSizeCacheKey(kind, digest)
	if err != nil {
		return err
	}
	// go-redis may ignore context deadlines for socket I/O by default. A
	// per-operation clone shares the pool but bounds this optional cache's I/O
	// without changing billing/concurrency Redis client settings.
	body, err := c.rdb.WithTimeout(claudeSizeRedisIOTimeout).Get(ctx, key).Bytes()
	if err != nil {
		return err
	}
	if len(body) > service.ClaudeSizeCheckpointLimit {
		return errors.New("Claude recovery entry exceeds limit")
	}
	return json.Unmarshal(body, out)
}

func (c *gatewayCache) putClaudeSizeCache(ctx context.Context, kind, digest string, value any, ttl time.Duration, started int64) error {
	key, err := claudeSizeCacheKey(kind, digest)
	if err != nil {
		return err
	}
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(body) > service.ClaudeSizeCheckpointLimit {
		return errors.New("Claude recovery entry exceeds limit")
	}
	return putClaudeSizeCacheScript.Run(ctx, c.rdb.WithTimeout(claudeSizeRedisIOTimeout), []string{claudeSizeCacheIndex, key},
		time.Now().UnixMilli(), body, ttl.Milliseconds(), claudeSizeCacheMaxKeys, kind, started).Err()
}

func (c *gatewayCache) GetClaudeSizeCheckpoint(ctx context.Context, scope string) (*service.ClaudeSizeCheckpoint, error) {
	var value service.ClaudeSizeCheckpoint
	if err := c.getClaudeSizeCache(ctx, "checkpoint", scope, &value); err != nil {
		return nil, err
	}
	return &value, nil
}

func (c *gatewayCache) PutClaudeSizeCheckpoint(ctx context.Context, scope string, value *service.ClaudeSizeCheckpoint) error {
	if value == nil || value.StartedAt <= 0 || value.RequestBytes < 0 || value.Count <= 0 || value.Count > 100000 ||
		value.NoticeAt != 0 || value.NoticePrefixHash != "" || value.RejectedRequestBytes != 0 ||
		len(value.Excerpt) > 8192 || len(value.PrefixHash) != 64 {
		return errors.New("invalid Claude recovery checkpoint")
	}
	return c.putClaudeSizeCache(ctx, "checkpoint", scope, value, service.ClaudeSizeCheckpointTTL, value.StartedAt)
}

func (c *gatewayCache) GetClaudeSizeRejection(ctx context.Context, digest string) (*service.ClaudeRequestSizeError, error) {
	var value service.ClaudeRequestSizeError
	if err := c.getClaudeSizeCache(ctx, "rejected", digest, &value); err != nil {
		return nil, err
	}
	return &value, nil
}

func (c *gatewayCache) PutClaudeSizeRejection(ctx context.Context, digest string, value *service.ClaudeRequestSizeError) error {
	if value == nil || (value.Kind != "wire_bytes" && value.Kind != "text_bytes" && value.Kind != "context") {
		return errors.New("invalid Claude size rejection")
	}
	return c.putClaudeSizeCache(ctx, "rejected", digest, value, service.ClaudeSizeRejectionTTL, 0)
}

func (c *gatewayCache) ClaimClaudeSizeNotice(ctx context.Context, scope, digest string,
	expected *service.ClaudeSizeCheckpoint, rejectedBytes int64,
) (bool, error) {
	if expected == nil || expected.StartedAt <= 0 || len(expected.PrefixHash) != 64 || rejectedBytes <= 0 {
		return false, errors.New("invalid Claude size notice claim")
	}
	checkpoint, err := claudeSizeCacheKey("checkpoint", scope)
	if err != nil {
		return false, err
	}
	once, err := claudeSizeCacheKey("notice", digest)
	if err != nil {
		return false, err
	}
	now := time.Now()
	// Consume the accepted checkpoint atomically. A timer or a changed rejected
	// body cannot rearm it; only a later, smaller successful context may do so.
	value, err := claimClaudeSizeNoticeScript.Run(ctx, c.rdb.WithTimeout(claudeSizeRedisIOTimeout), []string{claudeSizeCacheIndex, checkpoint, once},
		now.UnixMilli(), now.UnixMicro(), rejectedBytes, claudeSizeCacheMaxKeys,
		service.ClaudeSizeRejectionTTL.Milliseconds(), expected.PrefixHash, expected.StartedAt).Int()
	return value == 1, err
}
