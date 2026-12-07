package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/notify"
)

// AnthropicAccountPoller polls the usage API for Claude logins other than the
// System default, strictly read-only.
//
// The statusline only carries the 5-hour and weekly limits. Quotas such as
// Weekly Fable on a Max plan come from the usage API alone, so a login used
// through orca (or any CLAUDE_CONFIG_DIR) needs API polls too. Its token
// belongs to Claude Code: the poller reads it from that config dir's Keychain
// item or .credentials.json on every poll and never refreshes, rotates or
// writes it. An expired or rejected token is simply waited out until Claude
// Code refreshes it the next time that login is used; the dashboard keeps
// showing the last data meanwhile.
type AnthropicAccountPoller struct {
	router *AnthropicAccountRouter
	logger *slog.Logger

	interval     time.Duration // between polls of one login
	tick         time.Duration // how often due logins are checked
	credsRetry   time.Duration // after a config dir had no readable token
	maxBackoff   time.Duration // ceiling for the 429 backoff
	readCreds    func(dir string) (*api.AnthropicCredentials, error)
	fetch        func(ctx context.Context, token string) (*api.AnthropicQuotaResponse, error)
	pollingCheck func() bool
	notifier     *notify.NotificationEngine
	now          func() time.Time

	mu     sync.Mutex
	states map[string]*anthropicLoginPollState // by config dir
}

type anthropicLoginPollState struct {
	nextAt     time.Time
	rateLimits int    // consecutive 429s
	badToken   string // a token the API rejected; skipped until the stored one changes

	// token is the token of the last stored poll. A /login in the dir to
	// another account rewrites the identity file and the token, in either
	// order:
	//   - identity first: until the token changes too (fromToken is the old
	//     one), a response would be the previous account's;
	//   - token first: a new token under an unchanged identity can be the
	//     next account's, or just Claude Code refreshing it. It is used only
	//     once it has stood for anthropicLoginSwitchGrace (seenToken first
	//     appeared at changedAt) with the identity unchanged.
	token     string
	awaiting  bool
	fromToken string
	seenToken string
	changedAt time.Time
	observed  int64 // the account the dir was signed in to at the last poll
}

// anthropicLoginSwitchGrace is how long a new token must stand, with the
// login unchanged, before a reading made with it is stored. A /login writes
// the identity file and the token within seconds of each other.
const anthropicLoginSwitchGrace = 2 * time.Minute

// Defaults: one poll per login every 5 minutes stays well inside the usage
// endpoint's per-token limit (about 5 requests before a 429 window), which
// matters because the token is shared with Claude Code and cannot be swapped
// for a fresh one here.
const (
	anthropicLoginPollInterval     = 5 * time.Minute
	anthropicLoginPollTick         = time.Minute
	anthropicLoginCredsRetry       = 30 * time.Minute
	anthropicLoginRateLimitMax     = time.Hour
	anthropicLoginTokenExpirySlack = 30 * time.Second
)

// NewAnthropicAccountPoller returns a poller for the logins the router knows.
// readCreds reads a config dir's credentials without changing them (see
// api.ReadAnthropicConfigDirCredentials); fetch calls the usage API with a
// token.
func NewAnthropicAccountPoller(router *AnthropicAccountRouter, logger *slog.Logger,
	readCreds func(dir string) (*api.AnthropicCredentials, error),
	fetch func(ctx context.Context, token string) (*api.AnthropicQuotaResponse, error)) *AnthropicAccountPoller {
	if logger == nil {
		logger = slog.Default()
	}
	return &AnthropicAccountPoller{
		router:     router,
		logger:     logger,
		interval:   anthropicLoginPollInterval,
		tick:       anthropicLoginPollTick,
		credsRetry: anthropicLoginCredsRetry,
		maxBackoff: anthropicLoginRateLimitMax,
		readCreds:  readCreds,
		fetch:      fetch,
		now:        time.Now,
		states:     map[string]*anthropicLoginPollState{},
	}
}

// AnthropicRunner runs the System default's agent, the other-login poller and
// the profile account agents under the one "anthropic" manager key, so
// turning Anthropic off stops them all. Any part may be absent: a Docker
// setup with only ANTHROPIC_TOKEN_<NAME> accounts has no default agent.
type AnthropicRunner struct {
	Agent    AgentRunner
	Logins   *AnthropicAccountPoller
	Profiles []AgentRunner
}

// Run returns when ctx is done or the default agent stops; everything else
// stops with it.
func (r *AnthropicRunner) Run(ctx context.Context) error {
	if r.Logins == nil && len(r.Profiles) == 0 && r.Agent != nil {
		return r.Agent.Run(ctx)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	if r.Logins != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = r.Logins.Run(ctx)
		}()
	}
	for _, p := range r.Profiles {
		wg.Add(1)
		go func(p AgentRunner) {
			defer wg.Done()
			_ = p.Run(ctx)
		}(p)
	}
	var err error
	if r.Agent != nil {
		err = r.Agent.Run(ctx)
	} else {
		<-ctx.Done()
	}
	cancel()
	wg.Wait()
	return err
}

// SetPollingCheck makes every round ask whether Anthropic polling is on.
func (p *AnthropicAccountPoller) SetPollingCheck(fn func() bool) { p.pollingCheck = fn }

