//go:build windows

package update

import (
	"errors"
	"syscall"
)

// errorSharingViolation is winerror.h ERROR_SHARING_VIOLATION (32). The Go
// syscall package only names the common errors, so declare this one locally.
const errorSharingViolation syscall.Errno = 32

// defaultIsRetryableRenameError reports the Windows errors a scanner or the
// indexer produces while it briefly holds a handle to a freshly written file.
func defaultIsRetryableRenameError(err error) bool {
	return errors.Is(err, errorSharingViolation) ||
		errors.Is(err, syscall.ERROR_ACCESS_DENIED)
}
