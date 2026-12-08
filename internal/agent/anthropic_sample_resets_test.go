package agent

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/tracker"
)

// twoAccountAgent is a System default agent on a machine with a second Claude
// login (an orca profile), wired as main.go wires it. The usage API is never
// called: every reading the test needs is seeded.
type twoAccountAgent struct {
	ag            *AnthropicAgent
	st            *store.Store
	logins        *claudeLogins
	defaultID     int64
	maxID         int64
	maxTranscript string
	apiCalls      *atomic.Int32
}

func newTwoAccountAgent(t *testing.T) *twoAccountAgent {
	t.Helper()
	logins := newClaudeLogins(t, "uuid-default")
	maxTranscript := logins.profile(t, "p1", "uuid-max", "default_claude_max_5x")

	var apiCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)

	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := api.NewAnthropicClient("test-token", logger, api.WithAnthropicBaseURL(server.URL+"/api/oauth/usage"))
	ag := NewAnthropicAgent(client, st, tracker.NewAnthropicTracker(st, logger), time.Minute, logger, nil)
	ag.statuslineStaleness = statuslineStalenessDefault
	ag.SetAPIPollCycleInterval(0)
	router := NewAnthropicAccountRouter(st, logger)
	ag.SetAccountRouter(router)

	maxID, isDefault, err := router.Resolve(maxTranscript)
	if err != nil || isDefault {
		t.Fatalf("Max profile = %d, %v, %v", maxID, isDefault, err)
	}
	return &twoAccountAgent{ag: ag, st: st, logins: logins, defaultID: st.AnthropicDefaultAccountID(), maxID: maxID, maxTranscript: maxTranscript, apiCalls: &apiCalls}
}

// windows is one reading of the two windows every Claude plan has.
type windows struct {
	fiveHour, sevenDay           float64
	fiveHourReset, sevenDayReset time.Time
}

// seedAPI stores a usage-API reading for an account, as its poller does.
func (s *twoAccountAgent) seedAPI(t *testing.T, accountID int64, at time.Time, w windows) {
	t.Helper()
	snap := &api.AnthropicSnapshot{
		AccountID:  accountID,
		CapturedAt: at,
		RawJSON:    `{"five_hour":{},"seven_day":{}}`,
		Quotas: []api.AnthropicQuota{
			{Name: "five_hour", Utilization: w.fiveHour, ResetsAt: &w.fiveHourReset},
			{Name: "seven_day", Utilization: w.sevenDay, ResetsAt: &w.sevenDayReset},
		},
	}
	if _, err := s.st.InsertAnthropicSnapshot(snap); err != nil {
		t.Fatal(err)
	}
}

// pollSample writes a statusline sample from the session whose transcript is
// given and runs one poll.
func (s *twoAccountAgent) pollSample(t *testing.T, transcript string, w windows) {
	t.Helper()
	s.ag.statuslinePath = writeStatusline(t, fmt.Sprintf(
		`{"transcript_path":%q,"rate_limits":{"five_hour":{"used_percentage":%g,"resets_at":%d},"seven_day":{"used_percentage":%g,"resets_at":%d}}}`,
		transcript, w.fiveHour, w.fiveHourReset.Unix(), w.sevenDay, w.sevenDayReset.Unix()))
	s.ag.poll(context.Background())
}

// latest returns an account's newest five_hour and seven_day utilization.
func (s *twoAccountAgent) latest(t *testing.T, accountID int64) (float64, float64) {
	t.Helper()
	snap, err := s.st.QueryLatestAnthropicForAccount(accountID)
	if err != nil || snap == nil {
		t.Fatalf("account %d latest = %v, %v", accountID, snap, err)
	}
	var f, w float64
	for _, q := range snap.Quotas {
		switch q.Name {
		case "five_hour":
			f = q.Utilization
		case "seven_day":
			w = q.Utilization
		}
	}
	return f, w
}

func minuteFromNow(d time.Duration) time.Time {
	return time.Now().UTC().Add(d).Truncate(time.Minute)
}

