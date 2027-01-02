package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Info is the bridge discovery record written under $ACOLYTE_HOME/run/.
// The token is a per-start bearer credential and must never be logged.
type Info struct {
	URL          string `json:"url"`
	Token        string `json:"token"`
	PID          int    `json:"pid"`
	Version      string `json:"version"`
	Protocol     int    `json:"protocol"`
	Workspace    string `json:"workspace,omitempty"`
	StartedAt    string `json:"startedAt,omitempty"`
	ProcessStart string `json:"processStart,omitempty"`
}

// RunDir returns the sidecar run directory for a canonical ACOLYTE_HOME.
func RunDir(home string) string {
	return filepath.Join(home, "run")
}

// InfoPath returns the bridge discovery file path.
func InfoPath(home string) string {
	return filepath.Join(RunDir(home), "bridge.json")
}

// NewInfo builds an Info with creation timestamp and current pid.
func NewInfo(url, token, version string, protocol int, workspace string) Info {
	return Info{
		URL:       url,
		Token:     token,
		PID:       os.Getpid(),
		Version:   version,
		Protocol:  protocol,
		Workspace: workspace,
		StartedAt: time.Now().UTC().Format(time.RFC3339),
	}
}

// WriteInfo creates the run directory (0700) and atomically writes the bridge
// discovery file (0600).
func WriteInfo(home string, info Info) (string, error) {
	if info.URL == "" || info.Token == "" {
		return "", errors.New("bridge: info requires url and token")
	}
	dir := RunDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("bridge: create run dir: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("bridge: secure run dir: %w", err)
	}
	payload, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".bridge-*.json")
	if err != nil {
		return "", fmt.Errorf("bridge: create temp info: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return "", fmt.Errorf("bridge: secure temp info: %w", err)
	}
	if _, err := tmp.Write(append(payload, '\n')); err != nil {
		_ = tmp.Close()
		cleanup()
		return "", fmt.Errorf("bridge: write temp info: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return "", fmt.Errorf("bridge: close temp info: %w", err)
	}
	path := InfoPath(home)
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return "", fmt.Errorf("bridge: install info: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", fmt.Errorf("bridge: secure info: %w", err)
	}
	return path, nil
}

// ReadInfo reads and validates the bridge discovery file.
func ReadInfo(home string) (Info, error) {
	raw, err := os.ReadFile(InfoPath(home))
	if err != nil {
		return Info{}, err
	}
	var info Info
	if err := json.Unmarshal(raw, &info); err != nil {
		return Info{}, fmt.Errorf("bridge: decode info: %w", err)
	}
	if info.URL == "" || info.Token == "" {
		return Info{}, errors.New("bridge: info missing url or token")
	}
	return info, nil
}

// RemoveInfo removes the discovery file only when it still belongs to token,
// so a late-exiting process cannot delete a newer sidecar's record.
func RemoveInfo(home, token string) error {
	info, err := ReadInfo(home)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.Token != token {
		return nil
	}
	if err := os.Remove(InfoPath(home)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
