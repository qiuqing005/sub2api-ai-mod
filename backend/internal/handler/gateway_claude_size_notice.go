package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

const claudeSizeNoticeOpsMessageKey = "claude_size_notice_ops_message"

func (h *GatewayHandler) submitClaudeSizeNoticeUsage(c *gin.Context, key *service.APIKey, account *service.Account, subscription *service.UserSubscription, pricingAt time.Time) {
	notice := service.GetClaudeSizeNoticeResult(c)
	if notice == nil || notice.Usage == nil {
		return
	}
	result := notice.Usage
	notice.Usage = nil // consume exactly once, including client-disconnect paths
	input := &service.RecordUsageInput{Result: result, APIKey: key, User: key.User, Account: account,
		Subscription: subscription, PricingAt: pricingAt, SessionID: service.ExtractClientSessionID(c),
		QuotaPlatform: service.QuotaPlatform(c.Request.Context(), key)}
	h.submitMandatoryUsageRecordTask(c.Request.Context(), func(ctx context.Context) {
		if err := h.gatewayService.RecordClaudeSizeNoticeUsage(ctx, input); err != nil {
			logger.LegacyPrintf("service.gateway", "Claude size notice usage failed (account=%d): %v", account.ID, err)
		}
	})
}

func claudeSizeNoticeMessage(sizeErr *service.ClaudeRequestSizeError, notice *service.ClaudeSizeNoticeResult) string {
	message := sizeErr.Error() + "\n\n[Context recovery / 上下文恢复] " + service.ClaudeSizeCompactionGuidance
	if notice == nil || notice.Text == "" {
		return message
	}
	return message + "\n\n[Gateway notice / 网关提示] This turn failed. The explanation below used only a short excerpt of previously accepted context, not the rejected content. It did not replay a task, roll back local history, or compact the conversation. Any client tools may already have run; do not repeat them blindly.\n" + notice.Text
}

// A notice is visible text followed by failure, never a successful completion or
// compaction summary. No usage totals are attributed to the original huge input.
func writeClaudeSizeNoticeStream(c *gin.Context, notice *service.ClaudeSizeNoticeResult, errType, code, message string) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("X-Accel-Buffering", "no")
	id := "notice_" + uuid.NewString()
	emit := func(event string, value any) {
		body, _ := json.Marshal(value)
		if event != "" {
			_, _ = fmt.Fprintf(c.Writer, "event: %s\n", event)
		}
		_, _ = fmt.Fprintf(c.Writer, "data: %s\n\n", body)
	}
	object := gin.H{"type": errType, "code": code, "message": message}
	switch notice.Protocol {
	case "responses":
		response := gin.H{"id": id, "object": "response", "created_at": time.Now().Unix(), "status": "in_progress", "output": []any{}}
		emit("response.created", gin.H{"type": "response.created", "sequence_number": 0, "response": response})
		item := gin.H{"id": "msg_" + id, "type": "message", "role": "assistant", "status": "in_progress", "content": []any{}}
		emit("response.output_item.added", gin.H{"type": "response.output_item.added", "sequence_number": 1, "output_index": 0, "item": item})
		emit("response.content_part.added", gin.H{"type": "response.content_part.added", "sequence_number": 2, "item_id": item["id"], "output_index": 0, "content_index": 0, "part": gin.H{"type": "output_text", "text": "", "annotations": []any{}}})
		emit("response.output_text.delta", gin.H{"type": "response.output_text.delta", "sequence_number": 3, "item_id": item["id"], "output_index": 0, "content_index": 0, "delta": message})
		// Finalize the explanatory item, not the failed turn. Codex replaces a
		// context_length_exceeded error message and discards unfinished items.
		emit("response.output_text.done", gin.H{"type": "response.output_text.done", "sequence_number": 4, "item_id": item["id"], "output_index": 0, "content_index": 0, "text": message})
		part := gin.H{"type": "output_text", "text": message, "annotations": []any{}}
		emit("response.content_part.done", gin.H{"type": "response.content_part.done", "sequence_number": 5, "item_id": item["id"], "output_index": 0, "content_index": 0, "part": part})
		item["status"] = "incomplete"
		item["content"] = []any{part}
		emit("response.output_item.done", gin.H{"type": "response.output_item.done", "sequence_number": 6, "output_index": 0, "item": item})
		response["status"] = "failed"
		response["error"] = object
		response["output"] = []any{item}
		emit("response.failed", gin.H{"type": "response.failed", "sequence_number": 7, "response": response})
	case "messages":
		emit("message_start", gin.H{"type": "message_start", "message": gin.H{"id": id, "type": "message", "role": "assistant", "model": "gateway-size-notice", "content": []any{}, "stop_reason": nil, "usage": gin.H{"input_tokens": 0, "output_tokens": 0}}})
		emit("content_block_start", gin.H{"type": "content_block_start", "index": 0, "content_block": gin.H{"type": "text", "text": ""}})
		emit("content_block_delta", gin.H{"type": "content_block_delta", "index": 0, "delta": gin.H{"type": "text_delta", "text": message}})
		emit("error", gin.H{"type": "error", "error": object})
	default:
		emit("", gin.H{"id": id, "object": "chat.completion.chunk", "created": time.Now().Unix(), "model": "gateway-size-notice", "choices": []any{gin.H{"index": 0, "delta": gin.H{"role": "assistant", "content": message}, "finish_reason": nil}}})
		emit("error", gin.H{"type": "error", "error": object})
	}
	c.Writer.Flush()
}
