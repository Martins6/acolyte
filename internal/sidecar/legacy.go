package sidecar

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/martins6/acolyte/internal/paths"
)

// LegacyReport describes legacy daemon artifacts that conflict with the new
// sidecar.
type LegacyReport struct {
	Units     []string
	Processes []int
}

// Detected reports whether any legacy unit or process was found.
func (r LegacyReport) Detected() bool {
	return len(r.Units) > 0 || len(r.Processes) > 0
}

// Error returns an actionable error when legacy artifacts are detected.
func (r LegacyReport) Error() error {
	if !r.Detected() {
		return nil
	}
	var parts []string
	if len(r.Units) > 0 {
		parts = append(parts, "legacy service unit: "+strings.Join(r.Units, ", "))
	}
	if len(r.Processes) > 0 {
		pids := make([]string, len(r.Processes))
		for i, pid := range r.Processes {
			pids[i] = strconv.Itoa(pid)
		}
		parts = append(parts, "legacy `acolyte start` process(es): "+strings.Join(pids, ", "))
	}
	return fmt.Errorf("sidecar: refusing to start beside legacy Acolyte daemon (%s). Run `acolyte service upgrade` and stop any legacy `acolyte start` process first", strings.Join(parts, "; "))
}

type legacyProcess struct {
	PID     int
	Command string
	Home    string
}

// processLister is overridable in tests.
var processLister = listProcesses

func listProcesses() ([]legacyProcess, error) {
	args := []string{"-axo", "pid=,command="}
	if runtime.GOOS == "linux" {
		args = []string{"-eo", "pid=,args="}
	}
	out, err := exec.Command("ps", args...).Output()
	if err != nil {
		return nil, err
	}
	var list []legacyProcess
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		command := strings.Join(fields[1:], " ")
		proc := legacyProcess{PID: pid, Command: command}
		if processIsLegacy(command) {
			proc.Home = readProcessHome(pid)
		}
		list = append(list, proc)
	}
	return list, nil
}

// readProcessHome extracts ACOLYTE_HOME from a process environment when the
// OS allows it. An empty result means the daemon uses the default home.
func readProcessHome(pid int) string {
	if runtime.GOOS == "linux" {
		raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
		if err != nil {
			return ""
		}
		for _, entry := range strings.Split(string(raw), "\x00") {
			if strings.HasPrefix(entry, "ACOLYTE_HOME=") {
				return strings.TrimPrefix(entry, "ACOLYTE_HOME=")
			}
		}
		return ""
	}
	out, err := exec.Command("ps", "eww", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	for _, field := range strings.Fields(string(out)) {
		if strings.HasPrefix(field, "ACOLYTE_HOME=") {
			return strings.TrimPrefix(field, "ACOLYTE_HOME=")
		}
	}
	return ""
}

func canonicalOrClean(path string) string {
	if canonical, err := paths.Canonical(path); err == nil {
		return canonical
	}
	if abs, err := filepath.Abs(path); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(path)
}

// unitPaths returns the candidate service unit paths for the platform.
func unitPaths(goos, userHome string) []string {
	switch goos {
	case "darwin":
		return []string{
			filepath.Join(userHome, "Library", "LaunchAgents", "ai.acolyte.daemon.plist"),
			"/Library/LaunchDaemons/ai.acolyte.daemon.plist",
		}
	case "linux":
		return []string{
			filepath.Join(userHome, ".config", "systemd", "user", "acolyte.service"),
			"/etc/systemd/system/acolyte.service",
		}
	}
	return nil
}

func unitIsLegacy(path, goos string, content []byte) bool {
	text := string(content)
	switch goos {
	case "darwin":
		// Legacy plists invoke `acolyte start`; the new unit invokes `acolyte serve`.
		return strings.Contains(text, "<string>start</string>") && !strings.Contains(text, "<string>serve</string>")
	case "linux":
		for _, line := range strings.Split(text, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "ExecStart=") {
				continue
			}
			fields := strings.Fields(line)
			for i, field := range fields {
				field = strings.Trim(field, `"`)
				if field == "start" && (i > 0 && strings.Contains(fields[i-1], "acolyte")) {
					return !strings.Contains(line, " serve")
				}
			}
			if strings.Contains(line, " serve") {
				return false
			}
		}
		return strings.Contains(text, " start") && !strings.Contains(text, " serve")
	}
	return false
}

func processIsLegacy(command string) bool {
	fields := strings.Fields(command)
	if len(fields) < 2 {
		return false
	}
	base := filepath.Base(fields[0])
	if base != "acolyte" {
		return false
	}
	for _, field := range fields[1:] {
		if strings.HasPrefix(field, "-") {
			continue
		}
		return field == "start"
	}
	return false
}

// DetectLegacy scans for legacy units and running `acolyte start` processes.
func DetectLegacy(home, goos, userHome string) LegacyReport {
	if goos == "" {
		goos = runtime.GOOS
	}
	var report LegacyReport
	for _, path := range unitPaths(goos, userHome) {
		content, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		// Scope detection to this ACOLYTE_HOME so isolated homes and test
		// environments do not conflict with another install's unit. A unit
		// that does not name this home cannot be the daemon for it.
		if !strings.Contains(string(content), home) {
			continue
		}
		if unitIsLegacy(path, goos, content) {
			report.Units = append(report.Units, path)
		}
	}
	canonicalHome := canonicalOrClean(home)
	defaultHome := canonicalOrClean(filepath.Join(userHome, ".acolyte"))
	if procs, err := processLister(); err == nil {
		self := os.Getpid()
		for _, proc := range procs {
			if proc.PID == self {
				continue
			}
			if !processIsLegacy(proc.Command) {
				continue
			}
			procHome := defaultHome
			if strings.TrimSpace(proc.Home) != "" {
				procHome = canonicalOrClean(proc.Home)
			}
			if canonicalHome != "" && procHome != canonicalHome {
				continue
			}
			report.Processes = append(report.Processes, proc.PID)
		}
	}
	return report
}
