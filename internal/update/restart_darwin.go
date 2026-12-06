package update

import (
	"fmt"
	"log/slog"
	"os/exec"
	"syscall"
)

func startDetachedRestart(cmd *exec.Cmd, logger *slog.Logger) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start launchd restart helper: %w", err)
	}
	go func() {
		if err := cmd.Wait(); err != nil {
			logger.Error("Launchd restart helper exited unsuccessfully", "error", err)
		}
	}()
	return nil
}
