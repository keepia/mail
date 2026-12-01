package privatefile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestPrivateRemoveChecksAndDurability(t *testing.T) {
	for _, kind := range []string{"valid", "owner", "mode", "link", "symlink", "fifo", "directory", "sync-failure"} {
		t.Run(kind, func(t *testing.T) {
			p := privateDir(t)
			d := openTest(t, p)
			name := filepath.Join(p, "consumed")
			switch kind {
			case "symlink":
				if e := os.Symlink("/dev/null", name); e != nil {
					t.Fatal(e)
				}
			case "fifo":
				if e := unix.Mkfifo(name, 0600); e != nil {
					t.Fatal(e)
				}
			case "directory":
				if e := os.Mkdir(name, 0700); e != nil {
					t.Fatal(e)
				}
			default:
				if e := os.WriteFile(name, []byte("consumed input"), 0600); e != nil {
					t.Fatal(e)
				}
			}
			switch kind {
			case "owner":
				d.uid++
			case "mode":
				if e := os.Chmod(name, 0644); e != nil {
					t.Fatal(e)
				}
			case "link":
				if e := os.Link(name, filepath.Join(p, "other")); e != nil {
					t.Fatal(e)
				}
			}
			synced := false
			d.sync = func(f *os.File) error {
				synced = true
				if kind == "sync-failure" {
					return errors.New("injected directory fsync failure")
				}
				return f.Sync()
			}
			e := d.Remove("consumed", 0600)
			_, statErr := os.Lstat(name)
			if kind == "valid" || kind == "sync-failure" {
				if !synced || !errors.Is(statErr, os.ErrNotExist) {
					t.Fatal("consumed input was not unlinked and synced")
				}
				if (kind == "valid") != (e == nil) {
					t.Fatal("unlink durability outcome hidden", e)
				}
			} else if !errors.Is(e, ErrRefused) || statErr != nil || synced {
				t.Fatal("unsafe consumed input was removed", e, statErr)
			}
		})
	}
}
