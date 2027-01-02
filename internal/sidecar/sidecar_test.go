package sidecar

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/martins6/acolyte/internal/bridge"
)

func TestAcquireLockExclusive(t *testing.T) {
	home := t.TempDir()
	lock, err := AcquireLock(home)
	if err != nil {
		t.Fatalf("AcquireLock: %v", err)
	}
	runInfo, err := os.Stat(filepath.Join(home, "run"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := runInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("run dir perm = %o, want 700", perm)
	}
	lockInfo, err := os.Stat(LockPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if perm := lockInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("lock file perm = %o, want 600", perm)
	}

	if _, err := AcquireLock(home); !errors.Is(err, ErrDaemonRunning) {
		t.Fatalf("second AcquireLock = %v, want ErrDaemonRunning", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	lock2, err := AcquireLock(home)
	if err != nil {
		t.Fatalf("AcquireLock after release: %v", err)
	}
	_ = lock2.Release()
}

func TestLockKeyedByHome(t *testing.T) {
	homeA := t.TempDir()
	homeB := t.TempDir()
	lockA, err := AcquireLock(homeA)
	if err != nil {
		t.Fatal(err)
	}
	defer lockA.Release()
	lockB, err := AcquireLock(homeB)
	if err != nil {
		t.Fatalf("different homes must not conflict: %v", err)
	}
	_ = lockB.Release()
}

func TestMarkerWriteRead(t *testing.T) {
	home := t.TempDir()
	if HasMarker(home) {
		t.Fatal("marker exists before write")
	}
	if err := WriteMarker(home, "v1.2.3"); err != nil {
		t.Fatalf("WriteMarker: %v", err)
	}
	if !HasMarker(home) {
		t.Fatal("marker missing after write")
	}
	info, err := os.Stat(MarkerPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("marker perm = %o, want 600", perm)
	}
	marker, ok, err := ReadMarker(home)
	if err != nil || !ok {
		t.Fatalf("ReadMarker = %+v %v %v", marker, ok, err)
	}
	if marker.Version != "v1.2.3" || marker.MigratedAt == "" {
		t.Fatalf("unexpected marker: %+v", marker)
	}
}

func TestDetectLegacyUnitsAndProcesses(t *testing.T) {
	home := t.TempDir()
	userHome := t.TempDir()
	launchDir := filepath.Join(userHome, "Library", "LaunchAgents")
	if err := os.MkdirAll(launchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	plist := filepath.Join(launchDir, "ai.acolyte.daemon.plist")
	legacyPlist := `<?xml version="1.0"?><plist><dict><key>ProgramArguments</key><array><string>/usr/local/bin/acolyte</string><string>start</string></array><key>WorkingDirectory</key><string>` + home + `</string></dict></plist>`
	if err := os.WriteFile(plist, []byte(legacyPlist), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := processLister
	defer func() { processLister = orig }()
	processLister = func() ([]legacyProcess, error) {
		return []legacyProcess{
			{PID: 1234, Command: "/usr/local/bin/acolyte start --log-file /tmp/x", Home: home},
			{PID: 2345, Command: "/usr/local/bin/acolyte serve", Home: home},
			{PID: 3456, Command: "/usr/bin/vim acolyte.go"},
			{PID: 4567, Command: "/usr/local/bin/acolyte start", Home: filepath.Join(t.TempDir(), "other-home")},
		}, nil
	}

	report := DetectLegacy(home, "darwin", userHome)
	if len(report.Units) != 1 || report.Units[0] != plist {
		t.Fatalf("units = %v, want [%s]", report.Units, plist)
	}
	if len(report.Processes) != 1 || report.Processes[0] != 1234 {
		t.Fatalf("processes = %v, want [1234]", report.Processes)
	}
	if !report.Detected() {
		t.Fatal("report not detected")
	}
	err := report.Error()
	if err == nil || !strings.Contains(err.Error(), "service upgrade") || !strings.Contains(err.Error(), "1234") {
		t.Fatalf("report error = %v", err)
	}

	// A migrated plist (serve) is not legacy.
	migrated := strings.ReplaceAll(legacyPlist, "<string>start</string>", "<string>serve</string>")
	if err := os.WriteFile(plist, []byte(migrated), 0o644); err != nil {
		t.Fatal(err)
	}
	processLister = func() ([]legacyProcess, error) { return nil, nil }
	report = DetectLegacy(home, "darwin", userHome)
	if report.Detected() {
		t.Fatalf("migrated unit reported as legacy: %+v", report)
	}
}

func TestDetectLegacySystemdUnit(t *testing.T) {
	home := t.TempDir()
	userHome := t.TempDir()
	unitDir := filepath.Join(userHome, ".config", "systemd", "user")
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	unit := filepath.Join(unitDir, "acolyte.service")
	legacy := "[Service]\nEnvironment=\"ACOLYTE_HOME=" + home + "\"\nExecStart=\"/usr/local/bin/acolyte\" \"start\"\nRestart=always\n"
	if err := os.WriteFile(unit, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := processLister
	defer func() { processLister = orig }()
	processLister = func() ([]legacyProcess, error) { return nil, nil }

	report := DetectLegacy(home, "linux", userHome)
	if len(report.Units) != 1 || report.Units[0] != unit {
		t.Fatalf("units = %v, want [%s]", report.Units, unit)
	}
	migrated := strings.ReplaceAll(legacy, `"start"`, `"serve"`)
	if err := os.WriteFile(unit, []byte(migrated), 0o644); err != nil {
		t.Fatal(err)
	}
	if report := DetectLegacy(home, "linux", userHome); report.Detected() {
		t.Fatalf("migrated systemd unit reported legacy: %+v", report)
	}
}

func TestProcessIsLegacy(t *testing.T) {
	cases := map[string]bool{
		"/usr/local/bin/acolyte start":          true,
		"acolyte start --log-file /tmp/x":       true,
		"/usr/local/bin/acolyte serve":          false,
		"acolyte --env FOO=bar start":           false, // flags before subcommand are not how the CLI is invoked
		"/usr/local/bin/vim acolyte start":      false,
		"/usr/bin/sleep 60":                     false,
		"/opt/homebrew/bin/acolyte-board start": false,
		"":                                      false,
	}
	for command, want := range cases {
		if got := processIsLegacy(command); got != want {
			t.Errorf("processIsLegacy(%q) = %v, want %v", command, got, want)
		}
	}
}

func TestRunningBridgeHealth(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok","version":"v1","protocol":1}`))
	}))
	defer server.Close()
	home := t.TempDir()
	info := bridge.NewInfo(server.URL, "tok", "v1", 1, "/ws")
	info.PID = os.Getpid()
	if _, err := bridge.WriteInfo(home, info); err != nil {
		t.Fatal(err)
	}
	if got, ok := RunningBridge(home); !ok || got.PID != os.Getpid() {
		t.Fatalf("RunningBridge = %+v, %v", got, ok)
	}
	// Unauthorized token makes the bridge unhealthy.
	if _, err := bridge.WriteInfo(home, bridge.Info{URL: server.URL, Token: "bad", PID: os.Getpid(), Version: "v1", Protocol: 1}); err != nil {
		t.Fatal(err)
	}
	if _, ok := RunningBridge(home); ok {
		t.Fatal("bridge with wrong token reported healthy")
	}
}

func TestStopSignalsProcessAndRemovesInfo(t *testing.T) {
	home := t.TempDir()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	info := bridge.NewInfo("http://127.0.0.1:1", "tok", "v1", 1, "/ws")
	info.PID = cmd.Process.Pid
	info.ProcessStart = ProcessStartID(info.PID)
	if _, err := bridge.WriteInfo(home, info); err != nil {
		t.Fatal(err)
	}
	stopped, err := Stop(home, 3*time.Second)
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !stopped {
		t.Fatal("Stop reported nothing running")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("sleep process was not terminated")
	}
	if _, err := bridge.ReadInfo(home); !os.IsNotExist(err) {
		t.Fatalf("bridge info still present after stop: %v", err)
	}
}

func TestStopRejectsReusedPID(t *testing.T) {
	home := t.TempDir()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer func() {
		_ = cmd.Process.Kill()
		<-done
	}()
	info := bridge.NewInfo("http://127.0.0.1:1", "tok", "v1", 1, "/ws")
	info.PID = cmd.Process.Pid
	info.ProcessStart = "a different start time"
	if _, err := bridge.WriteInfo(home, info); err != nil {
		t.Fatal(err)
	}
	stopped, err := Stop(home, time.Second)
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if stopped {
		t.Fatal("Stop reported stopping a mismatched process")
	}
	select {
	case <-done:
		t.Fatal("unrelated process was killed")
	case <-time.After(150 * time.Millisecond):
	}
	if _, err := bridge.ReadInfo(home); !os.IsNotExist(err) {
		t.Fatalf("stale info not removed: %v", err)
	}
}

func TestLegacyProcessOtherHomeIgnored(t *testing.T) {
	home := t.TempDir()
	userHome := t.TempDir()
	orig := processLister
	defer func() { processLister = orig }()
	processLister = func() ([]legacyProcess, error) {
		return []legacyProcess{
			{PID: 100, Command: "/usr/local/bin/acolyte start"},
			{PID: 200, Command: "/usr/local/bin/acolyte start", Home: home},
		}, nil
	}
	report := DetectLegacy(home, "darwin", userHome)
	// PID 100 has no home => default userHome/.acolyte, which differs from home.
	if len(report.Processes) != 1 || report.Processes[0] != 200 {
		t.Fatalf("processes = %v, want [200]", report.Processes)
	}
	// With the default home, PID 100 matches.
	defaultHome := filepath.Join(userHome, ".acolyte")
	if err := os.MkdirAll(defaultHome, 0o700); err != nil {
		t.Fatal(err)
	}
	report = DetectLegacy(defaultHome, "darwin", userHome)
	if len(report.Processes) != 1 || report.Processes[0] != 100 {
		t.Fatalf("default-home processes = %v, want [100]", report.Processes)
	}
}

func TestStopCleansStaleInfo(t *testing.T) {
	home := t.TempDir()
	info := bridge.NewInfo("http://127.0.0.1:1", "tok", "v1", 1, "/ws")
	info.PID = 99999999
	if _, err := bridge.WriteInfo(home, info); err != nil {
		t.Fatal(err)
	}
	stopped, err := Stop(home, time.Second)
	if err != nil {
		t.Fatalf("Stop stale: %v", err)
	}
	if stopped {
		t.Fatal("stale info reported running")
	}
	if _, err := bridge.ReadInfo(home); !os.IsNotExist(err) {
		t.Fatalf("stale info not removed: %v", err)
	}
	stopped, err = Stop(home, time.Second)
	if err != nil || stopped {
		t.Fatalf("Stop when absent = %v, %v", stopped, err)
	}
}

func TestEnsureExecutable(t *testing.T) {
	if err := EnsureExecutable("/definitely/not/here"); err == nil {
		t.Fatal("missing file accepted")
	}
	if err := EnsureExecutable(t.TempDir()); err == nil {
		t.Fatal("directory accepted")
	}
}
