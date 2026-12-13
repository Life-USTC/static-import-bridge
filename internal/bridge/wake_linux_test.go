package bridge

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/importer"
)

func TestQueueEventNames(t *testing.T) {
	record := func(name string) []byte {
		t.Helper()
		event := syscall.InotifyEvent{Len: 32}
		b, err := binary.Append(nil, binary.NativeEndian, event)
		if err != nil {
			t.Fatal(err)
		}
		var field [32]byte
		copy(field[:], name)
		return append(b, field[:]...)
	}
	wal := record(queueFile + "-wal")
	others := append(record(queueFile+"-shm"), record(queueFile+"-wal.old")...)
	if walChanged(others) || !walChanged(append(others, wal...)) {
		t.Fatal("expected only the queue WAL among several events")
	}
	for end := range len(wal) {
		if walChanged(wal[:end]) {
			t.Fatalf("accepted an incomplete event of %d bytes", end)
		}
	}
}

func TestQueueWatchesReplacedWAL(t *testing.T) {
	dir := t.TempDir()
	wal := filepath.Join(dir, queueFile+"-wal")
	hints, stop := watchQueue(dir)
	defer stop()
	if hints == nil {
		t.Skip("inotify unavailable on this filesystem")
	}
	for range 2 {
		if err := os.WriteFile(wal+".new", []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(wal+".new", wal); err != nil {
			t.Fatal(err)
		}
		select {
		case <-hints:
		case <-time.After(3 * time.Second):
			t.Fatal("no notification for replacement WAL")
		}
	}
}

func TestWorkerWakesForExternalQueueWrite(t *testing.T) {
	q := testQueue(t)
	if hints, stop := watchQueue(q.directory); hints == nil {
		t.Skip("inotify unavailable on this filesystem")
	} else {
		stop()
	}
	writer, err := OpenQueue(q.directory)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan struct{})
	work := make(chan string, 1)
	w := Worker{Queue: q, Process: func(ctx context.Context, d importer.Delivery) (importer.Report, error) {
		if d.ExpectedSHA256 == "" {
			close(ready)
		} else {
			work <- d.ExpectedSHA256
			<-ctx.Done()
		}
		return importer.Report{Outcome: "unchanged"}, nil
	}}
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("shutdown: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("worker did not stop")
		}
	}()
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not finish initial reconciliation")
	}
	if status, err := writer.Enqueue(ctx, delivery()); err != nil || status != "queued" {
		t.Fatalf("enqueue: %q %v", status, err)
	}
	select {
	case got := <-work:
		if got != delivery().SnapshotSHA256 {
			t.Fatal("unexpected delivery")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("new delivery did not wake the worker before its five-second poll")
	}
}
