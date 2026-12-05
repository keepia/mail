//go:build unix

package edgereplica

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func openDirectory(path string) (int, error) {
	path = filepath.Clean(path)
	base := "."
	if filepath.IsAbs(path) {
		base = "/"
	}
	fd, err := unix.Open(base, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, errInvalid
	}
	for _, part := range strings.Split(path, string(os.PathSeparator)) {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			_ = unix.Close(fd)
			return -1, errInvalid
		}
		next, err := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = unix.Close(fd)
		if err != nil {
			return -1, errInvalid
		}
		fd = next
	}
	return fd, nil
}
func readReplica(dir string) ([]byte, error) {
	fd, err := openDirectory(dir)
	if err != nil {
		return nil, errInvalid
	}
	defer func() { _ = unix.Close(fd) }()
	var parent unix.Stat_t
	if unix.Fstat(fd, &parent) != nil || parent.Uid != uint32(os.Geteuid()) || parent.Mode&0077 != 0 {
		return nil, errInvalid
	} // #nosec G115 -- process uid
	fileFD, err := unix.Openat(fd, "replica.json", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, errAbsent
	}
	if err != nil {
		return nil, errInvalid
	}
	f := os.NewFile(uintptr(fileFD), "replica.json")
	defer func() { _ = f.Close() }() // #nosec G115 -- descriptor
	return readOpenedReplica(f)
}

func readOpenedReplica(f *os.File) ([]byte, error) {
	var st unix.Stat_t
	if unix.Fstat(int(f.Fd()), &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&0777 != 0400 || st.Uid != uint32(os.Geteuid()) || st.Size <= 0 || st.Size > MaxBytes {
		return nil, errInvalid
	} // #nosec G115 -- process uid
	return readReplicaContent(f, st.Size)
}

func readReplicaContent(r io.Reader, size int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxBytes+1))
	if err != nil || int64(len(b)) != size || len(b) > MaxBytes {
		return nil, errInvalid
	}
	return b, nil
}
