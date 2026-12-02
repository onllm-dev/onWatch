//go:build !windows

package api

import (
	"os"
	"syscall"
)

// agySignalProcessGroup is a seam for testing cleanup without live descendants.
var agySignalProcessGroup = syscall.Kill

// killAgyTree terminates the managed agy process and its language-server child.
// agy is launched in a new PTY session (setsid), so it leads its own process
// group; signalling the negative PID terminates the whole tree, even after
// the parent exited and was reaped. We only pass a process this runner started.
func killAgyTree(p *os.Process, _ bool) {
	if p == nil {
		return
	}
	// The PTY created this group with setsid. Getpgid cannot find its
	// already-reaped leader, but language-server children can still remain.
	_ = agySignalProcessGroup(-p.Pid, syscall.SIGKILL)
	_ = p.Kill()
}
