//go:build linux && !arm

package snapshot

import (
	"io"
	"os"
	"syscall"
)

// Start writing complete ranges while the rest of the snapshot arrives.
// This only schedules writeback. publish still verifies and syncs the whole
// file before exposing it, including on copy-on-write filesystems.
func artifactWriter(file *os.File) io.Writer {
	return &writebackFile{file: file, submit: syscall.SyncFileRange}
}

const writebackRange = 32 << 20

type writebackFile struct {
	file               *os.File
	submit             func(fd int, offset, size int64, flags int) error
	written, submitted int64
}

func (w *writebackFile) Write(p []byte) (int, error) {
	n, err := w.file.Write(p)
	if err != nil || w.submit == nil {
		return n, err
	}
	w.written += int64(n)
	const syncFileRangeWrite = 2 // SYNC_FILE_RANGE_WRITE
	for w.written-w.submitted >= writebackRange {
		switch err := w.submit(int(w.file.Fd()), w.submitted, writebackRange, syncFileRangeWrite); err {
		case nil:
			w.submitted += writebackRange
		case syscall.ENOSYS, syscall.EOPNOTSUPP, syscall.EINVAL, syscall.EPERM, syscall.EACCES,
			syscall.EINTR, syscall.EAGAIN:
			// Do not retry an unsupported, denied or interrupted hint.
			w.submit = nil
			return n, nil
		default:
			return n, err
		}
	}
	return n, nil
}
