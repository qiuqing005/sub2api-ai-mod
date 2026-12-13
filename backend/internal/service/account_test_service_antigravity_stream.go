package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gin-gonic/gin"
)

const antigravityTestHeartbeatInterval = 5 * time.Second

func (s *AccountTestService) runAntigravityConnectionTest(c *gin.Context, account *Account, modelID, prompt string) (*TestConnectionResult, error) {
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	type outcome struct {
		result *TestConnectionResult
		err    error
	}
	done := make(chan outcome, 1)
	// Only the handler goroutine may touch Gin or write the SSE stream.
	go func() {
		var out outcome
		defer func() {
			if recover() != nil {
				out.err = errors.New("Antigravity connection test failed unexpectedly")
			}
			done <- out
		}()
		out.result, out.err = s.antigravityGatewayService.TestConnectionWithPrompt(ctx, account, modelID, prompt)
	}()
	ticker := time.NewTicker(antigravityTestHeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case out := <-done:
			return out.result, out.err
		case <-ticker.C:
			if _, err := fmt.Fprint(c.Writer, ": ping\n\n"); err != nil {
				return nil, fmt.Errorf("write Antigravity test heartbeat: %w", err)
			}
			c.Writer.Flush()
		}
	}
}
