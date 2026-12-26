package flock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// SharedLease holds a shared flock and exposes its file for inheritance by a child process.
type SharedLease struct {
	file *os.File
}

// AcquireShared blocks until path's shared lock is held, rebinding whenever a transient exclusive release unlinked the inode it acquired.
func AcquireShared(ctx context.Context, path string) (*SharedLease, error) {
	f, err := acquireBound(ctx, path, unix.LOCK_SH)
	if err != nil {
		return nil, fmt.Errorf("acquire shared lease %s: %w", path, err)
	}
	return &SharedLease{file: f}, nil
}

// File returns the locked file to pass through exec.Cmd.ExtraFiles.
func (l *SharedLease) File() *os.File { return l.file }

// Close drops this descriptor; the flock releases only when every inherited copy closes.
func (l *SharedLease) Close() error {
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}

func acquireBound(ctx context.Context, path string, how int) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // lock path built by the caller from a validated root
		if err != nil {
			return nil, err
		}
		bound, err := flockBound(ctx, f, path, how)
		if bound {
			return f, nil
		}
		_ = f.Close()
		if err != nil {
			return nil, err
		}
	}
}

// flockBound holds how on f and reports whether f is still the inode bound to path; false with a nil error means it went stale and the caller must reopen.
func flockBound(ctx context.Context, f *os.File, path string, how int) (bool, error) {
	for {
		err := unix.Flock(int(f.Fd()), how|unix.LOCK_NB)
		switch {
		case err == nil:
			held, statErr := f.Stat()
			return statErr == nil && boundToPath(held, path), statErr
		case !errors.Is(err, unix.EWOULDBLOCK):
			return false, err
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(retryDelay):
		}
	}
}
