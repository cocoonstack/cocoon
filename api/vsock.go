package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/cocoonstack/cocoon/utils"
)

const hybridVsockReplyMax = 256

// ErrVsockNotConfigured is returned for VMs predating vsock support (e.g. restored from a legacy snapshot).
var ErrVsockNotConfigured = errors.New("vsock not configured for this VM")

// DialHybridVsock is ctx-aware so Ctrl+C unblocks the "OK " read while the guest agent is still starting.
func DialHybridVsock(ctx context.Context, socketPath string, port uint32) (io.ReadWriteCloser, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, err
	}
	defer utils.CloseOnCancel(ctx, conn)()
	if _, werr := fmt.Fprintf(conn, "CONNECT %d\n", port); werr != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("write CONNECT: %w", werr)
	}
	reply, err := readHybridVsockReply(conn)
	if err != nil {
		_ = conn.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("read CONNECT reply: %w", err)
	}
	if !strings.HasPrefix(reply, "OK ") {
		_ = conn.Close()
		return nil, fmt.Errorf("hybrid vsock CONNECT %d: %s", port, strings.TrimSpace(reply))
	}
	return conn, nil
}

// readHybridVsockReply reads byte-by-byte: bufio would over-read into the agent's first frame.
func readHybridVsockReply(r io.Reader) (string, error) {
	buf := make([]byte, 0, 32)
	one := make([]byte, 1)
	for {
		n, err := r.Read(one)
		if n > 0 {
			buf = append(buf, one[0])
			if one[0] == '\n' {
				return string(buf), nil
			}
			if len(buf) >= hybridVsockReplyMax {
				return "", fmt.Errorf("reply line exceeds %d bytes", hybridVsockReplyMax)
			}
		}
		if err != nil {
			return "", err
		}
	}
}
