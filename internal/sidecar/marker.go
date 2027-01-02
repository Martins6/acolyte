package sidecar

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/martins6/acolyte/internal/paths"
)

// Marker is written by `acolyte service upgrade` after the service unit has
// been migrated to `acolyte serve`. Plugin auto-start and status use it to
// know the installation was migrated.
type Marker struct {
	Version    string `json:"version"`
	MigratedAt string `json:"migratedAt"`
}

// MarkerPath returns the serve migration marker path for home.
func MarkerPath(home string) string {
	return filepath.Join(home, "run", "serve-mode.json")
}

// WriteMarker atomically writes the serve migration marker with mode 0600.
func WriteMarker(home, version string) error {
	canonical, err := CanonicalHome(home)
	if err != nil {
		return err
	}
	marker := Marker{Version: version, MigratedAt: time.Now().UTC().Format(time.RFC3339)}
	payload, err := json.MarshalIndent(marker, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Join(canonical, "run")
	tmp, err := os.CreateTemp(dir, ".serve-mode-*.json")
	if err != nil {
		return fmt.Errorf("sidecar: create marker: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if _, err := tmp.Write(append(payload, '\n')); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, MarkerPath(canonical)); err != nil {
		cleanup()
		return fmt.Errorf("sidecar: install marker: %w", err)
	}
	return os.Chmod(MarkerPath(canonical), 0o600)
}

// ReadMarker reads the migration marker; ok is false when it is absent.
func ReadMarker(home string) (marker Marker, ok bool, err error) {
	canonical, err := paths.Canonical(home)
	if err != nil {
		return Marker{}, false, err
	}
	raw, err := os.ReadFile(MarkerPath(canonical))
	if err != nil {
		if os.IsNotExist(err) {
			return Marker{}, false, nil
		}
		return Marker{}, false, err
	}
	if err := json.Unmarshal(raw, &marker); err != nil {
		return Marker{}, false, fmt.Errorf("sidecar: decode marker: %w", err)
	}
	return marker, true, nil
}

// HasMarker reports whether the migration marker exists.
func HasMarker(home string) bool {
	_, ok, err := ReadMarker(home)
	return err == nil && ok
}
