package json

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/lock/flock"
	"github.com/cocoonstack/cocoon/meta"
	"github.com/cocoonstack/cocoon/utils"
)

const prevSuffix = ".prev"

// testCrashStep aborts a commit right after the named write step when set.
var testCrashStep func(step string) error

// Namespace declares one namespace's file, lock and format.
type Namespace struct {
	Name     string
	FilePath string
	LockPath string
	Codec    Codec
}

type nsState struct {
	def    Namespace
	locker *flock.Lock
}

type loaded struct {
	model *Model
	codec Codec
	// recovered means main was undecodable and .prev was served; commit must not rotate, or it would destroy the only good generation.
	recovered bool
}

var _ meta.Store = (*Store)(nil)

// Store is the json engine: one flocked file per namespace, legacy write order (rotate .prev under lock, atomic rename, post-release fsyncs).
type Store struct {
	nss map[string]*nsState

	mu     sync.Mutex
	events *notifier
}

// Open validates the namespace set and returns a Store; it touches no files.
func Open(namespaces ...Namespace) (*Store, error) {
	s := &Store{nss: map[string]*nsState{}}
	for _, def := range namespaces {
		if def.Name == "" || def.FilePath == "" || def.LockPath == "" || def.Codec == nil {
			return nil, fmt.Errorf("namespace %q: incomplete definition", def.Name)
		}
		if _, ok := s.nss[def.Name]; ok {
			return nil, fmt.Errorf("namespace %q declared twice", def.Name)
		}
		s.nss[def.Name] = &nsState{def: def, locker: flock.New(def.LockPath)}
	}
	return s, nil
}

func (s *Store) View(ctx context.Context, nss []string, fn meta.ViewFunc) error {
	states, err := s.resolve(nss)
	if err != nil {
		return err
	}
	return s.withLocked(ctx, states, func() error {
		models, err := s.loadAll(ctx, states)
		if err != nil {
			return err
		}
		return fn(&txReader{models: models})
	})
}

func (s *Store) Update(ctx context.Context, sc meta.Scope, mode meta.CommitMode, fn meta.UpdateFunc) error {
	if sc.Write == "" {
		return fmt.Errorf("update requires a write namespace: %w", meta.ErrScope)
	}
	states, err := s.resolve(append([]string{sc.Write}, sc.Read...))
	if err != nil {
		return err
	}
	target := s.nss[sc.Write]
	committed := false
	if err := s.withLocked(ctx, states, func() error {
		models, err := s.loadAll(ctx, states)
		if err != nil {
			return err
		}
		w := &txWriter{
			models: models,
			write:  sc.Write,
			mode:   mode,
		}
		if err := fn(w); err != nil {
			return err
		}
		// A clean transaction commits nothing; a recovered generation still commits, which is the read-repair of a torn main.
		if !models[sc.Write].model.Dirty() && !models[sc.Write].recovered {
			return nil
		}
		if err := commitLocked(target, models[sc.Write]); err != nil {
			return err
		}
		committed = true
		return nil
	}); err != nil {
		return err
	}
	if !committed {
		return nil
	}
	return syncCommitted(target, mode)
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.events != nil {
		s.events.b.Stop()
		s.events = nil
	}
	return nil
}

func (s *Store) resolve(nss []string) ([]*nsState, error) {
	sorted := slices.Compact(slices.Sorted(slices.Values(nss)))
	states := make([]*nsState, 0, len(sorted))
	for _, name := range sorted {
		st, ok := s.nss[name]
		if !ok {
			return nil, fmt.Errorf("namespace %q: %w", name, meta.ErrScope)
		}
		states = append(states, st)
	}
	return states, nil
}

// withLocked holds every namespace flock in sorted order; unlock errors log only, since joining them would make callers roll back an already-durable commit.
func (s *Store) withLocked(ctx context.Context, states []*nsState, fn func() error) error {
	logger := log.WithFunc("meta.json.withLocked")
	held := 0
	defer func() {
		for _, st := range slices.Backward(states[:held]) {
			if err := st.locker.Unlock(ctx); err != nil {
				logger.Errorf(ctx, err, "unlock %s", st.def.Name)
			}
		}
	}()
	for _, st := range states {
		if err := st.locker.Lock(ctx); err != nil {
			return fmt.Errorf("lock %s: %w", st.def.Name, err)
		}
		held++
	}
	return fn()
}

func (s *Store) loadAll(ctx context.Context, states []*nsState) (map[string]*loaded, error) {
	models := make(map[string]*loaded, len(states))
	for _, st := range states {
		l, err := loadNamespace(ctx, st.def)
		if err != nil {
			return nil, err
		}
		l.codec = st.def.Codec
		models[st.def.Name] = l
	}
	return models, nil
}

var _ meta.Reader = (*txReader)(nil)

type txReader struct {
	models map[string]*loaded
}

func (r *txReader) GetRaw(_ context.Context, ns, table, id string) (jsontext.Value, bool, error) {
	m, err := r.lookup(ns, table)
	if err != nil {
		return nil, false, err
	}
	raw, ok := m.Get(table, id)
	// Aliasing model bytes would let a caller mutate committed state without PutRaw's scope/durability checks.
	return slices.Clone(raw), ok, nil
}

func (r *txReader) ScanRaw(_ context.Context, ns, table string, fn meta.RawScanFunc) error {
	m, err := r.lookup(ns, table)
	if err != nil {
		return err
	}
	return m.Scan(table, func(id string, raw jsontext.Value) error {
		return fn(id, slices.Clone(raw))
	})
}

