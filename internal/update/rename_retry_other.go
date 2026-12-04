//go:build !windows

package update

// defaultIsRetryableRenameError is a no-op off Windows: rename failures there
// are not transient sharing violations, so retrying only delays the error.
func defaultIsRetryableRenameError(error) bool {
	return false
}
