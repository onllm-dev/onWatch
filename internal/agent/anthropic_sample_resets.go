package agent

import (
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
)

// A statusline sample carries no account, and where it came from is not proof
// of whose limits it holds: one session can run on another Claude account than
// the config dir it was started from. Its reset times are. Every account's
// five-hour and weekly windows reset at their own times, and its usage-API
// readings (polled with that account's own token) give them. So a sample is
// checked against each account's newest API reading before it is stored.

// resetMatchTolerance is how far a sample's reset time may be from an API
// reading's and still name the same window. The statusline rounds to the
// second; API readings jitter by under a second.
const resetMatchTolerance = 90 * time.Second

// sampleRefLookback bounds how old an account's API reading may be to check a
// sample against it. Each account is polled far more often than this.
const sampleRefLookback = 6 * time.Hour

// olderThanStoredPollAge is how recent an account's API reading must be for
// olderThanStored to hold samples back. Alongside the statusline the System
// default is polled every 10 polls (10 minutes at the default interval), other
// logins more often.
const olderThanStoredPollAge = 20 * time.Minute

// roundingSlack is how far below a stored value a sample may be and still
// count as current. The statusline reports usage up to a point below the API
// for the same moment (67 against the API's 68).
const roundingSlack = 1.5

// resetsVerdict is what an account's API reading says about a sample.
type resetsVerdict int

const (
	resetsUnknown    resetsVerdict = iota // no window to compare
	resetsContradict                      // a window resets at another time
	resetsMatch                           // every comparable window agrees
)

// compareResets compares the sample's windows with ref's. A window counts only
// when both carry a reset time and ref's had not passed when the sample was
// written: after a window ends its next reset time is not in ref. agreed is the
// number of windows that agree.
func compareResets(sample, ref *api.AnthropicSnapshot) (resetsVerdict, int) {
	refResets := map[string]time.Time{}
	for _, q := range ref.Quotas {
		if q.ResetsAt != nil {
			refResets[q.Name] = *q.ResetsAt
		}
	}
	agreed := 0
	for _, q := range sample.Quotas {
		refReset, ok := refResets[q.Name]
		if q.ResetsAt == nil || !ok || !refReset.After(sample.CapturedAt) {
			continue
		}
		diff := q.ResetsAt.Sub(refReset)
		if diff < -resetMatchTolerance || diff > resetMatchTolerance {
			return resetsContradict, agreed
		}
		agreed++
	}
	if agreed == 0 {
		return resetsUnknown, 0
	}
	return resetsMatch, agreed
}

// pickSampleAccount decides whose a sample is, given the account the session
// layout names (0 when it names none) and each account's newest API reading.
//
//   - The named account's reading agrees on at least two windows: it is that
//     account's.
//   - Otherwise exactly one account agrees on at least two windows: it is
//     that account's. One window alone can coincide between accounts.
//   - Otherwise the named account's reading agrees on one window: it is that
//     account's.
//   - Otherwise the named account's reading contradicts it, or no account is
//     named: it is dropped.
//   - Otherwise (the named account has no reading to compare): it stays with
//     the named account, as before any reading existed.
func pickSampleAccount(sample *api.AnthropicSnapshot, named int64, refs map[int64]*api.AnthropicSnapshot) (int64, bool) {
	namedVerdict, namedAgreed := resetsUnknown, 0
	var strong []int64
	for id, ref := range refs {
		verdict, agreed := compareResets(sample, ref)
		if id == named {
			namedVerdict, namedAgreed = verdict, agreed
		}
		if verdict == resetsMatch && agreed >= 2 {
			strong = append(strong, id)
		}
	}
	switch {
	case named != 0 && namedVerdict == resetsMatch && namedAgreed >= 2:
		return named, true
	case len(strong) == 1:
		return strong[0], true
	case named != 0 && namedVerdict == resetsMatch:
		return named, true
	case named == 0 || namedVerdict == resetsContradict:
		return 0, false
	default:
		return named, true
	}
}

// AttributeSample returns the account a statusline sample belongs to, given
// the account the session layout names (0 when it names none). It reports
// false when the sample must be dropped (see pickSampleAccount).
func (r *AnthropicAccountRouter) AttributeSample(sample *api.AnthropicSnapshot, named int64) (int64, bool) {
	since := time.Now().UTC().Add(-sampleRefLookback)
	accounts, err := r.store.QueryAnthropicAccounts()
	if err != nil {
		r.logger.Warn("Failed to list Claude accounts to check a statusline sample", "error", err)
		return named, named != 0
	}
	refs := map[int64]*api.AnthropicSnapshot{}
	for _, a := range accounts {
		if a.LastSeenAt.Before(since) {
			continue
		}
		ref, err := r.store.QueryLatestAnthropicAPIForAccount(a.ID, since)
		if err != nil {
			r.logger.Warn("Failed to read a Claude account's API reading", "account", a.ID, "error", err)
			return named, named != 0
		}
		if ref != nil {
			refs[a.ID] = ref
		}
	}
	return pickSampleAccount(sample, named, refs)
}

// olderThanStored reports whether a statusline sample is an idle session's
// old reading: on some window it has the reset time of the account's newest
// stored value but lower usage. Usage within a window only grows, so the lower
// value predates the stored one.
//
// Anthropic does sometimes reset usage early and keep the reset time. Only an
// API reading, which is never held back, records that drop, so the check runs
// only while the account is being polled (an API reading within
// olderThanStoredPollAge): a drop then shows from the next poll on, and an
// account that is not polled (statusline-only, a failing API) is never held
// back.
func olderThanStored(st *store.Store, accountID int64, sample *api.AnthropicSnapshot) bool {
	if ref, err := st.QueryLatestAnthropicAPIForAccount(accountID, time.Now().UTC().Add(-olderThanStoredPollAge)); err != nil || ref == nil {
		return false
	}
	latest, err := st.QueryLatestAnthropicForAccount(accountID)
	if err != nil || latest == nil {
		return false
	}
	stored := map[string]api.AnthropicQuota{}
	for _, q := range latest.Quotas {
		stored[q.Name] = q
	}
	for _, q := range sample.Quotas {
		prev, ok := stored[q.Name]
		if !ok || q.ResetsAt == nil || prev.ResetsAt == nil {
			continue
		}
		diff := q.ResetsAt.Sub(*prev.ResetsAt)
		if diff >= -resetMatchTolerance && diff <= resetMatchTolerance && q.Utilization < prev.Utilization-roundingSlack {
			return true
		}
	}
	return false
}
