package privatefile

import (
	"bytes"
	"errors"
	"io"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

type failReader struct{}

func (failReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func TestPrivateFileStreamingBoundsAndDurability(t *testing.T) {
	for _, fault := range []string{"short", "long", "read", "write", "file-sync", "rename", "dir-sync"} {
		t.Run(fault, func(t *testing.T) {
			d := openTest(t, privateDir(t))
			old := []byte("previous")
			mustStream(t, d.Write("staged", old, 0600))
			next := bytes.Repeat([]byte("bounded"), 10000)
			var reader io.Reader = bytes.NewReader(next)
			size := len(next)
			switch fault {
			case "short":
				size++
			case "long":
				size--
			case "read":
				reader = failReader{}
			case "write":
				d.write = func(*os.File, []byte) (int, error) { return 0, unix.ENOSPC }
			case "file-sync":
				d.sync = func(*os.File) error { return unix.EIO }
			case "rename":
				d.rename = func(int, string, int, string) error { return unix.EIO }
			case "dir-sync":
				d.sync = func(f *os.File) error {
					if f == d.f {
						return unix.EIO
					}
					return f.Sync()
				}
			}
			if e := d.WriteFrom("staged", reader, size, 0600); e == nil {
				t.Fatal("stream fault accepted")
			}
			raw, e := d.Read("staged", len(next), 0600)
			mustStream(t, e)
			if fault == "dir-sync" {
				if !bytes.Equal(raw, next) {
					t.Fatal("postrename file incomplete")
				}
			} else if !bytes.Equal(raw, old) {
				t.Fatal("failed stream replaced active file")
			}
			d.write = nil
			d.sync = nil
			d.rename = nil
			mustStream(t, d.WriteFrom("staged", bytes.NewReader(next), len(next), 0600))
			raw, e = d.Read("staged", len(next), 0600)
			mustStream(t, e)
			if !bytes.Equal(raw, next) {
				t.Fatal("restored complete stream not published")
			}
		})
	}
}
func mustStream(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func TestPrivateFileStreamingUnsafeDestination(t *testing.T) {
	d := openTest(t, privateDir(t))
	mustStream(t, unix.Mkfifo(d.f.Name()+"/fifo", 0600))
	if e := d.WriteFrom("fifo", bytes.NewReader(nil), 0, 0600); !errors.Is(e, ErrRefused) {
		t.Fatal("stream opened FIFO target")
	}
	if e := d.WriteFrom("huge", bytes.NewReader(nil), (8<<20)+1, 0600); !errors.Is(e, ErrRefused) {
		t.Fatal("stream accepted unbounded length")
	}
}
