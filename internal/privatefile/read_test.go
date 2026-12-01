package privatefile

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPrivateReadExactSize(t *testing.T) {
	p := privateDir(t)
	d := openTest(t, p)
	path := filepath.Join(p, "role.json")
	raw := bytes.Repeat([]byte("x"), 8<<20)
	if e := os.WriteFile(path, raw, 0600); e != nil {
		t.Fatal(e)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, e := d.Read("role.json", 8<<20, 0600)
	runtime.ReadMemStats(&after)
	if e != nil || !bytes.Equal(got, raw) {
		t.Fatal("exact-size contents changed", e)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("read bytes=%d allocated=%d", len(raw), allocated)
	if allocated > uint64(len(raw)+(128<<10)) {
		t.Fatal("bounded read grew full-file copies", allocated)
	}
	for _, change := range []string{"grow", "shrink", "fault"} {
		t.Run(change, func(t *testing.T) {
			if e := os.WriteFile(path, []byte("original"), 0600); e != nil {
				t.Fatal(e)
			}
			d.after = func(step string) error {
				if step != "read-sized" {
					return nil
				}
				switch change {
				case "grow":
					return os.WriteFile(path, []byte("original-plus"), 0600)
				case "shrink":
					return os.WriteFile(path, []byte("short"), 0600)
				default:
					return errors.New("injected read fault")
				}
			}
			defer func() { d.after = nil }()
			if _, e := d.Read("role.json", 64, 0600); !errors.Is(e, ErrRefused) {
				t.Fatal("changed or faulted sized read accepted", e)
			}
		})
	}
}
