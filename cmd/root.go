package cmd

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

var versionValue = "dev"

// envFlags holds repeatable --env KEY=VALUE overrides for the current
// invocation.
var envFlags []string

// envFileFlags holds repeatable --env-file sources for the current invocation.
// "-" reads KEY=VALUE lines from stdin.
var envFileFlags []string

func SetVersion(v string) {
	versionValue = v
}

var rootCmd = &cobra.Command{
	Use:   "acolyte",
	Short: "Multi-agent orchestrator for OpenCode",
	Long: `Acolyte is a multi-agent orchestrator for OpenCode.

It registers agents, routes channel messages into their OpenCode sessions,
runs scheduled jobs, and provides durable communication delivery.

Secrets resolve in this order (highest first): --env KEY=VALUE / --env-file,
process environment, <workspace>/.env, $ACOLYTE_HOME/.env. Use
` + "`acolyte config <agent> env`" + ` to see where each value comes from.`,
}

func init() {
	rootCmd.PersistentFlags().StringArrayVar(&envFlags, "env", nil,
		"KEY=VALUE secret override for this run (repeatable; wins over process env and .env files)")
	rootCmd.PersistentFlags().StringArrayVar(&envFileFlags, "env-file", nil,
		"read KEY=VALUE secret overrides from a file for this run (repeatable; '-' reads stdin)")
}

// secretOverrides parses the --env and --env-file flags into a map.
func secretOverrides() (map[string]string, error) {
	return parseSecretOverrides(envFlags, envFileFlags, os.Stdin)
}

// parseSecretOverrides merges the key/value pairs from env files and --env
// flags. File sources are read first so that an explicit --env wins over an
// --env-file entry for the same key; later entries win within each source.
func parseSecretOverrides(envArgs, fileArgs []string, stdin io.Reader) (map[string]string, error) {
	overrides := make(map[string]string, len(envArgs))
	for _, path := range fileArgs {
		values, err := readEnvFile(path, stdin)
		if err != nil {
			return nil, err
		}
		for key, value := range values {
			overrides[key] = value
		}
	}
	for _, raw := range envArgs {
		if raw == "-" {
			return nil, errors.New("invalid --env argument: use --env-file - to read KEY=VALUE lines from stdin")
		}
		key, value, ok := strings.Cut(raw, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			// Never echo the argument: a malformed --env may still carry a
			// secret value after the '='.
			return nil, errors.New("invalid --env argument: expected KEY=VALUE with a non-empty key")
		}
		overrides[key] = value
	}
	return overrides, nil
}

// readEnvFile reads KEY=VALUE lines from path, or from stdin when path is "-".
func readEnvFile(path string, stdin io.Reader) (map[string]string, error) {
	if path == "-" {
		return parseEnvStream(stdin, "--env-file -")
	}
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("invalid --env-file argument: expected a path or '-' for stdin")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("--env-file: %w", err)
	}
	defer file.Close()
	return parseEnvStream(file, "--env-file "+path)
}

// parseEnvStream parses KEY=VALUE lines. Blank lines and '#' comments are
// skipped, a leading "export " is dropped, and values are taken literally.
// Errors name the source and line but never echo the line, because the source
// holds secrets.
func parseEnvStream(r io.Reader, label string) (map[string]string, error) {
	values := make(map[string]string)
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for line := 1; scanner.Scan(); line++ {
		// Normalize the line ending, then trim only leading indentation. The
		// value is taken literally, including trailing spaces and tabs.
		entry := strings.TrimLeft(strings.TrimSuffix(scanner.Text(), "\r"), " \t")
		if entry == "" || strings.HasPrefix(entry, "#") {
			continue
		}
		entry = strings.TrimPrefix(entry, "export ")
		key, value, ok := strings.Cut(entry, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return nil, fmt.Errorf("%s: line %d: expected KEY=VALUE with a non-empty key", label, line)
		}
		values[key] = value
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	return values, nil
}

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}
