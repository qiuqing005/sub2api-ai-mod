package service

import (
	"errors"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
)

// Wrap generation calls only. Quota probes, OAuth refresh and media downloads
// are separate operations and must not inflate a user's retry count.
type observedHTTPUpstream struct {
	HTTPUpstream
	c *gin.Context
}

func observeHTTPUpstream(c *gin.Context, upstream HTTPUpstream) HTTPUpstream {
	if c == nil {
		return upstream
	}
	return &observedHTTPUpstream{HTTPUpstream: upstream, c: c}
}

func (u *observedHTTPUpstream) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	return observeGatewayUpstream(u.c, func() (*http.Response, error) {
		observeWire(u.c, req, 0, nil)
		return u.HTTPUpstream.Do(TraceUsageConnection(u.c, req), proxy, id, concurrency)
	})
}

func (u *observedHTTPUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	return observeGatewayUpstream(u.c, func() (*http.Response, error) {
		observeWire(u.c, req, 0, nil)
		return u.HTTPUpstream.DoWithTLS(TraceUsageConnection(u.c, req), proxy, id, concurrency, profile)
	})
}

func observeGatewayUpstream(c *gin.Context, send func() (*http.Response, error)) (*http.Response, error) {
	if c == nil {
		return send()
	}
	start := beginGatewayUpstreamAttempt(c)
	resp, err := send()
	status := 0
	if resp != nil {
		status = resp.StatusCode
		MarkOpsUpstreamHeadersReceived(c)
		updateInflight(c, func(s *UsageInflightSnapshot) { s.enterStage("wait", time.Now()) })
	}
	RecordOpsUpstreamAttempt(c, time.Since(start).Milliseconds(), status, err != nil || resp == nil)
	return resp, err
}

func beginGatewayUpstreamAttempt(c *gin.Context) time.Time {
	BeginOpsGatewayLatencyObservation(c)
	ResetOpsUpstreamAttemptObservation(c)
	start := time.Now()
	if c != nil {
		if !opsContextValuePresent(c, OpsUpstreamFirstAttemptAtKey) {
			c.Set(OpsUpstreamFirstAttemptAtKey, start)
		}
		c.Set(OpsUpstreamLastAttemptAtKey, start)
	}
	return start
}

func finishGatewayWebSocketAttempt(c *gin.Context, start time.Time, err error) {
	status := http.StatusOK
	if err != nil {
		status = 0
		var failover *UpstreamFailoverError
		if errors.As(err, &failover) {
			status = failover.StatusCode
		}
	}
	RecordOpsUpstreamAttempt(c, time.Since(start).Milliseconds(), status, err != nil)
}

func successfulUpstreamAttemptStart(c *gin.Context, fallback time.Time) time.Time {
	if c != nil {
		if value, ok := c.Get(OpsUpstreamLastAttemptAtKey); ok {
			if start, ok := value.(time.Time); ok && start.After(fallback) {
				return start
			}
		}
	}
	return fallback
}
