package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/servertiming"
)

// QuotaSummaryResponse is the same upstream resource used by the CPA quota panel.
// Model discovery is separate: identical model percentages do not define a pool.
type QuotaSummaryResponse struct {
	Groups      []QuotaSummaryGroup `json:"groups"`
	Description string              `json:"description,omitempty"`
}

type QuotaSummaryGroup struct {
	DisplayName string               `json:"displayName"`
	Description string               `json:"description"`
	Buckets     []QuotaSummaryBucket `json:"buckets"`
}

type QuotaSummaryBucket struct {
	BucketID          string  `json:"bucketId"`
	DisplayName       string  `json:"displayName,omitempty"`
	Description       string  `json:"description,omitempty"`
	Window            string  `json:"window"`
	ResetTime         string  `json:"resetTime,omitempty"`
	RemainingFraction float64 `json:"remainingFraction"`
	Unknown           bool    `json:"-"`
}

func (g *QuotaSummaryGroup) UnmarshalJSON(data []byte) error {
	type plain QuotaSummaryGroup
	var raw struct {
		plain
		DisplayNameSnake string `json:"display_name"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*g = QuotaSummaryGroup(raw.plain)
	if g.DisplayName == "" {
		g.DisplayName = raw.DisplayNameSnake
	}
	return nil
}

func (b *QuotaSummaryBucket) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID               string          `json:"bucketId"`
		IDSnake          string          `json:"bucket_id"`
		DisplayName      string          `json:"displayName"`
		DisplayNameSnake string          `json:"display_name"`
		Description      string          `json:"description"`
		Window           string          `json:"window"`
		ResetTime        string          `json:"resetTime"`
		ResetTimeSnake   string          `json:"reset_time"`
		Remaining        json.RawMessage `json:"remainingFraction"`
		RemainingSnake   json.RawMessage `json:"remaining_fraction"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*b = QuotaSummaryBucket{BucketID: raw.ID, DisplayName: raw.DisplayName, Description: raw.Description, Window: raw.Window, ResetTime: raw.ResetTime, Unknown: true}
	if b.BucketID == "" {
		b.BucketID = raw.IDSnake
	}
	if b.DisplayName == "" {
		b.DisplayName = raw.DisplayNameSnake
	}
	if b.ResetTime == "" {
		b.ResetTime = raw.ResetTimeSnake
	}
	value := raw.Remaining
	if len(value) == 0 || string(value) == "null" {
		value = raw.RemainingSnake
	}
	if len(value) == 0 || string(value) == "null" {
		return nil
	}
	var number json.Number
	if err := json.Unmarshal(value, &number); err != nil {
		return nil
	}
	fraction, err := strconv.ParseFloat(string(number), 64)
	if err == nil && !math.IsNaN(fraction) && !math.IsInf(fraction, 0) && fraction >= 0 && fraction <= 1 {
		b.RemainingFraction, b.Unknown = fraction, false
	}
	return nil
}

const quotaSummaryBodyLimit = 1 << 20

// RetrieveUserQuotaSummary tries the standard upstream endpoints.
func (c *Client) RetrieveUserQuotaSummary(ctx context.Context, accessToken, projectID string) (*QuotaSummaryResponse, error) {
	var lastErr error
	for i, baseURL := range BaseURLs {
		summary, status, err := c.retrieveUserQuotaSummary(ctx, baseURL, accessToken, projectID, quotaSummaryBodyLimit)
		if err == nil {
			DefaultURLAvailability.MarkSuccess(baseURL)
			return summary, nil
		}
		lastErr = err
		if i < len(BaseURLs)-1 && shouldFallbackToNextURL(nil, status) {
			continue
		}
		return nil, err
	}
	return nil, lastErr
}

// RetrieveUserQuotaSummaryFromURL respects explicit account routing without redirects.
func (c *Client) RetrieveUserQuotaSummaryFromURL(ctx context.Context, baseURL, accessToken, projectID string, limits ...int64) (*QuotaSummaryResponse, error) {
	limit := int64(quotaSummaryBodyLimit)
	if len(limits) > 0 {
		limit = limits[0]
	}
	result, _, err := c.retrieveUserQuotaSummary(ctx, baseURL, accessToken, projectID, limit)
	return result, err
}

func (c *Client) retrieveUserQuotaSummary(ctx context.Context, baseURL, accessToken, projectID string, bodyLimit int64) (*QuotaSummaryResponse, int, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if c == nil || c.httpClient == nil || baseURL == "" || bodyLimit <= 0 {
		return nil, 0, errors.New("quota summary client, endpoint and positive body limit are required")
	}
	body, err := json.Marshal(FetchAvailableModelsRequest{Project: projectID})
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/v1internal:retrieveUserQuotaSummary", strings.NewReader(string(body)))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", GetUserAgentForContext(ctx))
	client := *c.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := servertiming.Do(&client, req)
	if err != nil {
		return nil, 0, fmt.Errorf("quota summary request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, bodyLimit+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if int64(len(raw)) > bodyLimit {
		return nil, resp.StatusCode, fmt.Errorf("quota summary exceeds %d bytes", bodyLimit)
	}
	if resp.StatusCode == http.StatusForbidden {
		return nil, resp.StatusCode, &ForbiddenError{StatusCode: resp.StatusCode, Body: string(raw)}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("quota summary failed (HTTP %d)", resp.StatusCode)
	}
	var result QuotaSummaryResponse
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("decode quota summary: %w", err)
	}
	if result.Groups == nil {
		return nil, resp.StatusCode, errors.New("quota summary did not contain groups")
	}
	return &result, resp.StatusCode, nil
}
