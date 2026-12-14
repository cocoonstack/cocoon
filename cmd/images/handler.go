package images

import "github.com/cocoonstack/cocoon/cmd/cliutil"

const (
	digestDisplayLen = len("sha256:") + 12

	importSourceQcow2  importSourceKind = 0
	importSourceTar    importSourceKind = 1
	importSourceStream importSourceKind = 2
)

type Handler struct {
	cliutil.BaseHandler
}

type importSourceKind int
