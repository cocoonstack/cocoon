// Package fs is the runtime attach interface for vhost-user-fs devices (typically virtiofsd); attach is runtime-only, devices don't persist past VM stop.
package fs

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"regexp"

	"github.com/cocoonstack/cocoon/utils"
)

const (
	defaultNumQueues = 1
	defaultQueueSize = 1024
	fsIDPrefix       = "cocoon-fs-"
)

var (
	// ErrUnsupportedBackend signals the backend cannot hot-plug vhost-user-fs (e.g. Firecracker).
	ErrUnsupportedBackend = errors.New("backend does not support fs attach")

	// Tag charset is intentionally portable: usable as a CH device id suffix (cocoon-fs-<tag>) and safe for shell quoting and guest mount commands.
	validTagRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,35}$`)
)

// Spec is one attach request.
type Spec struct {
	Socket    string `json:"socket"`
	Tag       string `json:"tag"`
	NumQueues int    `json:"num_queues"`
	QueueSize int    `json:"queue_size"`
}

// Normalize enforces required fields and applies queue-size defaults.
func (s *Spec) Normalize() error {
	if s.Socket == "" {
		return utils.Invalidf("socket is required")
	}
	if !filepath.IsAbs(s.Socket) {
		return utils.Invalidf("socket must be absolute, got %q", s.Socket)
	}
	if s.Tag == "" {
		return utils.Invalidf("tag is required")
	}
	if !validTagRe.MatchString(s.Tag) {
		return utils.Invalidf("tag %q invalid: must match [A-Za-z0-9][A-Za-z0-9_-]{0,35}", s.Tag)
	}
	if s.NumQueues < 0 {
		return utils.Invalidf("num-queues must be non-negative, got %d", s.NumQueues)
	}
	if s.QueueSize < 0 {
		return utils.Invalidf("queue-size must be non-negative, got %d", s.QueueSize)
	}
	s.NumQueues = cmp.Or(s.NumQueues, defaultNumQueues)
	s.QueueSize = cmp.Or(s.QueueSize, defaultQueueSize)
	return nil
}

// Attached is the inspect-time view of one fs device read from the running VM's CH config.
type Attached struct {
	ID     string `json:"id"`
	Tag    string `json:"tag"`
	Socket string `json:"socket"`
}

// Attacher hot-plugs and removes vhost-user-fs devices.
type Attacher interface {
	FsAttach(ctx context.Context, vmRef string, spec Spec) (deviceID string, err error)
	FsDetach(ctx context.Context, vmRef, tag string) error
}

// DeriveID returns the deterministic CH device id for a tag (used by attach + detach so concurrent attaches collide on CH's id check).
func DeriveID(tag string) string {
	return fsIDPrefix + tag
}