// One session can run on another Claude account than the config dir it was
// started from, so where a sample came from does not say whose limits it
// carries. Its reset times do: every account's windows reset at their own
// times, which its usage-API readings give. A sample goes to the account whose
// reset times it carries, and one that matches no account is dropped.
func TestAnthropicAgent_StatuslineGoesToTheAccountItsResetsMatch(t *testing.T) {
	s := newTwoAccountAgent(t)
	pro := windows{35, 17, minuteFromNow(70 * time.Minute), minuteFromNow(75 * time.Hour)}
	max := windows{14, 2, minuteFromNow(280 * time.Minute), minuteFromNow(100 * time.Hour)}
	at := time.Now().UTC().Add(-time.Minute)
	s.seedAPI(t, s.defaultID, at, pro)
	s.seedAPI(t, s.maxID, at, max)

	// The Max profile's session, running on the Pro account.
	s.pollSample(t, s.maxTranscript, windows{36, 17, pro.fiveHourReset, pro.sevenDayReset})
	if f, _ := s.latest(t, s.defaultID); f != 36 {
		t.Errorf("Pro five_hour = %v, want 36 from the sample carrying its reset times", f)
	}
	if f, w := s.latest(t, s.maxID); f != 14 || w != 2 {
		t.Errorf("Max = %v/%v, want its own 14/2: Pro's limits must not land on it", f, w)
	}

	// The default dir's session, running on the Max account.
	s.pollSample(t, s.logins.defaultTranscript(), windows{15, 2, max.fiveHourReset, max.sevenDayReset})
	if f, _ := s.latest(t, s.maxID); f != 15 {
		t.Errorf("Max five_hour = %v, want 15 from the sample carrying its reset times", f)
	}
	if f, _ := s.latest(t, s.defaultID); f != 36 {
		t.Errorf("Pro five_hour = %v, want 36: Max's limits must not land on it", f)
	}

	// Reset times no account has: whose they are cannot be known.
	s.pollSample(t, s.maxTranscript, windows{60, 60, minuteFromNow(2 * time.Hour), minuteFromNow(140 * time.Hour)})
	if f, _ := s.latest(t, s.maxID); f != 15 {
		t.Errorf("Max five_hour = %v after a sample matching no account, want 15", f)
	}
	if f, _ := s.latest(t, s.defaultID); f != 36 {
		t.Errorf("Pro five_hour = %v after a sample matching no account, want 36", f)
	}
	if n := s.apiCalls.Load(); n != 0 {
		t.Errorf("API calls = %d, want 0", n)
	}
}

// A window that has ended since the account's last API reading has a new
// reset time the reading cannot know: it is no evidence against the sample.
func TestAnthropicAgent_StatuslineAfterAWindowEndsStaysOnItsAccount(t *testing.T) {
	s := newTwoAccountAgent(t)
	ended := windows{90, 40, time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Minute), minuteFromNow(100 * time.Hour)}
	s.seedAPI(t, s.defaultID, time.Now().UTC().Add(-time.Minute), windows{35, 17, minuteFromNow(70 * time.Minute), minuteFromNow(75 * time.Hour)})
	s.seedAPI(t, s.maxID, time.Now().UTC().Add(-10*time.Minute), ended)

	s.pollSample(t, s.maxTranscript, windows{1, 40, minuteFromNow(5 * time.Hour), ended.sevenDayReset})
	if f, w := s.latest(t, s.maxID); f != 1 || w != 40 {
		t.Errorf("Max = %v/%v, want 1/40 from its own session after its five-hour window ended", f, w)
	}
}

