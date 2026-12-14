package privatefile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSubdirectories(t *testing.T) {
	for _, kind := range []string{"private", "group"} {
		t.Run(kind, func(t *testing.T) {
			p := privateDir(t)
			mode := os.FileMode(0o700)
			d := openTest(t, p)
			if kind == "group" {
				mode = 0o750
				if err := os.Chmod(p, mode); err != nil {
					t.Fatal(err)
				}
				var err error
				if d, err = OpenGroup(p, os.Getegid()); err != nil {
					t.Fatal(err)
				}
				defer d.Close()
			}
			synced := 0
			d.sync = func(f *os.File) error { synced++; return f.Sync() }
			if err := d.Mkdir("sets"); err != nil {
				t.Fatal(err)
			}
			if st, err := os.Stat(filepath.Join(p, "sets")); err != nil || st.Mode().Perm() != mode || synced < 2 {
				t.Fatalf("mkdir: %v %v synced %d", st, err, synced)
			}
			if err := d.Mkdir("sets"); !errors.Is(err, ErrRefused) {
				t.Fatalf("existing directory reused: %v", err)
			}
			s, err := d.Sub("sets")
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			fileMode := os.FileMode(0o600)
			if kind == "group" {
				fileMode = 0o440
			}
			for _, n := range []string{"a", "b"} {
				if err := s.Write(n, []byte(n), fileMode); err != nil {
					t.Fatal(err)
				}
			}
			names, err := s.List(2)
			slices.Sort(names)
			if err != nil || !slices.Equal(names, []string{"a", "b"}) {
				t.Fatalf("list: %v %v", names, err)
			}
			if _, err := s.List(1); !errors.Is(err, ErrRefused) {
				t.Fatalf("list above its limit: %v", err)
			}
			if _, err := d.Sub("missing"); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("missing sub: %v", err)
			}
			// Unknown entries refuse the removal before any unlink.
			if err := d.RemoveDir("sets", []string{"a"}, fileMode); !errors.Is(err, ErrRefused) {
				t.Fatalf("unknown entry removed: %v", err)
			}
			if _, err := os.Stat(filepath.Join(p, "sets", "a")); err != nil {
				t.Fatal("file removed by a refused RemoveDir")
			}
			if err := d.RemoveDir("sets", []string{"a", "b"}, fileMode); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(p, "sets")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("directory kept: %v", err)
			}
		})
	}
}

func TestSubRefusesUnsafeEntries(t *testing.T) {
	for _, kind := range []string{"symlink", "mode", "file"} {
		t.Run(kind, func(t *testing.T) {
			p := privateDir(t)
			d := openTest(t, p)
			target := filepath.Join(p, "real")
			if err := os.Mkdir(target, 0o700); err != nil {
				t.Fatal(err)
			}
			var err error
			switch kind {
			case "symlink":
				err = os.Symlink("real", filepath.Join(p, "sub"))
			case "mode":
				err = os.Mkdir(filepath.Join(p, "sub"), 0o755)
				if err == nil {
					err = os.Chmod(filepath.Join(p, "sub"), 0o755)
				}
			case "file":
				err = os.WriteFile(filepath.Join(p, "sub"), nil, 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if s, err := d.Sub("sub"); err == nil {
				_ = s.Close()
				t.Fatal("unsafe subdirectory opened")
			}
			if err := d.RemoveDir("sub", nil, 0o600); err == nil {
				t.Fatal("unsafe subdirectory removed")
			}
		})
	}
	if _, err := OpenGroup("/", -1); !errors.Is(err, ErrRefused) {
		t.Fatal("negative group accepted")
	}
}

// Finish completes only an empty owned directory a crash left inside Mkdir.
func TestFinishUnfinishedMkdir(t *testing.T) {
	p := privateDir(t)
	d := openTest(t, p)
	if err := d.Finish("absent"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing directory: %v", err)
	}
	for name, mode := range map[string]os.FileMode{"empty": 0o755, "full": 0o755, "done": 0o700} {
		if err := os.Mkdir(filepath.Join(p, name), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(p, name), mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(p, "full", "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("empty", filepath.Join(p, "link")); err != nil {
		t.Fatal(err)
	}
	if err := d.Finish("empty"); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(p, "empty")); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("not finished: %v %v", st, err)
	}
	if err := d.Finish("done"); err != nil {
		t.Fatalf("complete directory: %v", err)
	}
	for _, bad := range []string{"full", "link"} {
		if err := d.Finish(bad); !errors.Is(err, ErrRefused) {
			t.Fatalf("%s finished: %v", bad, err)
		}
	}
	// A leftover temporary file with the creation's mode is replaced.
	if err := os.WriteFile(filepath.Join(p, "f.tmp"), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := d.Write("f", []byte("ok"), 0o600); err != nil {
		t.Fatalf("leftover temporary file not replaced: %v", err)
	}
}
