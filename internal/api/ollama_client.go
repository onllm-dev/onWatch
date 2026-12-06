package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

const (
	ollamaDefaultBaseURL = "https://ollama.com"
	ollamaUserAgent      = "onWatch"
	ollamaTimeout        = 20 * time.Second
	ollamaMaxBodyBytes   = 1 << 20 // 1 MiB
)

var (
	ErrOllamaMissingAPIKey   = errors.New("ollama: missing API key")
	ErrOllamaUnauthorized    = errors.New("ollama: unauthorized - invalid or revoked API key")
	ErrOllamaRateLimited     = errors.New("ollama: rate limited")
	ErrOllamaServerError     = errors.New("ollama: server error")
	ErrOllamaNetworkError    = errors.New("ollama: network error")
	ErrOllamaInvalidResponse = errors.New("ollama: invalid response")
)

// OllamaClient talks to ollama.com with an API key from ollama.com/settings/keys.
type OllamaClient struct {
	httpClient   *http.Client
	logger       *slog.Logger
	apiKey       string
	baseURL      string
	monthlyLimit float64
	resetDay     int
	now          func() time.Time
}

type OllamaClientOption func(*OllamaClient)

func WithOllamaBaseURL(baseURL string) OllamaClientOption {
	return func(c *OllamaClient) {
		c.baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	}
}

func WithOllamaTimeout(timeout time.Duration) OllamaClientOption {
	return func(c *OllamaClient) {
		c.httpClient.Timeout = timeout
	}
}

func WithOllamaHTTPTransport(rt http.RoundTripper) OllamaClientOption {
	return func(c *OllamaClient) {
		c.httpClient.Transport = rt
	}
}

// WithOllamaMonthlyLimit overrides the included credit quota limit in USD.
// It has no effect on legacy percentage windows.
func WithOllamaMonthlyLimit(usd float64) OllamaClientOption {
	return func(c *OllamaClient) {
		c.monthlyLimit = usd
	}
}

// WithOllamaResetDay overrides the monthly credit quota reset day (1-31).
// It has no effect on legacy percentage windows.
func WithOllamaResetDay(day int) OllamaClientOption {
	return func(c *OllamaClient) {
		c.resetDay = day
	}
}

func withOllamaNow(now func() time.Time) OllamaClientOption {
	return func(c *OllamaClient) {
		c.now = now
	}
}

func NewOllamaClient(apiKey string, logger *slog.Logger, opts ...OllamaClientOption) *OllamaClient {
	if logger == nil {
		logger = slog.Default()
	}
	c := &OllamaClient{
		httpClient: &http.Client{
			Timeout: ollamaTimeout,
			Transport: &http.Transport{
				MaxIdleConns:          1,
				MaxIdleConnsPerHost:   1,
				ResponseHeaderTimeout: ollamaTimeout,
				IdleConnTimeout:       30 * time.Second,
				TLSHandshakeTimeout:   10 * time.Second,
				ForceAttemptHTTP2:     true,
			},
		},
		logger:  logger,
		apiKey:  strings.TrimSpace(apiKey),
		baseURL: ollamaDefaultBaseURL,
		now:     time.Now,
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// FetchSnapshot obtains current quotas from /api/balance. Usage history and
// account details are best effort; neither substitutes for a current balance.
func (c *OllamaClient) FetchSnapshot(ctx context.Context) (*OllamaSnapshot, error) {
	if c.apiKey == "" {
		return nil, ErrOllamaMissingAPIKey
	}

	balanceBody, err := c.do(ctx, http.MethodGet, "/api/balance")
	if err != nil {
		return nil, err
	}
	balance, err := ParseOllamaBalance(balanceBody)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid balance JSON or format", ErrOllamaInvalidResponse)
	}

	var usage *OllamaUsageResponse
	var storedUsage json.RawMessage
	usageBody, err := c.do(ctx, http.MethodGet, "/api/usage?range=7d&group_by=model")
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		c.logger.Warn("Ollama usage history unavailable this poll", "error", err)
	} else if parsed, perr := ParseOllamaUsage(usageBody); perr != nil {
		c.logger.Warn("Ollama usage history returned unexpected JSON")
	} else if parsed.Range != "7d" || parsed.GroupBy != "model" {
		c.logger.Warn("Ollama usage history returned an unexpected range or grouping")
	} else {
		usage = parsed
		// The per-day buckets are never read back. Store the range, activity
		// window and per-model totals only, so raw_json does not carry the
		// whole usage history on every poll. Old rows with buckets still parse.
		stored := *parsed
		stored.Buckets = []OllamaUsageBucket{}
		if encoded, mErr := json.Marshal(stored); mErr == nil {
			storedUsage = encoded
		}
	}

	var me *OllamaMeResponse
	meBody, err := c.do(ctx, http.MethodPost, "/api/me")
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		c.logger.Warn("Ollama account details unavailable this poll", "error", err)
	} else if parsed, perr := ParseOllamaMe(meBody); perr != nil {
		c.logger.Warn("Ollama account details returned unexpected JSON")
	} else {
		me = parsed
	}

	// Cannot fail: both parts were already parsed as JSON.
	raw, _ := json.Marshal(struct {
		Balance json.RawMessage `json:"balance"`
		Usage   json.RawMessage `json:"usage,omitempty"`
	}{Balance: json.RawMessage(balanceBody), Usage: storedUsage})
	snap := BuildOllamaSnapshot(balance, usage, me, string(raw), c.now())
	applyOllamaOverrides(snap, c.monthlyLimit, c.resetDay)
	return snap, nil
}

// User-supplied overrides affect the derived monthly display quota only. The
// API-reported balances and billing period remain intact in Balance/RawJSON.
func applyOllamaOverrides(s *OllamaSnapshot, monthlyLimit float64, resetDay int) {
	for i := range s.Quotas {
		q := &s.Quotas[i]
		if q.Name != OllamaQuotaMonthly {
			continue
		}
		if monthlyLimit > 0 {
			q.Limit = monthlyLimit
			q.Utilization = clampOllamaPercent(q.Used / monthlyLimit * 100)
			s.MonthlyLimitUSD = monthlyLimit
		}
		if anchor := OllamaResetAnchor(resetDay, nil, s.CapturedAt); anchor != nil {
			reset := OllamaNextReset(*anchor, s.CapturedAt)
			q.ResetsAt = &reset
		}
	}
}

func (c *OllamaClient) do(ctx context.Context, method, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: build request: %v", ErrOllamaNetworkError, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", ollamaUserAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %v", ErrOllamaNetworkError, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, ollamaMaxBodyBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: read body: %v", ErrOllamaNetworkError, err)
	}
	if len(body) > ollamaMaxBodyBytes {
		return nil, fmt.Errorf("%w: response body too large", ErrOllamaInvalidResponse)
	}

	switch {
	case resp.StatusCode == http.StatusOK:
		return body, nil
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, ErrOllamaUnauthorized
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, ErrOllamaRateLimited
	case resp.StatusCode >= 500:
		return nil, fmt.Errorf("%w: http %d", ErrOllamaServerError, resp.StatusCode)
	default:
		// Do not echo a server response that could contain account information.
		return nil, fmt.Errorf("%w: http %d", ErrOllamaInvalidResponse, resp.StatusCode)
	}
}

// IsOllamaAuthError reports whether err means the key was rejected.
func IsOllamaAuthError(err error) bool {
	return errors.Is(err, ErrOllamaUnauthorized)
}
