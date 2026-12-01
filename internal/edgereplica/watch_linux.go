//go:build linux

package edgereplica

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

const recoveryEvery = time.Minute
const watchMask = unix.IN_CLOSE_WRITE | unix.IN_MOVED_TO | unix.IN_DELETE_SELF | unix.IN_MOVE_SELF | unix.IN_ONLYDIR | unix.IN_DONT_FOLLOW

type eventBatch struct {
	reload, rewatch, overflow bool
	err                       error
}

func parseEvents(buf []byte) (eventBatch, error) {
	var b eventBatch
	const head = unix.SizeofInotifyEvent
	for len(buf) > 0 {
		if len(buf) < head {
			return b, errInvalid
		}
		mask := binary.NativeEndian.Uint32(buf[4:8])
		n := binary.NativeEndian.Uint32(buf[12:16])
		if uint64(n) > uint64(len(buf)-head) { // #nosec G115 -- head bound checked immediately above
			return b, errInvalid
		}
		name := string(bytes.TrimRight(buf[head:head+int(n)], "\x00"))
		buf = buf[head+int(n):]
		if mask&unix.IN_Q_OVERFLOW != 0 {
			b.reload = true
			b.overflow = true
		}
		if mask&(unix.IN_IGNORED|unix.IN_DELETE_SELF|unix.IN_MOVE_SELF) != 0 {
			b.reload = true
			b.rewatch = true
		}
		if name == "replica.json" && mask&(unix.IN_CLOSE_WRITE|unix.IN_MOVED_TO) != 0 {
			b.reload = true
		}
	}
	return b, nil
}
func (l *Loader) watch(ctx context.Context, dir string) error {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return errors.New("replica watcher unavailable")
	}
	f := os.NewFile(uintptr(fd), "replica watcher")
	defer func() { _ = f.Close() }() // #nosec G115 -- descriptor
	add := func() bool { _, err := unix.InotifyAddWatch(fd, dir, watchMask); return err == nil }
	watching := add()
	batches := make(chan eventBatch, 1)
	done := make(chan struct{})
	defer close(done)
	go func() {
		buf := make([]byte, 64<<10)
		for {
			n, err := f.Read(buf)
			var b eventBatch
			if err != nil {
				b.err = err
			} else {
				b, b.err = parseEvents(buf[:n])
			}
			select {
			case batches <- b:
			case <-done:
				return
			}
			if b.err != nil {
				return
			}
		}
	}()
	_ = l.Reload(dir)
	tick := make(chan struct{}, 1)
	var timer Timer
	arm := func() {
		timer = l.clock.AfterFunc(recoveryEvery, func() {
			select {
			case tick <- struct{}{}:
			default:
			}
		})
	}
	arm()
	defer func() { timer.Stop() }()
	for {
		select {
		case <-ctx.Done():
			return nil
		case b := <-batches:
			if b.err != nil {
				return errors.New("replica watcher failed")
			}
			if b.rewatch {
				watching = add()
			}
			if b.reload {
				_ = l.Reload(dir)
			}
			if b.overflow {
				l.mu.Lock()
				l.reloadError = "replica watcher overflow; reread complete"
				l.mu.Unlock()
			}
		case <-tick:
			if !watching {
				watching = add()
			}
			_ = l.Reload(dir)
			arm()
		}
	}
}
