package sidecar

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// DetachOptions configures SpawnDetached.
type DetachOptions struct {
	// Binary is the executable to run (defaults to os.Executable()).
	Binary string
	// Args are arguments after the binary name (e.g. ["serve"]).
	Args []string
	// LogPath receives stdout and stderr of the detached process.
	LogPath string
}

// SpawnDetached starts a new session-detached process and returns its PID. The
// child is not tied to the plugin or TUI lifecycle.
func SpawnDetached(opts DetachOptions) (int, error) {
	binary := opts.Binary
	if binary == "" {
		exe, err := os.Executable()
		if err != nil {
			return 0, fmt.Errorf("sidecar: resolve executable: %w", err)
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		binary = exe
	}
	if opts.LogPath == "" {
		return 0, fmt.Errorf("sidecar: detached spawn requires a log path")
	}
	if err := os.MkdirAll(filepath.Dir(opts.LogPath), 0o700); err != nil {
		return 0, fmt.Errorf("sidecar: create log dir: %w", err)
	}
	logFile, err := os.OpenFile(opts.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, fmt.Errorf("sidecar: open log: %w", err)
	}
	defer logFile.Close()
	devNull, err := os.OpenFile(os.DevNull, os.O_RDONLY, 0)
	if err != nil {
		return 0, fmt.Errorf("sidecar: open %s: %w", os.DevNull, err)
	}
	defer devNull.Close()

	args := append([]string{binary}, opts.Args...)
	proc, err := os.StartProcess(binary, args, &os.ProcAttr{
		Dir:   "/",
		Env:   os.Environ(),
		Files: []*os.File{devNull, logFile, logFile},
		Sys:   &syscall.SysProcAttr{Setsid: true},
	})
	if err != nil {
		return 0, fmt.Errorf("sidecar: spawn detached: %w", err)
	}
	pid := proc.Pid
	if err := proc.Release(); err != nil {
		return pid, fmt.Errorf("sidecar: release detached process: %w", err)
	}
	return pid, nil
}

// WaitHealthy polls for a healthy bridge discovery record up to timeout.
func WaitHealthy(home string, timeout time.Duration) (pid int, err error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if info, ok := RunningBridge(home); ok {
			return info.PID, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return 0, fmt.Errorf("sidecar: bridge did not become healthy within %s", timeout)
}

// StartDetached spawns `serve --detached`'s child (`serve`) and waits for the
// bridge health check.
func StartDetached(home string, binary string, serveArgs []string, logPath string) (int, error) {
	pid, err := SpawnDetached(DetachOptions{Binary: binary, Args: serveArgs, LogPath: logPath})
	if err != nil {
		return 0, err
	}
	if _, err := WaitHealthy(home, 8*time.Second); err != nil {
		// Best effort cleanup of a child that never became healthy.
		if ProcessAlive(pid) {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
		return 0, err
	}
	return pid, nil
}

// EnsureExecutable is a tiny helper used by commands/tests to check a binary
// path exists before detached spawning.
func EnsureExecutable(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("sidecar: %s is a directory", path)
	}
	if info.Mode()&0o111 == 0 {
		return fmt.Errorf("sidecar: %s is not executable", path)
	}
	return nil
}
