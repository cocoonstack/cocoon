package flock

import (
	"context"
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// ExclusiveLease holds a NewTransient path's lock on a file a child process can inherit, so a killed holder leaves path locked until that child exits.
type ExclusiveLease struct {
	path string
	file *os.File
}

// AcquireExclusive blocks until path's exclusive lock is held, rebinding as AcquireShared does.
func AcquireExclusive(ctx context.Context, path string) (*ExclusiveLease, error) {
	f, err := acquireBound(ctx, path, unix.LOCK_EX)
	if err != nil {
		return nil, fmt.Errorf("acquire exclusive lease %s: %w", path, err)
	}
	return &ExclusiveLease{path: path, file: f}, nil
}

// File returns the locked file to pass through exec.Cmd.ExtraFiles.
func (l *ExclusiveLease) File() *os.File { return l.file }

// Close unlinks path before it drops the lock, so every child that inherited the file must have exited.
func (l *ExclusiveLease) Close() error {
	if l.file == nil {
		return nil
	}
	err := errors.Join(os.Remove(l.path), l.file.Close())
	l.file = nil
	return err
}
