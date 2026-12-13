//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesClientToolLocalShellMappingSurvivesEgress(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, grok := range []bool{false, true} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		body := []byte(`{"model":"grok-4.6","tools":[{"type":"local_shell"}],"tool_choice":{"type":"local_shell"},"input":[{"type":"local_shell_call","id":"lsc_1","call_id":"call_1","action":{"type":"exec","command":["pwd"]}},{"type":"local_shell_call_output","call_id":"call_1","output":"test"}]}`)
		require.True(t, needsOpenAIResponsesClientToolAdaptation(body))
		var wire []byte
		var err error
		if grok {
			wire, err = finalizeGrokResponsesBodyForUpstream(c, body)
		} else {
			account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
			wire, err = finalizeOpenAIResponsesBodyForFunctionUpstream(c, account, body, false)
		}
		require.NoError(t, err)
		require.Equal(t, "function", gjson.GetBytes(wire, "tools.0.type").String())
		require.Equal(t, "function", gjson.GetBytes(wire, "tool_choice.type").String())
		require.Equal(t, "function_call", gjson.GetBytes(wire, "input.0.type").String())
		args := gjson.GetBytes(wire, "input.0.arguments")
		require.Equal(t, gjson.String, args.Type)
		require.JSONEq(t, `{"type":"exec","command":["pwd"]}`, args.String())
		mapping, ok := openAIResponsesClientToolMapping(c)
		if grok {
			mapping, ok = grokResponsesClientToolMapping(c)
		}
		require.True(t, ok)
		require.True(t, mapping.LocalShellTools["local_shell"])
		merged := mergeResponsesClientToolMappings(mapping, apicompat.ResponsesClientToolMapping{CustomTools: map[string]bool{"exec": true}})
		require.True(t, merged.LocalShellTools["local_shell"])
		merged.LocalShellTools["second"] = true
		require.NotContains(t, mapping.LocalShellTools, "second")
		restored, _, err := apicompat.RestoreResponsesClientToolPayload([]byte(`{"output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"local_shell","arguments":"{\"command\":[\"pwd\"]}"}]}`), merged)
		require.NoError(t, err)
		require.Equal(t, "local_shell_call", gjson.GetBytes(restored, "output.0.type").String())
		require.Equal(t, "lsc_1", gjson.GetBytes(restored, "output.0.id").String())
		require.Equal(t, "exec", gjson.GetBytes(restored, "output.0.action.type").String())
		require.Equal(t, "pwd", gjson.GetBytes(restored, "output.0.action.command.0").String())
	}
}

func TestNormalizeCacheControlTTLOrderEscapesAndInvalidValues(t *testing.T) {
	for _, ttl := range []string{`"5m"`, `"\u0035m"`} {
		body := []byte(`{"tools":[{"cache_control":{"type":"ephemeral","ttl":` + ttl + `}}],"cache_control":{"type":"ephemeral","ttl":"\u0031h"}}`)
		out := normalizeCacheControlTTLOrder(body)
		require.Equal(t, "1h", gjson.GetBytes(out, "tools.0.cache_control.ttl").String())
		require.Equal(t, string(out), string(normalizeCacheControlTTLOrder(out)))
	}
	for _, ttl := range []string{`null`, `60`, `"invalid"`, `""`} {
		body := []byte(`{"tools":[{"cache_control":{"type":"ephemeral","ttl":` + ttl + `}}],"cache_control":{"type":"ephemeral","ttl":"1h"}}`)
		require.Equal(t, body, normalizeCacheControlTTLOrder(body), "invalid TTL must remain an upstream validation error")
	}
	body := []byte(`{"tools":[{"cache_control":{"type":"ephemeral","ttl":"5m"}}],"cache_control":{"type":"unknown","ttl":"1h"}}`)
	require.Equal(t, body, normalizeCacheControlTTLOrder(body))
}

type mergeWatermarkRepo struct {
	ChannelMonitorV2Repository
	watermark *ChannelMonitorV2AggregationWatermark
	readErr   error
	writeErr  error
	reads     int
	ranges    [][2]time.Time
}

func (r *mergeWatermarkRepo) GetAggregationWatermark(context.Context) (*ChannelMonitorV2AggregationWatermark, error) {
	r.reads++
	return r.watermark, r.readErr
}

func (r *mergeWatermarkRepo) RecomputeRange(_ context.Context, start, end time.Time) error {
	r.ranges = append(r.ranges, [2]time.Time{start, end})
	if r.writeErr != nil {
		return r.writeErr
	}
	r.watermark.DataThrough = end
	return nil
}

func TestChannelMonitorV2CatchUpRereadsWatermarkAndFailsClosed(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute)
	repo := &mergeWatermarkRepo{watermark: &ChannelMonitorV2AggregationWatermark{DataThrough: now.Add(-6 * time.Hour)}}
	svc := NewChannelMonitorV2Aggregator(repo, nil, nil)
	svc.cursorLoaded, svc.hasAggregated = true, true
	svc.backfillAt = now.Add(-24 * time.Hour)
	svc.runOnce()
	require.Equal(t, 1, repo.reads)
	require.Len(t, repo.ranges, 1)
	firstEnd := repo.ranges[0][1]
	require.Equal(t, channelMonitorV2CatchUpChunk, firstEnd.Sub(repo.ranges[0][0]))
	svc.runOnce()
	require.Equal(t, 2, repo.reads)
	require.Len(t, repo.ranges, 2)
	require.Equal(t, firstEnd.Add(-channelMonitorV2RecentOverlap), repo.ranges[1][0])
	require.True(t, repo.ranges[1][1].After(firstEnd))
	repo.readErr = errors.New("watermark unavailable")
	svc.runOnce()
	require.Len(t, repo.ranges, 2)
	repo.readErr, repo.writeErr = nil, errors.New("aggregation failed")
	prior := repo.watermark.DataThrough
	svc.runOnce()
	require.Equal(t, prior, repo.watermark.DataThrough)
	require.Equal(t, now.Add(-24*time.Hour), svc.backfillAt)
}
