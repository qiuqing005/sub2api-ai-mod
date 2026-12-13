package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"time"
	"unicode"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
)

// Standalone media endpoints adapted from kiss-kedaya/sub2api 3b3f324c3a.
type DeepSeekMediaTool string

const (
	OpenAIEndpointCapabilityDeepSeekMedia OpenAIEndpointCapability = "deepseek_media"
	DeepSeekASR                           DeepSeekMediaTool        = "asr"
	DeepSeekTTS                           DeepSeekMediaTool        = "tts"
	DeepSeekOCR                           DeepSeekMediaTool        = "ocr"
)

func (t DeepSeekMediaTool) Label() string { return "deepseek-tools-" + string(t) }
func (t DeepSeekMediaTool) Path() string  { return "/v1/tools/" + string(t) }

func (t DeepSeekMediaTool) maxUnits() int {
	switch t {
	case DeepSeekASR:
		return 120
	case DeepSeekTTS:
		return 10000
	case DeepSeekOCR:
		return 1000
	default:
		return 0
	}
}

func DeepSeekTTSCharacters(text string) int {
	n := 0
	for _, r := range text {
		n++
		if unicode.Is(unicode.Han, r) {
			n++
		}
	}
	return n
}

// Prices are in this site's ledger currency; an unset price is not zero or a CNY quote.
func (t DeepSeekMediaTool) Quote(g *Group, units int) (float64, bool) {
	if g == nil || g.Platform != PlatformDeepseek || units < 0 || units > t.maxUnits() {
		return 0, false
	}
	var price *float64
	var divisor float64
	switch t {
	case DeepSeekASR:
		price, divisor = g.AudioSTTPricePerHour, 3600
	case DeepSeekTTS:
		price, divisor = g.AudioTTSPricePerMillionChars, 1e6
	case DeepSeekOCR:
		price, divisor = g.OCRPricePer1kPages, 1000
	default:
		return 0, false
	}
	if price == nil || *price < 0 || *price >= 1e12 || math.IsNaN(*price) {
		return 0, false
	}
	return QuantizeUsageBillingAmount(*price * float64(units) / divisor), true
}

type deepSeekMediaReceipt struct {
	tool               DeepSeekMediaTool
	provider, customer int
}

func (r *OpenAIForwardResult) HasDeepSeekMediaReceipt() bool {
	return r != nil && r.deepSeekMedia != nil
}

func (s *OpenAIGatewayService) DeepSeekMediaRestricted(ctx context.Context, gid int64, tool DeepSeekMediaTool) bool {
	return s.channelService != nil && s.channelService.IsModelRestricted(ctx, gid, tool.Label())
}

// After a recognition upload reaches the provider it may be charged regardless
// of client cancellation. Collect its receipt only until the tool deadline.
func recognitionUploadContext(parent context.Context, timeout time.Duration) (context.Context, func()) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), timeout)
	stop := context.AfterFunc(parent, cancel)
	if parent.Err() != nil {
		cancel()
	}
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		if info.Err == nil && parent.Err() == nil {
			stop()
		}
	}})
	return ctx, func() { stop(); cancel() }
}

// OCR sends JSON whitespace while parsing long documents. Relay at most one
// heartbeat per ten seconds; never expose or charge a partially parsed result.
func readDeepSeekOCR(c *gin.Context, r io.Reader, limit int64) ([]byte, bool, error) {
	var data bytes.Buffer
	var seen int64
	var last time.Time
	gone := false
	buf := make([]byte, 32<<10)
	for {
		n, readErr := r.Read(buf)
		if n > 0 {
			seen += int64(n)
			if seen > limit {
				return nil, gone, errors.New("oversized OCR result")
			}
			chunk := buf[:n]
			if data.Len() == 0 {
				chunk = bytes.TrimLeft(chunk, " \r\n\t")
				if len(chunk) == 0 && !gone && c.Request.Context().Err() == nil && time.Since(last) >= 10*time.Second {
					c.Header("Content-Type", "application/json")
					c.Header("X-Accel-Buffering", "no")
					w, err := c.Writer.Write([]byte("\n"))
					gone = w != 1 || err != nil || pkghttputil.FlushGin(c.Writer) != nil
					last = time.Now()
				}
			}
			data.Write(chunk)
		}
		if readErr == io.EOF {
			return data.Bytes(), gone, nil
		}
		if readErr != nil {
			return nil, gone, readErr
		}
	}
}

