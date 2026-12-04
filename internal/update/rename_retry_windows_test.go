//go:build windows

package update

import (
	"errors"
	"os"
	"syscall"
	"testing"
)

// The transient errors a scanner or indexer causes must be classified as
// retryable, including when wrapped by os.Rename's *os.LinkError.
func TestIsRetryableRenameErrorWindows(t *testing.T) {
	for _, err := range []error{
		errorSharingViolation,
		syscall.ERROR_ACCESS_DENIED,
		&os.LinkError{Op: "rename", Old: "a", New: "b", Err: errorSharingViolation},
	} {
		if !defaultIsRetryableRenameError(err) {
			t.Errorf("defaultIsRetryableRenameError(%v) = false, want true", err)
		}
	}
	if defaultIsRetryableRenameError(errors.New("not a windows sharing error")) {
		t.Error("non-Windows error classified as retryable")
	}
}