// SetNotifier sends quota alerts for these logins, keyed by account.
func (p *AnthropicAccountPoller) SetNotifier(n *notify.NotificationEngine) { p.notifier = n }

// Run polls until ctx is done.
func (p *AnthropicAccountPoller) Run(ctx context.Context) error {
	p.pollDue(ctx)
	t := time.NewTicker(p.tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			p.pollDue(ctx)
		}
	}
}

// pollDue polls every login whose next poll time has come.
func (p *AnthropicAccountPoller) pollDue(ctx context.Context) {
	if p.pollingCheck != nil && !p.pollingCheck() {
		return
	}
	for _, dir := range p.router.ConfigDirs() {
		if ctx.Err() != nil {
			return
		}
		p.mu.Lock()
		st := p.states[dir]
		if st == nil {
			st = &anthropicLoginPollState{}
			p.states[dir] = st
		}
		due := !p.now().Before(st.nextAt)
		p.mu.Unlock()
		if due {
			p.pollDir(ctx, dir, st)
		}
	}
}

func (p *AnthropicAccountPoller) pollDir(ctx context.Context, dir string, st *anthropicLoginPollState) {
	now := p.now()
	next := now.Add(p.interval)
	defer func() {
		p.mu.Lock()
		st.nextAt = next
		p.mu.Unlock()
	}()

	accountID, isDefault, err := p.router.ResolveDir(dir)
	if err != nil || isDefault {
		// Unreadable identity, or a dir signed in to the System default's
		// login: the main agent already polls that one.
		return
	}
	creds, err := p.readCreds(dir)
	if err != nil || creds == nil || creds.AccessToken == "" {
		p.logger.Debug("No readable token for a Claude login, retrying later", "account", accountID, "error", err)
		next = now.Add(p.credsRetry)
		return
	}
	if st.observed != 0 && st.observed != accountID {
		// Signed in to another account since the last poll: wait for a token
		// other than the last stored one, and count the grace from the new
		// login, not from a token first seen under the previous one.
		if st.token != "" {
			st.awaiting, st.fromToken = true, st.token
		}
		st.seenToken, st.changedAt = "", time.Time{}
	}
	st.observed = accountID
	if st.awaiting {
		if creds.AccessToken == st.fromToken {
			p.logger.Debug("Claude login changed; waiting for its new token", "account", accountID)
			next = now.Add(anthropicLoginSwitchGrace)
			return
		}
		st.awaiting, st.fromToken = false, ""
	}
	if st.token != "" && creds.AccessToken != st.token {
		if creds.AccessToken != st.seenToken {
			st.seenToken, st.changedAt = creds.AccessToken, now
		}
		if now.Sub(st.changedAt) < anthropicLoginSwitchGrace {
			next = now.Add(anthropicLoginSwitchGrace)
			return
		}
	}
	if creds.AccessToken == st.badToken {
		return // rejected before; Claude Code has not refreshed it yet
	}
	if !creds.ExpiresAt.IsZero() && now.Add(anthropicLoginTokenExpirySlack).After(creds.ExpiresAt) {
		p.logger.Debug("Token of a Claude login has expired; waiting for Claude Code to refresh it", "account", accountID)
		return
	}

	resp, err := p.fetch(ctx, creds.AccessToken)
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return
	case errors.Is(err, api.ErrAnthropicRateLimited):
		st.rateLimits++
		backoff := p.interval << min(st.rateLimits, 4)
		if backoff > p.maxBackoff {
			backoff = p.maxBackoff
		}
		next = now.Add(backoff)
		p.logger.Info("Usage API rate limited for a Claude login, backing off", "account", accountID, "retry_in", backoff)
		return
	case errors.Is(err, api.ErrAnthropicUnauthorized), errors.Is(err, api.ErrAnthropicForbidden):
		st.badToken = creds.AccessToken
		p.logger.Info("Usage API rejected the token of a Claude login; waiting for Claude Code to refresh it", "account", accountID)
		return
	default:
		p.logger.Debug("Usage API poll failed for a Claude login", "account", accountID, "error", err)
		return
	}
	st.rateLimits = 0

	// The response does not say whose usage it is. Store it only if the dir
	// is still signed in to the same login as before the request.
	if again, _, err := p.router.ResolveDir(dir); err != nil || again != accountID {
		next = now
		return
	}
	snapshot := resp.ToSnapshot(now.UTC())
	snapshot.AccountID = accountID
	if err := p.router.RecordAPI(snapshot); err != nil {
		p.logger.Error("Failed to store a usage API snapshot for a Claude login", "account", accountID, "error", err)
		return
	}
	st.token, st.seenToken = creds.AccessToken, ""
	p.logger.Info("Anthropic poll complete", "source", "api", "account", accountID, "quota_count", len(snapshot.Quotas))
	if p.notifier != nil {
		label := p.router.DirLabel(dir)
		for _, q := range snapshot.Quotas {
			p.notifier.Check(notify.QuotaStatus{
				Provider:     "anthropic",
				QuotaKey:     q.Name,
				Utilization:  q.Utilization,
				ResetAt:      derefTime(q.ResetsAt),
				AccountID:    fmt.Sprint(accountID),
				AccountLabel: label,
			})
		}
	}
}