// A session that has been idle keeps reporting the limits of its last reply.
// Within one window usage only grows, so a lower value on the same reset time
// is that old reading: it must not roll the account back.
func TestAnthropicAgent_IdleSessionStatuslineDoesNotRollBack(t *testing.T) {
	s := newTwoAccountAgent(t)
	pro := windows{35, 17, minuteFromNow(70 * time.Minute), minuteFromNow(75 * time.Hour)}
	max := windows{14, 2, minuteFromNow(280 * time.Minute), minuteFromNow(100 * time.Hour)}
	s.seedAPI(t, s.defaultID, time.Now().UTC().Add(-time.Minute), pro)
	s.seedAPI(t, s.maxID, time.Now().UTC().Add(-time.Minute), max)

	s.pollSample(t, s.logins.defaultTranscript(), windows{18, 15, pro.fiveHourReset, pro.sevenDayReset})
	if f, w := s.latest(t, s.defaultID); f != 35 || w != 17 {
		t.Errorf("Pro = %v/%v, want 35/17: an idle session's older 18/15 must not replace it", f, w)
	}
	s.pollSample(t, s.maxTranscript, windows{5, 2, max.fiveHourReset, max.sevenDayReset})
	if f, _ := s.latest(t, s.maxID); f != 14 {
		t.Errorf("Max five_hour = %v, want 14: an idle session's older 5 must not replace it", f)
	}

	// The statusline reports up to a point below the API for the same moment
	// (seen live: 67/21 against the API's 68/22). That is current, not old.
	s.pollSample(t, s.logins.defaultTranscript(), windows{34, 16, pro.fiveHourReset, pro.sevenDayReset})
	if f, w := s.latest(t, s.defaultID); f != 34 || w != 16 {
		t.Errorf("Pro = %v/%v, want 34/16: a point below the API is rounding, not an old reading", f, w)
	}

	s.pollSample(t, s.logins.defaultTranscript(), windows{37, 18, pro.fiveHourReset, pro.sevenDayReset})
	if f, w := s.latest(t, s.defaultID); f != 37 || w != 18 {
		t.Errorf("Pro = %v/%v, want the newer 37/18", f, w)
	}
}

// Anthropic can reset usage early and keep the reset time; only an API
// reading records that. An account that is not being polled (statusline-only,
// or only an old API reading left) is never held back, or it would stay on its
// old high value until the window ends.
func TestAnthropicAgent_StatuslineDropWithoutRecentAPIReadingIsKept(t *testing.T) {
	s := newTwoAccountAgent(t)
	pro := windows{90, 60, minuteFromNow(70 * time.Minute), minuteFromNow(75 * time.Hour)}
	s.pollSample(t, s.logins.defaultTranscript(), pro)
	s.pollSample(t, s.logins.defaultTranscript(), windows{0, 0, pro.fiveHourReset, pro.sevenDayReset})
	if f, w := s.latest(t, s.defaultID); f != 0 || w != 0 {
		t.Errorf("Pro = %v/%v, want 0/0: with no API reading an early reset must show", f, w)
	}

	max := windows{80, 50, minuteFromNow(280 * time.Minute), minuteFromNow(100 * time.Hour)}
	s.seedAPI(t, s.maxID, time.Now().UTC().Add(-olderThanStoredPollAge-time.Minute), max)
	s.pollSample(t, s.maxTranscript, windows{1, 0, max.fiveHourReset, max.sevenDayReset})
	if f, w := s.latest(t, s.maxID); f != 1 || w != 0 {
		t.Errorf("Max = %v/%v, want 1/0: an API reading older than the poll age must not hold an early reset back", f, w)
	}
}