func (s *OpenAIGatewayService) ForwardDeepSeekMedia(ctx context.Context, c *gin.Context, a *Account, tool DeepSeekMediaTool, body []byte, ttsChars int) (*OpenAIForwardResult, error) {
	if a == nil || a.Platform != PlatformDeepseek || a.Type != AccountTypeAPIKey || tool.maxUnits() == 0 {
		return nil, errors.New("invalid DeepSeek media account or endpoint")
	}
	if tool == DeepSeekTTS && (ttsChars < 1 || ttsChars > tool.maxUnits()) {
		return nil, errors.New("invalid DeepSeek synthesis units")
	}
	secret := strings.TrimSpace(a.GetCNAPIKey())
	base, err := s.validateUpstreamBaseURL(a.GetOpenAIFormatBaseURL())
	if err != nil || secret == "" {
		return nil, errors.New("invalid DeepSeek media connection configuration")
	}
	timeout := 200 * time.Second
	if tool == DeepSeekASR {
		timeout = 12 * time.Minute
	} else if tool == DeepSeekTTS {
		timeout = 32 * time.Minute
	}
	var cancel func()
	ctx = WithHTTPUpstreamProfile(WithHTTPUpstreamRedirectsDisabled(ctx), HTTPUpstreamProfileDeepSeekTools)
	if tool == DeepSeekTTS {
		ctx, cancel = context.WithTimeout(ctx, timeout)
	} else {
		ctx, cancel = recognitionUploadContext(ctx, timeout)
	}
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, buildOpenAIEndpointURL(base, tool.Path()), bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("invalid DeepSeek media request")
	}
	req.Header.Set("Content-Type", c.GetHeader("Content-Type"))
	req.Header.Set("Accept", "application/json, audio/*")
	req.Header.Set("Authorization", "Bearer "+secret)
	SetActualOpenAIUpstreamEndpoint(c, tool.Path())
	start := time.Now()
	resp, err := s.doOpenAIUpstream(req, resolveAccountProxyURL(a), a, c)
	if err != nil {
		return nil, fmt.Errorf("DeepSeek media transport: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		status := resp.StatusCode
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		setOpsUpstreamError(c, resp.StatusCode, "DeepSeek media provider rejected the request", "")
		c.JSON(status, gin.H{"error": gin.H{"type": "upstream_error", "message": "DeepSeek media provider rejected the request"}})
		return nil, fmt.Errorf("DeepSeek media HTTP %d", resp.StatusCode)
	}
	receipt := &deepSeekMediaReceipt{tool: tool}
	id := strings.TrimSpace(resp.Header.Get("X-Request-Id"))
	if id != "" {
		c.Header("X-Request-Id", id)
	}
	result := &OpenAIForwardResult{RequestID: "deepseek-media:" + generateRequestID(), Model: tool.Label(), UpstreamHeaders: resp.Header,
		UpstreamEndpoint: tool.Path(), Stream: tool == DeepSeekTTS, deepSeekMedia: receipt}
	if tool == DeepSeekTTS {
		mtype, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if err != nil || !strings.HasPrefix(mtype, "audio/") {
			return nil, errors.New("DeepSeek synthesis did not return audio")
		}
		c.Header("Content-Type", mtype)
		c.Header("X-Accel-Buffering", "no")
		if resp.ContentLength > 0 {
			c.Header("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
		}
		buf := make([]byte, 32<<10)
		var total int64
		for {
			n, readErr := resp.Body.Read(buf)
			if n > 0 {
				total += int64(n)
				if result.FirstTokenMs == nil {
					ms := int(time.Since(start).Milliseconds())
					result.FirstTokenMs = &ms
				}
				if wrote, err := c.Writer.Write(buf[:n]); wrote != n || err != nil || pkghttputil.FlushGin(c.Writer) != nil {
					// No provider alignment maps a partial audio prefix to source characters.
					if (readErr == io.EOF && (resp.ContentLength <= 0 || total == resp.ContentLength)) || total == resp.ContentLength {
						receipt.provider = ttsChars
						result.ClientDisconnect = true
						result.Duration = time.Since(start)
						return result, io.ErrClosedPipe
					}
					return nil, io.ErrClosedPipe
				}
			}
			if readErr == io.EOF {
				if total == 0 || (resp.ContentLength > 0 && total != resp.ContentLength) {
					return nil, io.ErrUnexpectedEOF
				}
				break
			}
			if readErr != nil {
				return nil, readErr
			}
		}
		receipt.provider, receipt.customer = ttsChars, ttsChars
	} else {
		limit := int64(4 << 20)
		var data []byte
		var lostHeartbeat bool
		if tool == DeepSeekOCR {
			limit = 64 << 20
			data, lostHeartbeat, err = readDeepSeekOCR(c, resp.Body, limit)
		} else {
			data, err = io.ReadAll(io.LimitReader(resp.Body, limit+1))
		}
		if err != nil || int64(len(data)) > limit {
			return nil, errors.New("invalid or oversized DeepSeek recognition result")
		}
		var v struct {
			Text       *string         `json:"text"`
			DurationMS float64         `json:"duration_ms"`
			Pages      int             `json:"page_count"`
			Error      json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(data, &v); err != nil || (len(v.Error) != 0 && string(v.Error) != "null") {
			return nil, errors.New("DeepSeek recognition did not return a successful result")
		}
		units := v.Pages
		if tool == DeepSeekASR {
			if v.Text == nil || v.DurationMS <= 0 || v.DurationMS > float64(tool.maxUnits()*1000) {
				return nil, errors.New("invalid DeepSeek recognition duration")
			}
			units = int(math.Ceil(v.DurationMS / 1000))
		}
		if units <= 0 || units > tool.maxUnits() {
			return nil, errors.New("invalid DeepSeek recognition units")
		}
		receipt.provider = units
		if lostHeartbeat || c.Request.Context().Err() != nil {
			result.ClientDisconnect = true
			result.Duration = time.Since(start)
			return result, io.ErrClosedPipe
		}
		c.Header("Content-Type", "application/json")
		n, err := c.Writer.Write(data)
		if err != nil || n != len(data) || pkghttputil.FlushGin(c.Writer) != nil {
			result.ClientDisconnect = true
			result.Duration = time.Since(start)
			return result, io.ErrClosedPipe
		}
		receipt.customer = units
	}
	result.Duration = time.Since(start)
	return result, nil
}
