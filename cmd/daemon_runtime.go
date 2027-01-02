package cmd

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/martins6/acolyte/internal/cron"
	"github.com/martins6/acolyte/internal/daemon"
	"github.com/martins6/acolyte/internal/opencode"
	"github.com/martins6/acolyte/internal/registry"
	"github.com/martins6/acolyte/internal/routine"
	"github.com/martins6/acolyte/internal/storepool"
)

// daemonRuntime owns the long-running agent services shared by `acolyte start`
// and `acolyte serve`: the OpenCode client, registry, store pool, communication
// adapters, and cron scheduler.
type daemonRuntime struct {
	opencode *opencode.Client
	registry *registry.Registry
	pool     *storepool.Pool
	daemon   *daemon.Service
	cron     *cron.Service
}

// startDaemonRuntime starts every daemon component, cleaning up partial state
// on failure.
func startDaemonRuntime(ctx context.Context, overrides map[string]string) (*daemonRuntime, error) {
	log.Println("Ensuring OpenCode service...")
	ensureCtx, ensureCancel := context.WithTimeout(ctx, 2*time.Minute)
	defer ensureCancel()
	opencodeClient, err := opencode.Ensure(ensureCtx)
	if err != nil {
		return nil, fmt.Errorf("opencode service unavailable: %w", err)
	}

	reg, err := registry.OpenDefault()
	if err != nil {
		return nil, fmt.Errorf("open agent registry: %w", err)
	}

	pool := storepool.New()
	daemonSvc, err := daemon.Start(ctx, daemon.Options{
		Registry: reg,
		Stores:   pool,
		OpenCode: opencodeClient,
		Env:      overrides,
	})
	if err != nil {
		pool.CloseAll()
		_ = reg.Close()
		return nil, fmt.Errorf("start communication daemon: %w", err)
	}

	cronSvc, err := cron.Start(ctx, cron.Options{
		Registry: reg,
		Routines: routine.Default(),
		Sink:     daemonSvc,
		OpenCode: opencodeClient,
		Stores:   pool,
		Env:      overrides,
	})
	if err != nil {
		daemonSvc.Stop()
		pool.CloseAll()
		_ = reg.Close()
		return nil, fmt.Errorf("start cron service: %w", err)
	}

	return &daemonRuntime{
		opencode: opencodeClient,
		registry: reg,
		pool:     pool,
		daemon:   daemonSvc,
		cron:     cronSvc,
	}, nil
}

// Close stops components in the documented shutdown order:
// cron -> daemon -> store pool -> registry.
func (r *daemonRuntime) Close() {
	if r == nil {
		return
	}
	if r.cron != nil {
		r.cron.Stop()
	}
	if r.daemon != nil {
		r.daemon.Stop()
	}
	if r.pool != nil {
		r.pool.CloseAll()
	}
	if r.registry != nil {
		_ = r.registry.Close()
	}
}
