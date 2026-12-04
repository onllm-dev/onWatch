package update

import (
	"log/slog"
	"os"
	"time"
)

// Windows self-updates rename a fresh, executable-shaped file that Defender and
// the search indexer scan on creation. While they hold a handle the rename
// fails with a sharing violation (or access denied), which is transient and
// clears in milliseconds. Retry within a bounded window so a real user's AV
// scanner does not fail an otherwise valid update.
var (
	renameRetryTimeout = 2 * time.Second
	renameRetryInitial = 25 * time.Millisecond
	renameRetryMax     = 250 * time.Millisecond

	renameFile             = os.Rename
	isRetryableRenameError = defaultIsRetryableRenameError
)

// renameWithRetry renames oldPath to newPath, retrying transient Windows
// sharing/access errors until the bounded deadline passes. Non-retryable errors
// and the deadline both return the last error unchanged.
func renameWithRetry(oldPath, newPath string, logger *slog.Logger) error {
	deadline := time.Now().Add(renameRetryTimeout)
	delay := renameRetryInitial
	for attempt := 1; ; attempt++ {
		err := renameFile(oldPath, newPath)
		if err == nil {
			return nil
		}
		if !isRetryableRenameError(err) || !time.Now().Before(deadline) {
			return err
		}
		if logger != nil {
			logger.Warn("Rename blocked, retrying",
				"from", oldPath,
				"to", newPath,
				"attempt", attempt,
				"error", err)
		}
		sleepFn(delay)
		if delay < renameRetryMax {
			delay *= 2
			if delay > renameRetryMax {
				delay = renameRetryMax
			}
		}
	}
}
