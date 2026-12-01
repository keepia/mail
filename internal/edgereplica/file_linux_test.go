//go:build linux

package edgereplica

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// privateReplicaDir makes the production private-directory contract explicit:
// testing.TempDir permissions depend on the process umask.
func privateReplicaDir(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeReplica(t testing.TB, dir string, data []byte) {
	t.Helper()
	name := filepath.Join(dir, "new.json")
	if err := os.WriteFile(name, data, 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(name, filepath.Join(dir, "replica.json")); err != nil {
		t.Fatal(err)
	}
}
func TestReplicaSecureFiles(t *testing.T) {
	f := newFixture(t)
	data := f.wire(t)
	for _, kind := range []string{"regular", "symlink", "parent-symlink", "fifo", "device", "directory", "oversize", "empty", "permissions", "parent-permissions"} {
		t.Run(kind, func(t *testing.T) {
			dir := privateReplicaDir(t)
			path := filepath.Join(dir, "replica.json")
			var err error
			switch kind {
			case "regular":
				err = os.WriteFile(path, data, 0400)
			case "symlink":
				target := filepath.Join(dir, "target")
				if e := os.WriteFile(target, data, 0400); e != nil {
					t.Fatal(e)
				}
				err = os.Symlink(target, path)
			case "parent-symlink":
				target := dir
				dir = filepath.Join(t.TempDir(), "link")
				err = os.Symlink(target, dir)
				if e := os.WriteFile(path, data, 0400); e != nil {
					t.Fatal(e)
				}
			case "fifo":
				err = unix.Mkfifo(path, 0400)
			case "device":
				err = os.Symlink("/dev/null", path)
			case "directory":
				err = os.Mkdir(path, 0400)
			case "oversize":
				err = os.WriteFile(path, bytes.Repeat([]byte{' '}, MaxBytes+1), 0400)
			case "empty":
				err = os.WriteFile(path, nil, 0400)
			case "permissions":
				err = os.WriteFile(path, data, 0600)
			case "parent-permissions":
				err = os.Chmod(dir, 0755)
				if e := os.WriteFile(path, data, 0400); e != nil {
					t.Fatal(e)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { _, err := readReplica(dir); done <- err }()
			err = await(t, done)
			if (err == nil) != (kind == "regular") {
				t.Fatalf("%s: %v", kind, err)
			}
		})
	}
}
func TestReplicaFileReloadLastGood(t *testing.T) {
	f := newFixture(t)
	l, _ := NewLoader(f.id, newClock(fixtureTime))
	defer l.Close()
	dir := privateReplicaDir(t)
	if l.Reload(dir) == nil || l.Health().Loaded || l.LookupLMTP("one@example.test").Status != Temporary {
		t.Fatal("missing file enabled lookup")
	}
	writeReplica(t, dir, f.wire(t))
	if l.Reload(dir) != nil {
		t.Fatal("load failed")
	}
	writeReplica(t, dir, []byte(`{`))
	if l.Reload(dir) == nil || l.Health().Generation != 1 || !l.Health().StoreReady || l.Health().ReloadError == "" {
		t.Fatal("bad file lost last-good")
	}
}
func event(mask uint32, name string) []byte {
	n := len(name) + 1
	b := make([]byte, unix.SizeofInotifyEvent+n)
	binary.NativeEndian.PutUint32(b[4:8], mask)
	binary.NativeEndian.PutUint32(b[12:16], uint32(n))
	copy(b[16:], name)
	return b
}
func TestReplicaWatchEvents(t *testing.T) {
	for _, c := range []struct {
		name                      string
		mask                      uint32
		reload, rewatch, overflow bool
	}{
		{"replica.json", unix.IN_MOVED_TO, true, false, false}, {"replica.json", unix.IN_CLOSE_WRITE, true, false, false},
		{"other", unix.IN_MOVED_TO, false, false, false}, {"", unix.IN_Q_OVERFLOW, true, false, true}, {"", unix.IN_IGNORED, true, true, false},
	} {
		t.Run(c.name+"-"+string(rune(c.mask)), func(t *testing.T) {
			b, err := parseEvents(event(c.mask, c.name))
			if err != nil || b.reload != c.reload || b.rewatch != c.rewatch || b.overflow != c.overflow {
				t.Fatalf("event %+v %v", b, err)
			}
		})
	}
	for _, b := range [][]byte{{1}, event(unix.IN_MOVED_TO, "replica.json")[:18]} {
		if _, err := parseEvents(b); err == nil {
			t.Fatal("truncated events accepted")
		}
	}
}
func TestReplicaWatchStartupRenameRecovery(t *testing.T) {
	f := newFixture(t)
	clock := newClock(fixtureTime)
	l, _ := NewLoader(f.id, clock)
	defer l.Close()
	dir := privateReplicaDir(t)
	// Observe installed state through a clock arm: Load schedules expiry only
	// after committing the complete index. A test clock signal avoids polling.
	observed := make(chan struct{}, 32)
	sc := &signallingClock{fakeClock: clock, signal: observed}
	l.clock = sc
	writeReplica(t, dir, f.wire(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- l.Watch(ctx, dir) }()
	await(t, observed)
	if l.Health().Generation != 1 {
		t.Fatal("startup load absent")
	}
	f.renew(t, 2, 2, fixtureTime)
	writeReplica(t, dir, f.wire(t))
	for l.Health().Generation != 2 {
		await(t, observed)
	}
	// Remove the watched directory, recreate it, then drive periodic recovery.
	old := dir + "-old"
	if err := os.Rename(dir, old); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(old) })
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f.renew(t, 3, 3, fixtureTime)
	writeReplica(t, dir, f.wire(t))
	clock.set(fixtureTime.Add(recoveryEvery))
	for l.Health().Generation != 3 {
		await(t, observed)
	}
	cancel()
	if err := await(t, done); err != nil {
		t.Fatal(err)
	}
}

type signallingClock struct {
	*fakeClock
	signal chan struct{}
}

func (c *signallingClock) AfterFunc(d time.Duration, f func()) Timer {
	timer := c.fakeClock.AfterFunc(d, f)
	select {
	case c.signal <- struct{}{}:
	default:
	}
	return timer
}

func TestReplicaDescriptorTypeAndShortRead(t *testing.T) {
	f, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := readOpenedReplica(f); err == nil {
		t.Fatal("device accepted")
	}
	for _, size := range []int64{2, 4} {
		if _, err := readReplicaContent(bytes.NewReader([]byte("abc")), size); err == nil {
			t.Fatal("short/growing file accepted")
		}
	}
	if b, err := readReplicaContent(bytes.NewReader([]byte("abc")), 3); err != nil || string(b) != "abc" {
		t.Fatal("complete descriptor read refused")
	}
}
