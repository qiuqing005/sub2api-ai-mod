package middleware

import (
	"errors"
	"net"
	"net/http"
	"os"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
)

// Recovery converts panics into the project's standard JSON error envelope.
//
// It preserves Gin's broken-pipe handling by not attempting to write a response
// when the client connection is already gone.
const recoveryActiveKey = "sub2api.recovery.active"
const incompleteHTTPStreamKey = "sub2api.recovery.incomplete_http_stream"

// A normal return terminates chunked audio with a clean EOF, even on an
// upstream read failure. Ask net/http to reset just this response stream.
func AbortIncompleteHTTPStream(c *gin.Context) {
	c.Set(incompleteHTTPStreamKey, true)
	c.Abort()
}

func Recovery() gin.HandlerFunc {
	recoverRequest := gin.CustomRecoveryWithWriter(gin.DefaultErrorWriter, func(c *gin.Context, recovered any) {
		recoveredErr, _ := recovered.(error)

		if isBrokenPipe(recoveredErr) {
			if recoveredErr != nil {
				_ = c.Error(recoveredErr)
			}
			c.Abort()
			return
		}

		if c.Writer.Written() {
			c.Abort()
			return
		}

		response.ErrorWithDetails(
			c,
			http.StatusInternalServerError,
			infraerrors.UnknownMessage,
			infraerrors.UnknownReason,
			nil,
		)
		c.Abort()
	})
	return func(c *gin.Context) {
		c.Set(recoveryActiveKey, true)
		defer finishTrafficAfterRecovery(c)
		recoverRequest(c)
		if c.GetBool(incompleteHTTPStreamKey) {
			panic(http.ErrAbortHandler)
		}
	}
}

func isBrokenPipe(err error) bool {
	if err == nil {
		return false
	}

	var opErr *net.OpError
	if !errors.As(err, &opErr) {
		return false
	}

	var syscallErr *os.SyscallError
	if !errors.As(opErr.Err, &syscallErr) {
		return false
	}

	msg := strings.ToLower(syscallErr.Error())
	return strings.Contains(msg, "broken pipe") || strings.Contains(msg, "connection reset by peer")
}
