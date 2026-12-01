//go:build !linux

package utils

import (
	"errors"
	"io"
	"os"
)

// SparseCopy copies src to dst without preserving sparsity.
func SparseCopy(dst, src string, mode SyncMode) error {
	return CopyWithCleanup(dst, src, mode, func(srcFile, dstFile *os.File) error {
		_, err := io.Copy(dstFile, srcFile)
		return err
	})
}

func scanDataSegments(int, int64) ([]sparseSegment, error) {
	return nil, errors.ErrUnsupported
}
