//go:build linux && !arm

package snapshot

import (
	"errors"
	"os"
	"syscall"
	"testing"
)

func TestArtifactWritebackRanges(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var calls int64
	w := writebackFile{file: f, submit: func(fd int, offset, size int64, flags int) error {
		if fd != int(f.Fd()) || offset != calls*writebackRange || size != writebackRange || flags != 2 {
			t.Fatalf("range %d at %d, size %d, flags %d", calls, offset, size, flags)
		}
		calls++
		return nil
	}}
	// Skip the middle of each 32 MiB range. Crossing a boundary must
	// retain the surplus bytes for the next one.
	w.written = writebackRange - 2
	write := func(data string, want int64) {
		t.Helper()
		if n, err := w.Write([]byte(data)); err != nil || n != len(data) || calls != want {
			t.Fatalf("wrote %d, %d submissions, %v", n, calls, err)
		}
	}
	write("a", 0)
	write("bcd", 1)
	w.written += writebackRange - 4
	write("e", 1)
	write("f", 2)
}

func TestArtifactWritebackFailure(t *testing.T) {
	for _, issue := range []syscall.Errno{
		syscall.ENOSYS, syscall.EOPNOTSUPP, syscall.EINVAL, syscall.EPERM, syscall.EACCES,
		syscall.EINTR, syscall.EAGAIN, syscall.ENOSPC, syscall.EIO,
	} {
		t.Run(issue.Error(), func(t *testing.T) {
			f, err := os.CreateTemp(t.TempDir(), "")
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			calls := 0
			w := writebackFile{
				file: f, written: writebackRange - 1,
				submit: func(int, int64, int64, int) error {
					calls++
					return issue
				},
			}
			n, err := w.Write([]byte("a"))
			if n != 1 || calls != 1 {
				t.Fatalf("wrote %d, %d calls", n, calls)
			}
			if issue == syscall.EIO || issue == syscall.ENOSPC {
				if !errors.Is(err, issue) {
					t.Fatalf("lost writeback error: %v", err)
				}
				return
			}
			if err != nil || w.submit != nil {
				t.Fatalf("unsupported writeback: %v", err)
			}
			if _, err = w.Write([]byte("b")); err != nil || calls != 1 {
				t.Fatalf("subsequent write: %v, %d calls", err, calls)
			}
			if err = f.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err = w.Write([]byte("c")); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("lost ordinary write error: %v", err)
			}
		})
	}
}