// A sample the session layout cannot place (a profile sharing ~/.claude/projects
// and no session record) still goes to an account when its reset times match
// exactly one account on both windows.
func TestAnthropicAgent_UnplacedStatuslineGoesToTheAccountItsResetsMatch(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-default")
	profile := sharedProjectsLogin(t, logins, "uuid-max")

	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ag := NewAnthropicAgent(api.NewAnthropicClient("test-token", logger, api.WithAnthropicBaseURL("http://127.0.0.1:1/api/oauth/usage")),
		st, tracker.NewAnthropicTracker(st, logger), time.Minute, logger, nil)
	ag.statuslineStaleness = statuslineStalenessDefault
	ag.SetAPIPollCycleInterval(0)
	router := NewAnthropicAccountRouter(st, logger)
	ag.SetAccountRouter(router)
	knowProfile(t, router, profile)
	maxID, _, err := router.Resolve(filepath.Join(profile, "projects", "p", "session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	s := &twoAccountAgent{ag: ag, st: st, logins: logins, defaultID: st.AnthropicDefaultAccountID(), maxID: maxID}
	max := windows{14, 2, minuteFromNow(280 * time.Minute), minuteFromNow(100 * time.Hour)}
	s.seedAPI(t, s.defaultID, time.Now().UTC().Add(-time.Minute), windows{35, 17, minuteFromNow(70 * time.Minute), minuteFromNow(75 * time.Hour)})
	s.seedAPI(t, maxID, time.Now().UTC().Add(-time.Minute), max)

	s.pollSample(t, logins.defaultTranscript(), windows{16, 3, max.fiveHourReset, max.sevenDayReset})
	if f, w := s.latest(t, maxID); f != 16 || w != 3 {
		t.Errorf("Max = %v/%v, want 16/3 from the sample carrying its reset times", f, w)
	}
	if f, _ := s.latest(t, s.defaultID); f != 35 {
		t.Errorf("Pro five_hour = %v, want 35", f)
	}
}

func TestPickSampleAccount(t *testing.T) {
	at := time.Now().UTC()
	reading := func(fiveHour, sevenDay time.Time) *api.AnthropicSnapshot {
		return &api.AnthropicSnapshot{CapturedAt: at, Quotas: []api.AnthropicQuota{
			{Name: "five_hour", ResetsAt: &fiveHour},
			{Name: "seven_day", ResetsAt: &sevenDay},
		}}
	}
	a5, a7 := at.Add(time.Hour), at.Add(70*time.Hour)
	b5, b7 := at.Add(3*time.Hour), at.Add(100*time.Hour)
	past := at.Add(-time.Minute)
	sample := reading(a5.Add(30*time.Second), a7)

	cases := []struct {
		name   string
		named  int64
		refs   map[int64]*api.AnthropicSnapshot
		want   int64
		wantOK bool
	}{
		{"named agrees", 1, map[int64]*api.AnthropicSnapshot{1: reading(a5, a7), 2: reading(b5, b7)}, 1, true},
		{"another account agrees", 2, map[int64]*api.AnthropicSnapshot{1: reading(a5, a7), 2: reading(b5, b7)}, 1, true},
		{"none named, one agrees", 0, map[int64]*api.AnthropicSnapshot{1: reading(a5, a7), 2: reading(b5, b7)}, 1, true},
		{"named contradicts, none agrees", 2, map[int64]*api.AnthropicSnapshot{2: reading(b5, b7)}, 0, false},
		{"none named, none agrees", 0, map[int64]*api.AnthropicSnapshot{2: reading(b5, b7)}, 0, false},
		{"named has no reading", 2, map[int64]*api.AnthropicSnapshot{}, 2, true},
		{"named reading has ended", 2, map[int64]*api.AnthropicSnapshot{2: reading(past, past)}, 2, true},
		// One window can coincide by chance; two from another account win.
		{"named agrees on one window only", 2, map[int64]*api.AnthropicSnapshot{1: reading(a5, a7), 2: reading(past, a7)}, 1, true},
		{"named agrees on one window, no rival", 2, map[int64]*api.AnthropicSnapshot{2: reading(past, a7)}, 2, true},
		{"two accounts agree, none named", 0, map[int64]*api.AnthropicSnapshot{1: reading(a5, a7), 2: reading(a5, a7)}, 0, false},
		{"two accounts agree, one named", 2, map[int64]*api.AnthropicSnapshot{1: reading(a5, a7), 2: reading(a5, a7)}, 2, true},
	}
	for _, c := range cases {
		got, ok := pickSampleAccount(sample, c.named, c.refs)
		if got != c.want || ok != c.wantOK {
			t.Errorf("%s: got %d, %v; want %d, %v", c.name, got, ok, c.want, c.wantOK)
		}
	}
}
