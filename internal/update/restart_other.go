//go:build !darwin

package update

import (
	"errors"
	"log/slog"
	"os/exec"
)

func startDetachedRestart(*exec.Cmd, *slog.Logger) error {
	return errors.New("launchd restart helper is only supported on macOS")
}
