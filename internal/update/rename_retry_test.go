package update

import (
	"errors"
	"log/slog"
	"testing"
	"time"
)

// withFastRenameRetry shortens the retry budget so tests do not sleep for the
// production two seconds, and restores the injected funcs afterwards.
func withFastRenameRetry(t *testing.T) {
	t.Helper()
	oldTimeout, oldInitial, oldMax := renameRetryTimeout, renameRetryInitial, renameRetryMax
	oldRename, oldRetryable := renameFile, isRetryableRenameError
	t.Cleanup(func() {
		renameRetryTimeout, renameRetryInitial, renameRetryMax = oldTimeout, oldInitial, oldMax
		renameFile, isRetryableRenameError = oldRename, oldRetryable
	})
	renameRetryTimeout = 200 * time.Millisecond
	renameRetryInitial = time.Millisecond
	renameRetryMax = 5 * time.Millisecond
}

// A rename blocked by a transient sharing violation must be retried, not
// surfaced to the user as a failed update.
func TestRenameWithRetryRetriesTransientError(t *testing.T) {
	withFastRenameRetry(t)
	sharing := errors.New("The process cannot access the file because it is being used by another process")
	calls := 0
	isRetryableRenameError = func(err error) bool { return errors.Is(err, sharing) }
	renameFile = func(string, string) error {
		calls++
		if calls < 3 {
			return sharing
		}
		return nil
	}

	if err := renameWithRetry("old", "new", slog.Default()); err != nil {
		t.Fatalf("renameWithRetry() = %v, want success after retries", err)
	}
	if calls != 3 {
		t.Fatalf("rename attempted %d times, want 3", calls)
	}
}

// A non-retryable error is returned immediately: retrying cannot help and
// would only delay the failure.
func TestRenameWithRetryDoesNotRetryFatalError(t *testing.T) {
	withFastRenameRetry(t)
	fatal := errors.New("permission denied by policy")
	calls := 0
	isRetryableRenameError = func(error) bool { return false }
	renameFile = func(string, string) error {
		calls++
		return fatal
	}

	err := renameWithRetry("old", "new", slog.Default())
	if !errors.Is(err, fatal) {
		t.Fatalf("renameWithRetry() = %v, want %v", err, fatal)
	}
	if calls != 1 {
		t.Fatalf("rename attempted %d times, want 1", calls)
	}
}

// A file held for longer than the budget must fail within the bounded window
// rather than retrying forever.
func TestRenameWithRetryStopsAfterBudget(t *testing.T) {
	withFastRenameRetry(t)
	sharing := errors.New("sharing violation")
	isRetryableRenameError = func(error) bool { return true }
	renameFile = func(string, string) error { return sharing }

	start := time.Now()
	err := renameWithRetry("old", "new", slog.Default())
	elapsed := time.Since(start)

	if !errors.Is(err, sharing) {
		t.Fatalf("renameWithRetry() = %v, want %v", err, sharing)
	}
	if elapsed < renameRetryTimeout {
		t.Fatalf("gave up after %s, before the %s budget", elapsed, renameRetryTimeout)
	}
	if elapsed > renameRetryTimeout+time.Second {
		t.Fatalf("retried for %s, well past the %s budget", elapsed, renameRetryTimeout)
	}
}
