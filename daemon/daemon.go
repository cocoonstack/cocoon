// Package daemon is the optional resident supervisor: it adopts the CLI's VMM processes, observes exits, and converges metadata and host networking.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/lock/flock"
	"github.com/cocoonstack/cocoon/meta"
	"github.com/cocoonstack/cocoon/utils"
)

const (
	// DefaultReconcileInterval floors how often a full pass runs; meta events drive faster ones.
	DefaultReconcileInterval = 5 * time.Second

	// DefaultShutdownTimeout bounds how long a stopping daemon waits for the API requests in flight.
	DefaultShutdownTimeout = 60 * time.Second

	// wakeDebounce coalesces event bursts: the json engine's View holds a cross-process namespace lock, so unthrottled passes stall every concurrent CLI invocation.
	wakeDebounce = 200 * time.Millisecond

	lockFileName = "daemon.lock"
)

var errAlreadyRunning = errors.New("another cocoon daemon is already running")

// Supervisor is the backend surface supervision drives.
type Supervisor = hypervisor.Supervisable

// Config carries the daemon's runtime knobs and injected collaborators.
type Config struct {
	Conf              *config.Config
	ReconcileInterval time.Duration
	// GCInterval enables the periodic GC run; zero (the default) leaves GC a CLI verb.
	GCInterval time.Duration
	// APIAddr is the API's unix socket path; empty disables it.
	APIAddr         string
	APISockMode     uint32
	WriteAPI        bool
	ShutdownTimeout time.Duration
}

// Daemon supervises every configured backend from one process.
type Daemon struct {
	conf      Config
	store     meta.Store
	backends  map[string]Supervisor
	order     []Supervisor
	watcher   *procWatcher
	gcRunning atomic.Bool
	state     *cache
}

// New builds a daemon over already-wired backends; store is the shared meta store the CLI also writes.
func New(conf Config, store meta.Store, backends []Supervisor) *Daemon {
	if conf.ReconcileInterval <= 0 {
		conf.ReconcileInterval = DefaultReconcileInterval
	}
	byType := make(map[string]Supervisor, len(backends))
	for _, b := range backends {
		byType[b.Type()] = b
	}
	return &Daemon{
		conf:     conf,
		store:    store,
		backends: byType,
		order:    backends,
		watcher:  newProcWatcher(),
		state:    newCache(),
	}
}

// Run supervises until ctx is canceled; it fails when another instance holds the single-instance lock.
func (d *Daemon) Run(ctx context.Context) error {
	logger := log.WithFunc("daemon.Run")
	unlock, lockErr := d.lockInstance(ctx)
	if lockErr != nil {
		return lockErr
	}
	defer unlock()

	if err := d.watcher.start(ctx); err != nil {
		return fmt.Errorf("start process watcher: %w", err)
	}
	defer d.watcher.close()

	if d.conf.APIAddr != "" {
		stopAPI, apiErr := d.serveAPI(ctx)
		if apiErr != nil {
			return fmt.Errorf("serve api: %w", apiErr)
		}
		defer stopAPI()
	}

	events, release, subErr := d.store.Events(ctx)
	if subErr != nil {
		logger.Warnf(ctx, "meta change events unavailable, reconciling on the ticker only: %v", subErr)
	}
	defer func() {
		if release != nil {
			release()
		}
	}()

	ticker := time.Tick(d.conf.ReconcileInterval)
	gcTick := d.gcTick()

	logger.Infof(ctx, "supervising %d backend(s), reconcile every %s", len(d.order), d.conf.ReconcileInterval)
	stuck := d.reconcile(ctx)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker:
			// A failed first subscribe leaves events nil; the ticker retries it.
			if events == nil {
				if ch, rel, retryErr := d.store.Events(ctx); retryErr == nil {
					events, release = ch, rel
					logger.Info(ctx, "meta change events restored")
				}
			}
			stuck = d.reconcile(ctx)
		case <-events:
			if stuck {
				continue
			}
			if !d.settle(ctx) {
				return nil
			}
			drain(events)
			stuck = d.reconcile(ctx)
		case ev := <-d.watcher.exits:
			if ran, s := d.handleExit(ctx, ev); ran {
				stuck = s
				// The convergence just written wakes this daemon's own subscription; its pass already ran.
				drain(events)
			}
		case <-gcTick:
			d.runGC(ctx)
		}
	}
}

func (d *Daemon) lockInstance(ctx context.Context) (func(), error) {
	path := LockPath(d.conf.Conf.RootDir)
	if err := utils.EnsureDirs(filepath.Dir(path)); err != nil {
		return nil, err
	}
	l := flock.New(path)
	ok, err := l.TryLock(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire daemon lock: %w", err)
	}
	if !ok {
		return nil, errAlreadyRunning
	}
	return func() { _ = l.Unlock(ctx) }, nil
}

// settle waits out the debounce window; false means the daemon is shutting down.
func (d *Daemon) settle(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(wakeDebounce):
		return true
	}
}

// gcTick returns the periodic-GC channel; with GC off (the default) the nil channel keeps the select arm inert.
func (d *Daemon) gcTick() <-chan time.Time {
	if d.conf.GCInterval <= 0 {
		return nil
	}
	return time.Tick(d.conf.GCInterval)
}

// runGC starts a collection off the supervision loop, unless one is still in flight.
func (d *Daemon) runGC(ctx context.Context) {
	logger := log.WithFunc("daemon.runGC")
	if !d.gcRunning.CompareAndSwap(false, true) {
		logger.Warn(ctx, "skip gc: previous run still active")
		return
	}
	go func() {
		defer d.gcRunning.Store(false)
		if err := api.RunGC(ctx, d.conf.Conf); err != nil {
			logger.Error(ctx, err, "gc run")
		}
	}()
}

// LockPath is the single-instance lock a running daemon holds.
func LockPath(rootDir string) string {
	return filepath.Join(rootDir, "locks", lockFileName)
}

func drain(ch <-chan struct{}) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}
