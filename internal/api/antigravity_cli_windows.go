//go:build windows

package api

import (
	"os"
	"os/exec"
	"strconv"
)

// killAgyTree terminates the managed agy process and its child language server.
// On Windows there is no process-group signal, so taskkill /T terminates the tree.
// Never taskkill an already-reaped PID, which Windows could have reused.
func killAgyTree(p *os.Process, exited bool) {
	if p == nil || exited {
		return
	}
	_ = exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(p.Pid)).Run()
	_ = p.Kill()
}