func (r *txReader) lookup(ns, table string) (*Model, error) {
	l, ok := r.models[ns]
	if !ok {
		return nil, fmt.Errorf("read %s: %w", ns, meta.ErrScope)
	}
	if !l.codec.Declares(table) {
		return nil, fmt.Errorf("table %s/%s not declared: %w", ns, table, meta.ErrScope)
	}
	return l.model, nil
}

var _ meta.Writer = (*txWriter)(nil)

type txWriter struct {
	txReader
	write string
	mode  meta.CommitMode
}

func (w *txWriter) PutRaw(_ context.Context, ns, table, id string, raw jsontext.Value, relaxedOK bool) error {
	m, err := w.writable(ns, table, relaxedOK)
	if err != nil {
		return err
	}
	m.Put(table, id, slices.Clone(raw))
	return nil
}

func (w *txWriter) DeleteRaw(_ context.Context, ns, table, id string, relaxedOK bool) error {
	m, err := w.writable(ns, table, relaxedOK)
	if err != nil {
		return err
	}
	m.Delete(table, id)
	return nil
}

func (w *txWriter) writable(ns, table string, relaxedOK bool) (*Model, error) {
	if err := meta.CheckWriteScope(ns, w.write, w.mode, relaxedOK); err != nil {
		return nil, err
	}
	return w.lookup(ns, table)
}

// coded pairs an engine error with its taxonomy sentinel without changing the message text.
type coded struct {
	err  error
	mark error
}

func (c *coded) Error() string   { return c.err.Error() }
func (c *coded) Unwrap() []error { return []error{c.err, c.mark} }

// loadNamespace treats a missing file as empty, falls back to .prev when main does not decode, and fails closed on read errors.
func loadNamespace(ctx context.Context, def Namespace) (*loaded, error) {
	raw, err := os.ReadFile(def.FilePath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return &loaded{model: NewModel()}, nil
	case err != nil:
		return nil, fmt.Errorf("read %s: %w", def.FilePath, code(err, meta.ErrIO))
	}
	m, decodeErr := def.Codec.Decode(raw)
	if decodeErr == nil {
		m.markClean()
		return &loaded{model: m}, nil
	}
	prevRaw, prevErr := os.ReadFile(def.FilePath + prevSuffix)
	if prevErr != nil {
		return nil, code(errors.Join(fmt.Errorf("decode %s: %w", def.FilePath, decodeErr), prevErr), meta.ErrCorrupt)
	}
	prev, prevDecodeErr := def.Codec.Decode(prevRaw)
	if prevDecodeErr != nil {
		return nil, code(errors.Join(fmt.Errorf("decode %s: %w", def.FilePath, decodeErr), prevDecodeErr), meta.ErrCorrupt)
	}
	logger := log.WithFunc("meta.json.loadNamespace")
	logger.Warnf(ctx, "%s undecodable (%v); recovered the previous generation", def.FilePath, decodeErr)
	prev.markClean()
	return &loaded{model: prev, recovered: true}, nil
}

// commitLocked rotates .prev via link+rename (one exists at every instant) after syncing main, which the writer before this one syncs only after it drops the flock, then renames the fresh bytes in.
func commitLocked(st *nsState, l *loaded) error {
	data, err := st.def.Codec.Encode(l.model)
	if err != nil {
		return err
	}
	path := st.def.FilePath
	if !l.recovered {
		if err := rotatePrev(path); err != nil {
			return err
		}
	}
	if err := utils.AtomicWriteFile(path, data, 0o644, utils.NoSync); err != nil {
		return code(err, meta.ErrIO)
	}
	return crash("main-renamed")
}

func rotatePrev(path string) error {
	if err := utils.SyncFile(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return code(err, meta.ErrIO)
	}
	if err := crash("main-presynced"); err != nil {
		return err
	}
	tmp := path + prevSuffix + ".tmp"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return code(err, meta.ErrIO)
	}
	switch err := os.Link(path, tmp); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return code(err, meta.ErrIO)
	default:
		if err := crash("prev-linked"); err != nil {
			return err
		}
		if err := os.Rename(tmp, path+prevSuffix); err != nil {
			return code(err, meta.ErrIO)
		}
	}
	return crash("prev-rotated")
}

// Syncs main first so a .prev sync failure still leaves the caller's generation durable.
func syncCommitted(st *nsState, mode meta.CommitMode) error {
	path := st.def.FilePath
	if err := utils.SyncFile(path); err != nil {
		return code(err, meta.ErrIO)
	}
	if err := crash("main-synced"); err != nil {
		return err
	}
	if err := utils.SyncFile(path + prevSuffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return code(err, meta.ErrIO)
	}
	if mode == meta.CommitRelaxed {
		return nil
	}
	if err := crash("prev-synced"); err != nil {
		return err
	}
	if err := utils.SyncParentDir(filepath.Dir(path)); err != nil {
		return code(err, meta.ErrIO)
	}
	return crash("dir-synced")
}

func crash(step string) error {
	if testCrashStep == nil {
		return nil
	}
	return testCrashStep(step)
}

func code(err, mark error) error {
	if errors.Is(err, syscall.ENOSPC) {
		mark = meta.ErrNoSpace
	}
	return &coded{err: err, mark: mark}
}
