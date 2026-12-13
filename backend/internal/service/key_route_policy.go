package service

import (
	"context"
	"errors"
	"slices"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/tidwall/gjson"
)

type KeyRoutePolicy struct {
	AccountIDs     []int64 `json:"account_ids"`
	MaxInputTokens int     `json:"max_input_tokens"`
}

type KeyPolicyStore interface {
	GetKeyPolicy(context.Context, int64) (KeyRoutePolicy, error)
	PutKeyPolicy(context.Context, int64, KeyRoutePolicy) error
}

func (s *adminServiceImpl) KeyPolicy(ctx context.Context, id int64, update *KeyRoutePolicy) (KeyRoutePolicy, error) {
	store, ok := s.apiKeyRepo.(KeyPolicyStore)
	if !ok {
		return KeyRoutePolicy{}, errors.New("key policy store unavailable")
	}
	key, _, err := s.apiKeyRepo.GetKeyAndOwnerID(ctx, id)
	if err != nil {
		return KeyRoutePolicy{}, err
	}
	if update == nil {
		return store.GetKeyPolicy(ctx, id)
	}
	p := *update
	if len(p.AccountIDs) > 100 || p.MaxInputTokens < 0 || p.MaxInputTokens > 10000000 {
		return KeyRoutePolicy{}, infraerrors.BadRequest("INVALID_KEY_POLICY", "Invalid account list or token limit")
	}
	slices.Sort(p.AccountIDs)
	p.AccountIDs = slices.Compact(p.AccountIDs)
	if len(p.AccountIDs) > 0 && p.AccountIDs[0] <= 0 {
		return KeyRoutePolicy{}, infraerrors.BadRequest("INVALID_ACCOUNT", "Invalid account")
	}
	if err = store.PutKeyPolicy(ctx, id, p); err != nil {
		return KeyRoutePolicy{}, err
	}
	if s.authCacheInvalidator != nil {
		s.authCacheInvalidator.InvalidateAuthCacheByKey(ctx, key)
	}
	return p, nil
}

type keyPolicyContext struct{}

func WithKeyPolicy(ctx context.Context, p KeyRoutePolicy) context.Context {
	if len(p.AccountIDs) == 0 {
		return ctx
	}
	return context.WithValue(ctx, keyPolicyContext{}, p.AccountIDs)
}

func KeyAllowsAccount(ctx context.Context, id int64) bool {
	allowed, _ := ctx.Value(keyPolicyContext{}).([]int64)
	return len(allowed) == 0 || slices.Contains(allowed, id)
}

// Never filter a shared scheduler snapshot in place.
func keyAccountCandidates(ctx context.Context, accounts []Account) []Account {
	allowed, _ := ctx.Value(keyPolicyContext{}).([]int64)
	if len(allowed) == 0 {
		return accounts
	}
	out := make([]Account, 0, min(len(accounts), len(allowed)))
	for i := range accounts {
		if slices.Contains(allowed, accounts[i].ID) {
			out = append(out, accounts[i])
		}
	}
	return out
}

// Local input estimate, not a billable token count. Count nested tools and
// message history too. Parse only for keys that opted into a limit.
func (p KeyRoutePolicy) CheckInput(body []byte) error {
	if p.MaxInputTokens <= 0 {
		return nil
	}
	codec, err := openAIInputTokensCodecForModel(gjson.GetBytes(body, "model").String())
	if err != nil {
		return err
	}
	remaining := p.MaxInputTokens
	root := gjson.ParseBytes(body)
	if !root.IsObject() || !gjson.ValidBytes(body) {
		return errors.New("invalid request for input limit")
	}
	root.ForEach(func(key, value gjson.Result) bool {
		switch strings.ToLower(key.String()) {
		case "instructions", "input", "messages", "tools", "system", "contents", "systeminstruction", "system_instruction", "prompt", "functions", "tool_choice", "text", "response_format", "toolconfig", "tool_config":
			text := value.Raw
			if value.Type == gjson.String {
				text = value.String()
			}
			for len(text) > 0 {
				end := min(len(text), 32768)
				for end < len(text) && end > 0 && text[end]&0xc0 == 0x80 {
					end--
				}
				if end == 0 {
					err = errors.New("invalid input encoding")
					return false
				}
				var n int
				n, err = codec.Count(text[:end])
				if err != nil {
					return false
				}
				remaining -= n
				if remaining < 0 {
					err = errors.New("estimated input exceeds API key context limit")
					return false
				}
				text = text[end:]
			}
		}
		return true
	})
	return err
}
