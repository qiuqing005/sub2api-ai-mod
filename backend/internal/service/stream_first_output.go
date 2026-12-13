package service

import (
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
)

// A bridge can hold the prelude (including tool starts) across several
// upstream events. Commit the observation only after a successful flush.
type streamFirstOutput struct {
	start   time.Time
	pending bool
	ms      *int
}

func (o *streamFirstOutput) chat(chunk *apicompat.ChatCompletionsChunk) {
	if o.ms != nil || o.pending {
		return
	}
	for _, choice := range chunk.Choices {
		d := choice.Delta
		if (d.Content != nil && *d.Content != "") || (d.ReasoningContent != nil && *d.ReasoningContent != "") || len(d.ToolCalls) > 0 {
			o.pending = true
			return
		}
	}
}

func (o *streamFirstOutput) responses(payload []byte, eventType string) {
	if o.ms == nil && !o.pending {
		o.pending = openAIStreamDataStartsVisibleOutput(string(payload), eventType)
	}
}

func (o *streamFirstOutput) flushed(c *gin.Context) {
	if o.ms != nil || !o.pending {
		return
	}
	ms := int(time.Since(successfulUpstreamAttemptStart(c, o.start)).Milliseconds())
	o.ms = &ms
	o.pending = false
	RecordOpsFirstVisibleOutput(c, int64(ms))
}

func (o *streamFirstOutput) flush(c *gin.Context) error {
	if err := httputil.FlushGin(c.Writer); err != nil {
		return err
	}
	o.flushed(c)
	return nil
}
