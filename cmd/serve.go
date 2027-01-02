package cmd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/martins6/acolyte/internal/board"
	"github.com/martins6/acolyte/internal/bridge"
	"github.com/martins6/acolyte/internal/delivery"
	"github.com/martins6/acolyte/internal/logging"
	"github.com/martins6/acolyte/internal/paths"
	"github.com/martins6/acolyte/internal/plugin"
	"github.com/martins6/acolyte/internal/presence"
	"github.com/martins6/acolyte/internal/sidecar"
	"github.com/martins6/acolyte/internal/userreply"
	"github.com/spf13/cobra"
)

var (
	serveWorkspace string
	serveDetached  bool
	serveLogFile   string
)

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Run the Acolyte sidecar bridge daemon in the foreground",
	Long: `Run the Acolyte sidecar daemon in the foreground.

This is the supervised entrypoint used by launchd/systemd units. It acquires
the per-ACOLYTE_HOME singleton lock, refuses to start beside a legacy Acolyte
daemon, serves the authenticated loopback plugin bridge, and exits cleanly on
SIGINT/SIGTERM.

With --detached the command starts the same daemon detached (new session),
redirecting logs under $ACOLYTE_HOME/logs/sidecar.log, and returns once the
bridge is healthy. Detached startup is opt-in (used by plugin auto-start and
service upgrade).`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runServe(cmd.OutOrStdout(), serveWorkspace, serveDetached, serveLogFile)
	},
}

func init() {
	serveCmd.Flags().StringVar(&serveWorkspace, "workspace-folder", "",
		"Agent workspace folder reported by the bridge (default: $ACOLYTE_WORKSPACE_PATH or cwd)")
	serveCmd.Flags().BoolVar(&serveDetached, "detached", false,
		"Start the sidecar in a detached session and return once healthy")
	serveCmd.Flags().StringVar(&serveLogFile, "log-file", "",
		"Write logs to this file (detached default: $ACOLYTE_HOME/logs/sidecar.log)")
	rootCmd.AddCommand(serveCmd)
}

func newBridgeToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("serve: generate bridge token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func runServe(out io.Writer, workspaceFlag string, detached bool, logFile string) error {
	workspace, err := paths.ResolveWorkspace(workspaceFlag)
	if err != nil {
		return err
	}
	home, err := paths.Home()
	if err != nil {
		return err
	}
	canonical, err := sidecar.CanonicalHome(home)
	if err != nil {
		return err
	}

	if detached {
		return runServeDetached(out, canonical, workspace, logFile)
	}

	lock, err := sidecar.AcquireLock(canonical)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()

	userHome, _ := os.UserHomeDir()
	if report := sidecar.DetectLegacy(canonical, runtime.GOOS, userHome); report.Detected() {
		return report.Error()
	}

	if serveLogFile != "" {
		logPath, err := paths.Abs(serveLogFile)
		if err != nil {
			return fmt.Errorf("resolve --log-file: %w", err)
		}
		writer, err := logging.Open(logPath, logging.DefaultMaxSize, logging.DefaultBackups)
		if err != nil {
			return err
		}
		defer writer.Close()
		log.SetOutput(writer)
	}

	overrides, err := secretOverrides()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	daemonRuntime, err := startDaemonRuntime(ctx, overrides)
	if err != nil {
		return err
	}
	defer daemonRuntime.Close()
	go checkForUpdatesAsync(ctx, daemonRuntime.daemon)

	token, err := newBridgeToken()
	if err != nil {
		return err
	}
	registry := plugin.NewRegistry(plugin.Options{
		Version:   versionValue,
		Workspace: workspace,
	})
	deliveryPath, err := paths.DeliveryDB()
	if err != nil {
		return err
	}
	deliveryStore, err := delivery.Open(deliveryPath)
	if err != nil {
		return fmt.Errorf("serve: open delivery store: %w", err)
	}
	defer deliveryStore.Close()
	go func() {
		prune := func() {
			if _, err := deliveryStore.PruneBefore(time.Now().UTC().Add(-30 * 24 * time.Hour)); err != nil {
				log.Printf("serve: prune deliveries: %v", err)
			}
		}
		prune()
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				prune()
			}
		}
	}()
	presencePath, err := paths.PresenceDB()
	if err != nil {
		return err
	}
	presenceStore, err := presence.Open(presencePath, presence.DefaultTTL)
	if err != nil {
		return fmt.Errorf("serve: open presence store: %w", err)
	}
	defer presenceStore.Close()
	boardStore, err := board.OpenDefault()
	if err != nil {
		return fmt.Errorf("serve: open board store: %w", err)
	}
	defer boardStore.Close()
	if err := registerAcolyteTools(registry, daemonRuntime, deliveryStore, boardStore); err != nil {
		return fmt.Errorf("serve: register tools: %w", err)
	}
	if err := registry.RegisterSkill(plugin.SkillDescriptor{
		ID:          "acolyte-setup",
		Name:        "Acolyte setup",
		Description: "Guided setup for persona, Telegram, board/handoff and verification",
		Content:     setupSkillContent,
	}); err != nil {
		return fmt.Errorf("serve: register setup skill: %w", err)
	}
	replySvc := &userreply.Service{
		Deliveries: deliveryStore,
		Registry:   daemonRuntime.registry,
		Stores:     daemonRuntime.pool,
		OpenCode:   daemonRuntime.opencode,
	}
	srv, err := bridge.NewServer(bridge.ServerConfig{
		Registry:   registry,
		Token:      token,
		Version:    versionValue,
		Workspace:  workspace,
		Deliveries: deliveryStore,
		Presence:   presenceStore,
		Reply:      replySvc,
	})
	if err != nil {
		return err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("serve: listen loopback: %w", err)
	}
	url := "http://" + ln.Addr().String()
	info := bridge.NewInfo(url, token, versionValue, plugin.BridgeProtocolVersion, workspace)
	info.ProcessStart = sidecar.ProcessStartID(info.PID)
	if _, err := bridge.WriteInfo(canonical, info); err != nil {
		_ = ln.Close()
		return err
	}
	defer func() { _ = bridge.RemoveInfo(canonical, token) }()

	httpSrv := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 5 * time.Second}
	defer func() { _ = httpSrv.Close() }()

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- httpSrv.Serve(ln)
	}()
	fmt.Fprintf(out, "acolyte sidecar listening on %s (workspace %s, pid %d)\n", url, workspace, os.Getpid())

	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve: %w", err)
		}
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			_ = httpSrv.Close()
		}
	}
	return nil
}

func runServeDetached(out io.Writer, canonicalHome, workspace, logFile string) error {
	if info, ok := sidecar.RunningBridge(canonicalHome); ok {
		fmt.Fprintf(out, "acolyte sidecar already running (pid %d, %s)\n", info.PID, info.URL)
		return nil
	}
	userHome, _ := os.UserHomeDir()
	if report := sidecar.DetectLegacy(canonicalHome, runtime.GOOS, userHome); report.Detected() {
		return report.Error()
	}
	// A held lock without a healthy bridge means another process is starting
	// or stuck; do not spawn a duplicate.
	lock, err := sidecar.AcquireLock(canonicalHome)
	if err != nil {
		if errors.Is(err, sidecar.ErrDaemonRunning) {
			return fmt.Errorf("serve: daemon lock is held but the bridge is not healthy; run `acolyte stop` or inspect $ACOLYTE_HOME/logs/sidecar.log")
		}
		return err
	}
	_ = lock.Release()

	if logFile == "" {
		logFile = filepath.Join(canonicalHome, "logs", "sidecar.log")
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("serve: resolve executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	pid, err := sidecar.StartDetached(canonicalHome, exe, []string{"serve", "--workspace-folder", workspace}, logFile)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "acolyte sidecar started (pid %d, log %s)\n", pid, logFile)
	return nil
}
