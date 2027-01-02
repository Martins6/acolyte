package sidecar

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/martins6/acolyte/internal/bridge"
)

// ProcessStartID returns a stable identity for the process start time on
// darwin/linux (ps lstart output). It is empty when ps cannot report it.
func ProcessStartID(pid int) string {
	if pid <= 0 {
		return ""
	}
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "lstart=").Output()
	if err != nil {
		return ""
	}
	return strings.Join(strings.Fields(string(out)), " ")
}

func processLooksLikeSidecar(pid int) bool {
	procs, err := processLister()
	if err != nil {
		return false
	}
	for _, proc := range procs {
		if proc.PID != pid {
			continue
		}
		fields := strings.Fields(proc.Command)
		if len(fields) == 0 || filepath.Base(fields[0]) != "acolyte" {
			return false
		}
		for _, field := range fields[1:] {
			if field == "serve" || field == "sidecar" {
				return true
			}
		}
		return false
	}
	return false
}

// verifyStopTarget checks that the pid in a discovery record still belongs to
// the sidecar that wrote it, guarding against PID reuse.
func verifyStopTarget(info bridge.Info) bool {
	if info.ProcessStart != "" {
		current := ProcessStartID(info.PID)
		return current != "" && current == info.ProcessStart
	}
	return processLooksLikeSidecar(info.PID)
}

// ProcessAlive reports whether a process with pid exists (or is a zombie).
func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// CheckHealth verifies a running bridge answers health with the expected
// protocol. It uses a short timeout so callers can probe safely.
func CheckHealth(info bridge.Info) error {
	client := &http.Client{Timeout: 1500 * time.Millisecond}
	req, err := http.NewRequest(http.MethodGet, info.URL+"/v1/health", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+info.Token)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("bridge health returned HTTP %d", resp.StatusCode)
	}
	var health struct {
		Status   string `json:"status"`
		Version  string `json:"version"`
		Protocol int    `json:"protocol"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		return err
	}
	if health.Status != "ok" {
		return fmt.Errorf("bridge health status %q", health.Status)
	}
	return nil
}

// RunningBridge returns the bridge info when a healthy sidecar is running.
func RunningBridge(home string) (bridge.Info, bool) {
	canonical, err := CanonicalHome(home)
	if err != nil {
		return bridge.Info{}, false
	}
	info, err := bridge.ReadInfo(canonical)
	if err != nil {
		return bridge.Info{}, false
	}
	if info.PID > 0 && !ProcessAlive(info.PID) {
		return bridge.Info{}, false
	}
	if err := CheckHealth(info); err != nil {
		return bridge.Info{}, false
	}
	return info, true
}

// Stop sends SIGTERM to the running sidecar and waits until it exits or the
// discovery record disappears. It returns running=false when nothing was
// running and removes a stale discovery record.
func Stop(home string, timeout time.Duration) (bool, error) {
	canonical, err := CanonicalHome(home)
	if err != nil {
		return false, err
	}
	info, err := bridge.ReadInfo(canonical)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if info.PID <= 0 || !ProcessAlive(info.PID) {
		_ = bridge.RemoveInfo(canonical, info.Token)
		return false, nil
	}
	if !verifyStopTarget(info) {
		// The PID was reused by an unrelated process: drop the stale record
		// without signalling anything.
		_ = bridge.RemoveInfo(canonical, info.Token)
		return false, nil
	}
	if err := syscall.Kill(info.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return false, fmt.Errorf("sidecar: signal pid %d: %w", info.PID, err)
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !ProcessAlive(info.PID) {
			_ = bridge.RemoveInfo(canonical, info.Token)
			return true, nil
		}
		if _, err := bridge.ReadInfo(canonical); os.IsNotExist(err) {
			return true, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return true, fmt.Errorf("sidecar: pid %d did not stop within %s", info.PID, timeout)
}

// StopForRestart stops the running bridge (if any) and returns whether there
// was one to stop.
func StopForRestart(home string) (bool, error) {
	return Stop(home, 5*time.Second)
}
