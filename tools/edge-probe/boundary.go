package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// edgeSocket is one of keepia-edge's private sockets with the owner, group
// and modes the service binds it with (edge-service.md, "Startup and private
// paths") and the template's mount points.
type edgeSocket struct {
	name, path       string
	gid              uint32
	dirMode, sockMod os.FileMode
}

var edgeSockets = []edgeSocket{
	{"auth", "/run/keepia-edge-auth/auth.sock", 2526, 0o750, 0o660},
	{"maps", "/run/keepia-edge-maps/maps.sock", 2525, 0o750, 0o660},
	{"status", "/run/keepia-edge-status/status.sock", 65532, 0o700, 0o600},
}

// boundaryReach is which sockets each service of the template reaches with
// its own credentials. Every other caller (-service other) reaches none.
var boundaryReach = map[string][]string{
	"keepia-edge":  {"auth", "maps", "status"},
	"edge-dovecot": {"auth"},
	"edge-postfix": {"maps"},
	"other":        {},
}

// boundary runs inside a real container of the Compose template (mounted by
// scripts/compose-edge-test.sh) with that container's uid, groups,
// capabilities and mounts. It connects to each of keepia-edge's sockets: the
// intended ones must accept and have exactly their owner, group and modes;
// every other must be refused with ENOENT (not mounted) or EACCES (no
// permission). A consumer's socket directory must be read-only. In
// keepia-edge the replica directory is read-only and there is no network
// interface but loopback; in edge Dovecot every process keeps the auth
// group 2526.
func boundary(s settings) error {
	reach, ok := boundaryReach[s.service]
	if !ok {
		return errors.New("unknown boundary service")
	}
	var report []string
	for _, sock := range edgeSockets {
		c, err := net.DialTimeout("unix", sock.path, 2*time.Second)
		if c != nil {
			_ = c.Close()
		}
		if !slices.Contains(reach, sock.name) {
			if err == nil {
				return fmt.Errorf("%s reaches the %s socket", s.service, sock.name)
			}
			if !errors.Is(err, syscall.ENOENT) && !errors.Is(err, syscall.EACCES) {
				return fmt.Errorf("%s: the %s socket is refused for another reason: %w", s.service, sock.name, err)
			}
			report = append(report, sock.name+"="+errnoName(err))
			continue
		}
		if err != nil {
			return fmt.Errorf("%s cannot reach its %s socket: %w", s.service, sock.name, err)
		}
		if err = owned(sock.path, sock.gid, sock.sockMod, true); err != nil {
			return err
		}
		if err = owned(filepath.Dir(sock.path), sock.gid, sock.dirMode, false); err != nil {
			return err
		}
		if s.service != "keepia-edge" {
			if err = readOnly(filepath.Dir(sock.path)); err != nil {
				return err
			}
		}
		report = append(report, sock.name+"=connected")
	}
	switch s.service {
	case "keepia-edge":
		if err := keepiaEdgeBoundary(); err != nil {
			return err
		}
		report = append(report, "replica=read-only", "interfaces=lo")
	case "edge-dovecot":
		n, err := groupsKept(2526)
		if err != nil {
			return err
		}
		report = append(report, fmt.Sprintf("processes_with_2526=%d", n))
	}
	groups, _ := os.Getgroups()
	fmt.Printf("edge boundary service=%s uid=%d gid=%d groups=%v %s\n", s.service, os.Geteuid(), os.Getegid(), groups, strings.Join(report, " "))
	return nil
}

func errnoName(err error) string {
	if errors.Is(err, syscall.EACCES) {
		return "EACCES"
	}
	return "ENOENT"
}

// owned checks owner 65532, the group and the permission bits of a socket
// or directory, without following a symlink.
func owned(path string, gid uint32, perm os.FileMode, socket bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != 65532 || st.Gid != gid || info.Mode().Perm() != perm || info.Mode()&os.ModeSymlink != 0 ||
		(socket && info.Mode()&os.ModeSocket == 0) || (!socket && !info.IsDir()) {
		return fmt.Errorf("%s: %v %d:%d, want %v 65532:%d", path, info.Mode(), st.Uid, st.Gid, perm, gid)
	}
	return nil
}

// readOnly requires that creating a file in dir fails with EROFS.
func readOnly(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(".edge-boundary-probe", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if f != nil {
		_ = f.Close()
		_ = root.Remove(".edge-boundary-probe")
		return fmt.Errorf("%s is writable", dir)
	}
	if !errors.Is(err, syscall.EROFS) {
		return fmt.Errorf("%s is not a read-only mount: %w", dir, err)
	}
	return nil
}

// keepiaEdgeBoundary: the replica directory is a read-only mount with the
// identity and replica (owner-only), and the container has no network
// interface but loopback (network_mode: none).
func keepiaEdgeBoundary() error {
	if err := readOnly("/var/lib/keepia-edge"); err != nil {
		return err
	}
	for _, name := range []string{"identity.json", "replica.json"} {
		info, err := os.Lstat(filepath.Join("/var/lib/keepia-edge", name))
		if err != nil {
			return err
		}
		if st, ok := info.Sys().(*syscall.Stat_t); !ok || !info.Mode().IsRegular() || info.Mode().Perm() != 0o400 || st.Uid != 65532 {
			return fmt.Errorf("%s: %v", name, info.Mode())
		}
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return err
	}
	for _, i := range interfaces {
		if i.Name != "lo" {
			return fmt.Errorf("keepia-edge has the network interface %s", i.Name)
		}
	}
	return nil
}

// groupsKept requires the group in the supplementary groups of every other
// process in the container (edge Dovecot's master, auth and auth workers,
// login and LMTP processes) and returns how many there are.
func groupsKept(gid int) (int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, err
	}
	self, n, auth := os.Getpid(), 0, 0
	want := strconv.Itoa(gid)
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "status")) // #nosec G304 -- a /proc status file of this container
		if err != nil {
			continue // the process has exited
		}
		name, groups := "", []string{}
		for _, line := range strings.Split(string(raw), "\n") {
			if v, ok := strings.CutPrefix(line, "Name:"); ok {
				name = strings.TrimSpace(v)
			}
			if v, ok := strings.CutPrefix(line, "Groups:"); ok {
				groups = strings.Fields(v)
			}
		}
		if !slices.Contains(groups, want) {
			return 0, fmt.Errorf("process %d (%s) has the groups %v, without %s", pid, name, groups, want)
		}
		if name == "auth" {
			auth++
		}
		n++
	}
	if auth == 0 {
		return 0, errors.New("no Dovecot auth process")
	}
	return n, nil
}
