package bridge

import (
	"bytes"
	"encoding/binary"
	"os"
	"syscall"
	"time"
)

// WAL writes are hints. Watch the directory so checkpointing or replacing
// the WAL cannot permanently detach the watch. Polling remains authoritative.
func watchQueue(directory string) (<-chan struct{}, func()) {
	noop := func() {}
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		return nil, noop
	}
	if _, err := syscall.InotifyAddWatch(fd, directory, syscall.IN_ONLYDIR|syscall.IN_MODIFY|syscall.IN_MOVED_TO); err != nil {
		syscall.Close(fd)
		return nil, noop
	}
	file := os.NewFile(uintptr(fd), "queue notifications")
	// A pollable file lets Close interrupt the read when the worker exits.
	if err := file.SetReadDeadline(time.Time{}); err != nil {
		file.Close()
		return nil, noop
	}
	hints := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		var buf [4096]byte
		for {
			n, err := file.Read(buf[:])
			if err != nil {
				return
			}
			if walChanged(buf[:n]) {
				// Multiple writes, including our own, need only one extra claim.
				select {
				case hints <- struct{}{}:
				default:
				}
			}
		}
	}()
	return hints, func() {
		file.Close()
		<-done
	}
}

func walChanged(events []byte) bool {
	for len(events) > 0 {
		var change syscall.InotifyEvent
		n, err := binary.Decode(events, binary.NativeEndian, &change)
		if err != nil || change.Len > uint32(len(events)-n) {
			return false
		}
		end := n + int(change.Len)
		name, _, _ := bytes.Cut(events[n:end], []byte{0})
		if string(name) == queueFile+"-wal" {
			return true
		}
		events = events[end:]
	}
	return false
}
