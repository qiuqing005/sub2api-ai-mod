package apicompat

import (
	"math"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

// CacheWriteBreakdown contains reported lifetimes, never request TTLs.
type CacheWriteBreakdown struct {
	Tokens5m, Tokens1h, Tokens30m, Tokens12h int
}

// ParseCacheWrites reads one Responses or Chat usage snapshot. Aliases and
// lifetime families describe the same writes; never add them to one another.
func ParseCacheWrites(usage gjson.Result) (int, CacheWriteBreakdown) {
	var empty CacheWriteBreakdown
	if !hasCacheWriteFields(usage.Raw) {
		return 0, empty
	}
	input, prompt := usage.Get("input_tokens_details"), usage.Get("prompt_tokens_details")
	total, present := cacheWriteTotal(usage, input, prompt)
	if present && total == 0 {
		return 0, empty
	}

	// The OpenAI split must be complete and agree with any reported total.
	// A partial or inconsistent split must not change the aggregate's pricing.
	for _, node := range []gjson.Result{input, prompt, usage} {
		details := node.Get("cache_write_tokens_details")
		if details.Type == gjson.Null {
			continue
		}
		short, long, ok := cacheWritePair(details.Get("ttl_30m_tokens"), details.Get("ttl_12h_tokens"), true)
		if !ok || (present && short+long != total) {
			return total, empty
		}
		return short + long, CacheWriteBreakdown{Tokens30m: short, Tokens12h: long}
	}

	// Flat fields on serialized gateway usage omit zero values.
	short, long := usage.Get("cache_creation_30m_input_tokens"), usage.Get("cache_creation_12h_input_tokens")
	if !short.Exists() && !long.Exists() {
		short, long = usage.Get("cache_creation_30m_tokens"), usage.Get("cache_creation_12h_tokens")
	}
	if short.Exists() || long.Exists() {
		a, b, ok := cacheWritePair(short, long, false)
		if !ok || (a+b > 0 && present && a+b != total) {
			return total, empty
		}
		if a+b > 0 {
			return a + b, CacheWriteBreakdown{Tokens30m: a, Tokens12h: b}
		}
	}

	// Anthropic-compatible gateways can send only one lifetime or a partial
	// breakdown. Keep a larger reported aggregate without assigning its remainder.
	creation := usage.Get("cache_creation")
	five, hour := creation.Get("ephemeral_5m_input_tokens"), creation.Get("ephemeral_1h_input_tokens")
	if !five.Exists() && !hour.Exists() {
		five, hour = usage.Get("cache_creation_5m_tokens"), usage.Get("cache_creation_1h_tokens")
	}
	a, b, ok := cacheWritePair(five, hour, false)
	if !ok || (present && a+b > total) {
		return total, empty
	}
	return max(total, a+b), CacheWriteBreakdown{Tokens5m: a, Tokens1h: b}
}

// CacheWriteAlias is for Messages gateways without a native aggregate.
// Their own snapshot merger handles partial cache_creation details across events.
func CacheWriteAlias(usage gjson.Result) int {
	if !hasCacheWriteFields(usage.Raw) {
		return 0
	}
	total, _ := cacheWriteTotal(usage, usage.Get("input_tokens_details"), usage.Get("prompt_tokens_details"))
	return total
}

func hasCacheWriteFields(raw string) bool {
	return strings.Contains(raw, "cache_write") || strings.Contains(raw, "cache_creation") || strings.Contains(raw, `\`)
}

func cacheWriteTotal(usage, input, prompt gjson.Result) (int, bool) {
	for _, key := range []string{"cache_write_tokens", "cache_creation_tokens", "cache_write_input_tokens", "cache_creation_input_tokens"} {
		for _, node := range []gjson.Result{input, prompt} {
			value := node.Get(key)
			if n, ok := cacheWriteAggregate(value); ok {
				return n, true
			}
			// Responses can use null placeholders alongside creation aliases.
			// Typed Chat treats even a null write as explicit. Invalid counts
			// must never be replaced by a chargeable alias in either protocol.
			if key == "cache_write_tokens" && value.Exists() {
				if value.Type == gjson.Null && usage.Get("input_tokens").Type == gjson.Number && !usage.Get("prompt_tokens").Exists() {
					continue
				}
				return 0, true
			}
		}
	}
	present := false
	for _, key := range []string{"cache_write_tokens", "cache_creation_input_tokens", "cache_write_input_tokens", "cache_creation_tokens"} {
		n, ok := cacheWriteAggregate(usage.Get(key))
		if !ok {
			continue
		}
		if n > 0 {
			return n, true
		}
		// Anthropic permits a zero placeholder alongside explicit creation details.
		if key != "cache_creation_input_tokens" {
			present = true
		}
	}
	return 0, present
}

// Older gateways also send aggregate counts as decimal strings. Lifetime
// details, unlike the aggregate, have always required numeric JSON values.
func cacheWriteAggregate(v gjson.Result) (int, bool) {
	if v.Type == gjson.String {
		if n, err := strconv.ParseUint(v.Str, 10, 31); err == nil {
			return int(n), true
		}
	}
	return cacheWriteCount(v)
}

func cacheWriteCount(v gjson.Result) (int, bool) {
	if v.Type != gjson.Number || v.Num < 0 || v.Num > math.MaxInt32 || v.Num != math.Trunc(v.Num) {
		return 0, false
	}
	return int(v.Num), true
}

func cacheWritePair(short, long gjson.Result, requireBoth bool) (int, int, bool) {
	read := func(v gjson.Result) (int, bool) {
		if v.Type == gjson.Null && !requireBoth {
			return 0, true
		}
		return cacheWriteCount(v)
	}
	a, aOK := read(short)
	b, bOK := read(long)
	return a, b, aOK && bOK && a <= math.MaxInt32-b
}
