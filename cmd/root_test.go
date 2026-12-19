package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSecretOverridesFileAndFlags(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.env")
	body := strings.Join([]string{
		"# a comment",
		"",
		"FILE_ONLY=from-file",
		"export EXPORTED=exported-value",
		"SHARED=from-file",
		"MULTI=three=four",
		"   SPACED_KEY =spaced",
	}, "\n")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}

	got, err := parseSecretOverrides([]string{"SHARED=from-flag", "EXTRA=1"}, []string{path}, strings.NewReader(""))
	if err != nil {
		t.Fatalf("parseSecretOverrides() error: %v", err)
	}
	want := map[string]string{
		"FILE_ONLY":  "from-file",
		"EXPORTED":   "exported-value",
		"SHARED":     "from-flag",
		"MULTI":      "three=four",
		"SPACED_KEY": "spaced",
		"EXTRA":      "1",
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("override[%s] = %q, want %q", key, got[key], value)
		}
	}
	if len(got) != len(want) {
		t.Errorf("overrides = %v, want %d entries", got, len(want))
	}
}

func TestParseSecretOverridesLaterFileWins(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first.env")
	second := filepath.Join(dir, "second.env")
	if err := os.WriteFile(first, []byte("KEY=first\n"), 0o600); err != nil {
		t.Fatalf("write first env file: %v", err)
	}
	if err := os.WriteFile(second, []byte("KEY=second\n"), 0o600); err != nil {
		t.Fatalf("write second env file: %v", err)
	}

	got, err := parseSecretOverrides(nil, []string{first, second}, strings.NewReader(""))
	if err != nil {
		t.Fatalf("parseSecretOverrides() error: %v", err)
	}
	if got["KEY"] != "second" {
		t.Errorf("override[KEY] = %q, want later file to win", got["KEY"])
	}
}

func TestParseSecretOverridesPreservesValueWhitespace(t *testing.T) {
	body := "TRAILING=value  \nTAB=value\t\nCRLF=crlf-value\r\nLEADING=  padded\n"
	got, err := parseSecretOverrides(nil, []string{"-"}, strings.NewReader(body))
	if err != nil {
		t.Fatalf("parseSecretOverrides() error: %v", err)
	}
	want := map[string]string{
		"TRAILING": "value  ",
		"TAB":      "value\t",
		"CRLF":     "crlf-value",
		"LEADING":  "  padded",
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("override[%s] = %q, want %q", key, got[key], value)
		}
	}
}

func TestParseSecretOverridesReadsStdin(t *testing.T) {
	got, err := parseSecretOverrides(nil, []string{"-"}, strings.NewReader("STDIN_TOKEN=stdin-value\n"))
	if err != nil {
		t.Fatalf("parseSecretOverrides() error: %v", err)
	}
	if got["STDIN_TOKEN"] != "stdin-value" {
		t.Errorf("override[STDIN_TOKEN] = %q, want stdin-value", got["STDIN_TOKEN"])
	}
}

func TestParseSecretOverridesFileErrors(t *testing.T) {
	malformed := filepath.Join(t.TempDir(), "malformed.env")
	if err := os.WriteFile(malformed, []byte("FILE_KEY_OK=1\n=s3cret-value\n"), 0o600); err != nil {
		t.Fatalf("write malformed env file: %v", err)
	}

	cases := []struct {
		name  string
		files []string
		want  string
	}{
		{"missing file", []string{filepath.Join(t.TempDir(), "absent.env")}, "no such file"},
		{"empty path", []string{" "}, "expected a path or '-'"},
		{"malformed line", []string{malformed}, "line 2: expected KEY=VALUE"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseSecretOverrides(nil, tc.files, strings.NewReader(""))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if err != nil && strings.Contains(err.Error(), "s3cret-value") {
				t.Errorf("error leaks the value: %v", err)
			}
		})
	}
}

func TestParseSecretOverridesRejectsStdinEnvFlag(t *testing.T) {
	_, err := parseSecretOverrides([]string{"-"}, nil, strings.NewReader(""))
	if err == nil || !strings.Contains(err.Error(), "--env-file -") {
		t.Fatalf("error = %v, want a pointer to --env-file -", err)
	}
}

func TestEnvFileFlagRegistered(t *testing.T) {
	flag := rootCmd.PersistentFlags().Lookup("env-file")
	if flag == nil {
		t.Fatal("--env-file is not a persistent flag")
	}
	if !strings.Contains(flag.Usage, "stdin") {
		t.Errorf("--env-file usage = %q, want the stdin form documented", flag.Usage)
	}
}
