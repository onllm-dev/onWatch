package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// LiteLLMDefaultBaseURL is the proxy's own default address (`litellm --port 4000`).
const LiteLLMDefaultBaseURL = "http://localhost:4000"

const litellmMaxBody = 1 << 20

var (
	ErrLiteLLMNetwork         = errors.New("litellm: proxy unreachable")
	ErrLiteLLMMissingKey      = errors.New("litellm: missing virtual key")
	ErrLiteLLMInvalidBaseURL  = errors.New("litellm: invalid proxy base URL")
	ErrLiteLLMUnauthorized    = errors.New("litellm: virtual key rejected")
	ErrLiteLLMNoBudget        = errors.New("litellm: key has no budget record; use a virtual key, not the proxy master key")
	ErrLiteLLMRateLimited     = errors.New("litellm: rate limited")
	ErrLiteLLMServerError     = errors.New("litellm: server error")
	ErrLiteLLMInvalidResponse = errors.New("litellm: invalid key info response")
)

// NormalizeLiteLLMBaseURL accepts the address users already give the LiteLLM
// SDK or an OpenAI client: a bare origin or a path prefix, with or without a
// trailing /v1. An empty value means the proxy's default address.
func NormalizeLiteLLMBaseURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return LiteLLMDefaultBaseURL, nil
	}
	trimmed = strings.TrimRight(strings.TrimSuffix(trimmed, "/v1"), "/")
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", ErrLiteLLMInvalidBaseURL
	}
	return trimmed, nil
}

// LiteLLMClient reads budgets from a LiteLLM proxy's management API. It never
// calls an inference endpoint, so a poll spends nothing.
type LiteLLMClient struct {
	key     string
	baseURL string
	baseErr error
	http    *http.Client
}

type LiteLLMClientOption func(*LiteLLMClient)

// WithLiteLLMTimeout shrinks the whole-request budget for tests.
func WithLiteLLMTimeout(timeout time.Duration) LiteLLMClientOption {
	return func(c *LiteLLMClient) { c.http.Timeout = timeout }
}

func NewLiteLLMClient(baseURL, key string, opts ...LiteLLMClientOption) *LiteLLMClient {
	base, err := NormalizeLiteLLMBaseURL(baseURL)
	c := &LiteLLMClient{
		key:     strings.TrimSpace(key),
		baseURL: base,
		baseErr: err,
		http: &http.Client{
			Timeout: 20 * time.Second,
			// A redirect could carry the key to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{
				MaxIdleConns:          1,
				MaxIdleConnsPerHost:   1,
				IdleConnTimeout:       30 * time.Second,
				ResponseHeaderTimeout: 20 * time.Second,
				TLSHandshakeTimeout:   10 * time.Second,
				ForceAttemptHTTP2:     true,
			},
		},
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

type litellmKeyInfo struct {
	Info *struct {
		KeyName        string     `json:"key_name"`
		KeyAlias       *string    `json:"key_alias"`
		Spend          float64    `json:"spend"`
		MaxBudget      *float64   `json:"max_budget"`
		BudgetDuration *string    `json:"budget_duration"`
		BudgetResetAt  *time.Time `json:"budget_reset_at"`
		TeamID         *string    `json:"team_id"`
		Blocked        *bool      `json:"blocked"`
	} `json:"info"`
}

type litellmTeamInfo struct {
	TeamInfo *struct {
		TeamAlias      *string    `json:"team_alias"`
		Spend          float64    `json:"spend"`
		MaxBudget      *float64   `json:"max_budget"`
		BudgetDuration *string    `json:"budget_duration"`
		BudgetResetAt  *time.Time `json:"budget_reset_at"`
	} `json:"team_info"`
}

func (c *LiteLLMClient) get(ctx context.Context, path string, query url.Values) (int, []byte, error) {
	target := c.baseURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, nil, errors.New("litellm: cannot construct request")
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}
		return 0, nil, ErrLiteLLMNetwork
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, litellmMaxBody+1))
	if err != nil || len(body) > litellmMaxBody {
		return resp.StatusCode, nil, ErrLiteLLMInvalidResponse
	}
	return resp.StatusCode, body, nil
}

func litellmStatusError(status int) error {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return ErrLiteLLMUnauthorized
	case status == http.StatusTooManyRequests:
		return ErrLiteLLMRateLimited
	case status >= 500:
		return fmt.Errorf("%w: HTTP %d", ErrLiteLLMServerError, status)
	default:
		return fmt.Errorf("litellm: HTTP %d", status)
	}
}

// FetchSnapshot reads the key's budget from /key/info and, when the key
// belongs to a team the key may read, the team's budget from /team/info.
// Errors never contain response bodies or the key.
func (c *LiteLLMClient) FetchSnapshot(ctx context.Context) (*LiteLLMSnapshot, error) {
	if c.key == "" {
		return nil, ErrLiteLLMMissingKey
	}
	if c.baseErr != nil {
		return nil, c.baseErr
	}
	status, body, err := c.get(ctx, "/key/info", nil)
	if err != nil {
		return nil, err
	}
	// The proxy keeps budgets on virtual keys only; the master key has no row.
	if status == http.StatusNotFound {
		return nil, ErrLiteLLMNoBudget
	}
	if status != http.StatusOK {
		return nil, litellmStatusError(status)
	}
	var keyInfo litellmKeyInfo
	if err := json.Unmarshal(body, &keyInfo); err != nil || keyInfo.Info == nil {
		return nil, ErrLiteLLMInvalidResponse
	}
	info := keyInfo.Info
	snap := &LiteLLMSnapshot{
		CapturedAt: time.Now().UTC(),
		KeyName:    info.KeyName,
		Blocked:    info.Blocked != nil && *info.Blocked,
		Key: LiteLLMBudget{
			Spend:          info.Spend,
			MaxBudget:      info.MaxBudget,
			BudgetDuration: info.BudgetDuration,
			BudgetResetAt:  info.BudgetResetAt,
		},
	}
	if info.KeyAlias != nil {
		snap.KeyAlias = *info.KeyAlias
	}
	// key_name is the proxy's masked form (sk-...abcd); never keep a value that
	// would reveal the key itself.
	if strings.Contains(snap.KeyName, c.key) || strings.Contains(snap.KeyAlias, c.key) {
		return nil, ErrLiteLLMInvalidResponse
	}

	if info.TeamID != nil && strings.TrimSpace(*info.TeamID) != "" {
		team, err := c.fetchTeam(ctx, strings.TrimSpace(*info.TeamID))
		if err != nil {
			return nil, err
		}
		snap.Team = team
	}
	return snap, nil
}

// fetchTeam returns nil when the key may not read its team, or the team is
// gone while its keys live on: there is no team budget to show, which is not
// a failed poll.
func (c *LiteLLMClient) fetchTeam(ctx context.Context, teamID string) (*LiteLLMBudget, error) {
	status, body, err := c.get(ctx, "/team/info", url.Values{"team_id": {teamID}})
	if err != nil {
		return nil, err
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound {
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, litellmStatusError(status)
	}
	var teamInfo litellmTeamInfo
	if err := json.Unmarshal(body, &teamInfo); err != nil || teamInfo.TeamInfo == nil {
		return nil, ErrLiteLLMInvalidResponse
	}
	t := teamInfo.TeamInfo
	team := &LiteLLMBudget{
		Spend:          t.Spend,
		MaxBudget:      t.MaxBudget,
		BudgetDuration: t.BudgetDuration,
		BudgetResetAt:  t.BudgetResetAt,
	}
	if t.TeamAlias != nil {
		team.Alias = *t.TeamAlias
	}
	return team, nil
}
