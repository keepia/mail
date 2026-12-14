package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Edge Dovecot's privilege split (keepia/mail#49; edge-service.md,
// "Privileges"): the identities its processes run with and what each may
// reach.
const (
	rootCaps   = "00000000000400e1" // CHOWN KILL SETGID SETUID SYS_CHROOT
	noCaps     = "0000000000000000"
	vmailUID   = 1000
	loginUID   = 2527 // dovenull
	authGroup  = 2526 // keepia-edge-auth
	apiGroup   = 2528 // keepia-dovecot-api
	nobodyUID  = 65534
	agentUID   = 65532
	authSocket = "/run/keepia-edge-auth/auth.sock"
)

// rootNames are the only processes that may run as root in edge Dovecot:
// tini, the master, config and (on connect, keepia/mail#44) doveadm-server.
// setpriv is the health probe's launcher for the moment before it drops to
// nobody.
var rootNames = []string{"tini", "dovecot", "config", "doveadm-server", "setpriv"}

var loginNames = []string{"imap-login", "pop3-login", "submission-logi", "managesieve-log"}

type proc struct {
	pid, ppid, uid, gid int
	groups              []int
	name, title, capEff string
}

// identity is the credential set a process runs with.
type identity struct {
	UID    int   `json:"uid"`
	GID    int   `json:"gid"`
	Groups []int `json:"groups"`
}

func (p proc) identity() identity { return identity{p.uid, p.gid, p.groups} }

func (i identity) String() string { return fmt.Sprintf("%d:%d%v", i.UID, i.GID, i.Groups) }

// readProcs reads every process of the container but this one and its
// children from /proc.
func readProcs() ([]proc, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	self := os.Getpid()
	var out []proc
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "status")) // #nosec G304 -- a /proc status file of this container
		if err != nil {
			continue // the process has exited
		}
		p := proc{pid: pid}
		for _, line := range strings.Split(string(raw), "\n") {
			k, v, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			f := strings.Fields(v)
			switch k {
			case "Name":
				p.name = strings.TrimSpace(v)
			case "PPid":
				p.ppid, _ = strconv.Atoi(strings.TrimSpace(v))
			case "Uid":
				if len(f) > 0 {
					p.uid, _ = strconv.Atoi(f[0])
				}
			case "Gid":
				if len(f) > 0 {
					p.gid, _ = strconv.Atoi(f[0])
				}
			case "Groups":
				for _, g := range f {
					n, _ := strconv.Atoi(g)
					p.groups = append(p.groups, n)
				}
			case "CapEff":
				p.capEff = strings.TrimSpace(v)
			}
		}
		if p.ppid == self {
			continue
		}
		// The process title (Dovecot rewrites argv: "dovecot/auth-worker").
		cmdline, _ := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline")) // #nosec G304 -- a /proc file of this container
		p.title = strings.TrimSpace(strings.ReplaceAll(string(cmdline), "\x00", " "))
		out = append(out, p)
	}
	return out, nil
}

// isAuthWorker: the master starts auth workers as "auth -w"; Dovecot's
// process title is "dovecot/auth -w" (or "dovecot/auth-worker ..." with a
// verbose title).
func isAuthWorker(p proc) bool {
	return p.name == "auth" && (strings.HasPrefix(p.title, "dovecot/auth -w") || strings.HasPrefix(p.title, "dovecot/auth-worker"))
}

// processTable checks edge Dovecot's process table: root only for
// rootNames, each with exactly the five capabilities; every other process
// without capabilities; login processes as dovenull with no other group;
// anvil as vmail; the auth socket's group only on auth workers; no uid but
// root, vmail, dovenull and nobody (the health probe).
func processTable(procs []proc) (string, error) {
	var root, logins, workers, anvil int
	for _, p := range procs {
		desc := fmt.Sprintf("process %d (%s, %q) %s", p.pid, p.name, p.title, p.identity())
		switch p.uid {
		case 0:
			if !slices.Contains(rootNames, p.name) {
				return "", fmt.Errorf("%s runs as root", desc)
			}
			if p.capEff != rootCaps {
				return "", fmt.Errorf("%s has CapEff %s, want %s", desc, p.capEff, rootCaps)
			}
			if p.name != "setpriv" {
				root++
			}
		case vmailUID, loginUID, nobodyUID:
			if p.capEff != noCaps {
				return "", fmt.Errorf("%s has CapEff %s, want none", desc, p.capEff)
			}
		default:
			return "", fmt.Errorf("%s runs with an unexpected uid", desc)
		}
		if slices.Contains(p.groups, authGroup) {
			if !isAuthWorker(p) || p.uid != vmailUID {
				return "", fmt.Errorf("%s has the auth socket's group %d", desc, authGroup)
			}
			workers++
		}
		if slices.Contains(loginNames, p.name) {
			if p.uid != loginUID || p.gid != loginUID || !slices.Equal(p.groups, []int{loginUID}) {
				return "", fmt.Errorf("login %s, want %d:%d[%d]", desc, loginUID, loginUID, loginUID)
			}
			logins++
		}
		if p.name == "anvil" {
			if p.uid != vmailUID {
				return "", fmt.Errorf("%s, want anvil as vmail (%d)", desc, vmailUID)
			}
			anvil++
		}
	}
	if logins == 0 || anvil != 1 || root < 2 {
		return "", fmt.Errorf("incomplete edge Dovecot: %d login processes, %d anvil, %d root processes", logins, anvil, root)
	}
	return fmt.Sprintf("root=%d logins=%d auth_workers_with_%d=%d anvil=vmail", root, logins, authGroup, workers), nil
}

// rootPids is the set of root processes other than the health probe's
// launcher.
func rootPids(procs []proc) []int {
	var out []int
	for _, p := range procs {
		if p.uid == 0 && p.name != "setpriv" {
			out = append(out, p.pid)
		}
	}
	slices.Sort(out)
	return out
}

// reach is what one identity reaches (identity-check's JSON line).
type reach struct {
	Identity identity          `json:"identity"`
	Auth     string            `json:"auth"`
	Userdb   string            `json:"userdb"`
	Srv      map[string]string `json:"srv"`
	Conf     string            `json:"conf,omitempty"`
	Key      string            `json:"key,omitempty"`
	API      string            `json:"api,omitempty"`
	// Sockets counts the other sockets in /run/dovecot this identity could
	// connect to; the connections stay open for the whole replay, so a
	// listener that starts a process on connect does it (the root check
	// after the replay).
	Sockets int `json:"sockets"`
}

// identities runs as root inside edge Dovecot (scripts/compose-edge-test.sh,
// test 22; TestEdgeDovecotPrivileges). It checks the process table, then
// replays every live non-root identity (and the agent's, 65532 with group
// 2528, against -api-socket) in a child process with exactly that uid, gid
// and groups, and checks what each reaches. After each replay the root
// processes must be the same.
func identities(s settings) error {
	procs, err := readProcs()
	if err != nil {
		return err
	}
	table, err := processTable(procs)
	if err != nil {
		return err
	}
	roots := rootPids(procs)
	others, err := otherSockets()
	if err != nil {
		return err
	}
	s.sockets = strings.Join(others, ",")
	var srv []string
	seen := map[string]identity{}
	for _, p := range procs {
		if p.name == "imap-login" || p.name == "pop3-login" {
			srv = append(srv, fmt.Sprintf("/run/dovecot/srv.%s/%d", p.name, p.pid))
		}
		if p.uid != 0 && p.uid != nobodyUID {
			seen[p.identity().String()] = p.identity()
		}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	replays := make([]identity, 0, len(keys)+1)
	for _, k := range keys {
		replays = append(replays, seen[k])
	}
	if s.apiSocket != "" {
		replays = append(replays, identity{agentUID, agentUID, []int{apiGroup}})
	}
	report := []string{table}
	for _, id := range replays {
		r, err := replay(s, id, srv)
		if err != nil {
			return err
		}
		if err = judge(s, r); err != nil {
			return err
		}
		after, err := settledRoots(id, roots)
		if err != nil {
			return err
		}
		roots = rootPids(after)
		report = append(report, fmt.Sprintf("%s:sockets=%d,auth=%s,userdb=%s,srv=%s%s%s%s", id, r.Sockets, r.Auth, r.Userdb, srvSummary(r.Srv),
			optional(",conf=", r.Conf), optional(",key=", r.Key), optional(",api=", r.API)))
	}
	fmt.Printf("edge dovecot identities %s srv_sockets=%d\n", strings.Join(report, " "), len(srv))
	return nil
}

func optional(prefix, v string) string {
	if v == "" {
		return ""
	}
	return prefix + v
}

func srvSummary(m map[string]string) string {
	counts := map[string]int{}
	for _, v := range m {
		counts[v]++
	}
	var out []string
	for k, n := range counts {
		out = append(out, fmt.Sprintf("%s*%d", k, n))
	}
	slices.Sort(out)
	return strings.Join(out, "+")
}

// judge applies the expectations of keepia/mail#49, design 5, to one
// identity's reach.
func judge(s settings, r reach) error {
	id := r.Identity
	fail := func(what string) error { return fmt.Errorf("identity %s: %s (%+v)", id, what, r) }
	if id.UID == agentUID {
		if r.API != "200" {
			return fail("the agent's identity cannot reload over the doveadm socket")
		}
		return nil
	}
	if (r.Auth == "connected") != slices.Contains(id.Groups, authGroup) {
		return fail("auth socket reach does not follow group 2526")
	}
	if r.Auth != "connected" && r.Auth != "EACCES" {
		return fail("auth socket refused for another reason")
	}
	for _, v := range r.Srv {
		if v != "EACCES" {
			return fail("reaches a per-pid admin socket")
		}
	}
	if s.apiSocket != "" && r.API != "EACCES" {
		return fail("reaches the doveadm socket")
	}
	switch id.UID {
	case loginUID:
		if r.Userdb == "answered" {
			return fail("a PASS lookup on auth-userdb is answered")
		}
		if r.Conf != "" && r.Conf != "EACCES" || r.Key != "" && r.Key != "EACCES" {
			return fail("reads the agent's files")
		}
	case vmailUID:
		// The positive control of the userdb replay: the LMTP proxy's uid.
		if r.Userdb != "answered" {
			return fail("vmail's PASS lookup on auth-userdb is not answered")
		}
	default:
		return fail("unexpected identity")
	}
	return nil
}

// settledRoots reads the process table after a replay until no root
// process is there that was not before, except the agent's doveadm-server
// and config (its reload, design 6). A service the master starts as root
// drops its privileges itself after exec, so a new vmail process is root for
// a moment; a service that stays root is still there after the bound.
func settledRoots(id identity, roots []int) ([]proc, error) {
	var bad string
	for range 30 {
		after, err := readProcs()
		if err != nil {
			return nil, err
		}
		bad = ""
		for _, p := range after {
			if p.uid != 0 || p.name == "setpriv" || slices.Contains(roots, p.pid) {
				continue
			}
			if id.UID != agentUID || (p.name != "doveadm-server" && p.name != "config") {
				bad = fmt.Sprintf("root process %d (%s) after the replay of %s, before %v", p.pid, p.name, id, roots)
			}
		}
		if bad == "" {
			return after, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil, errors.New(bad)
}

// otherSockets lists every socket under /run/dovecot but the per-pid admin
// sockets, which identity-check checks one by one.
func otherSockets() ([]string, error) {
	var out []string
	err := filepath.WalkDir("/run/dovecot", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() && path != "/run/dovecot" {
				return fs.SkipDir
			}
			return err
		}
		if d.Type()&fs.ModeSocket != 0 && !strings.HasPrefix(path, "/run/dovecot/srv.") {
			out = append(out, path)
		}
		return nil
	})
	return out, err
}

// replay runs identity-check as id in a child process.
func replay(s settings, id identity, srv []string) (reach, error) {
	self, err := os.Executable()
	if err != nil {
		return reach{}, err
	}
	args := []string{"-mode", "identity-check", "-srv", strings.Join(srv, ","), "-sockets", s.sockets, "-agent-dir", s.agentDir, "-user", s.user}
	if s.apiSocket != "" {
		args = append(args, "-api-socket", s.apiSocket, "-api-key", s.apiKey)
	}
	cmd := exec.Command(self, args...) // #nosec G204 -- this binary, fixed arguments
	groups := make([]uint32, len(id.Groups))
	for i, g := range id.Groups {
		groups[i] = uint32(g) // #nosec G115 -- ids from /proc
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(id.UID), Gid: uint32(id.GID), Groups: groups}} // #nosec G115 -- ids from /proc
	cmd.Dir = "/"
	cmd.Env = []string{}
	out, err := cmd.Output()
	if err != nil {
		return reach{}, fmt.Errorf("identity-check as %s: %w", id, err)
	}
	var r reach
	if err = json.Unmarshal(out, &r); err != nil {
		return reach{}, fmt.Errorf("identity-check as %s: %w", id, err)
	}
	if r.Identity.UID != id.UID || r.Identity.GID != id.GID || !slices.Equal(r.Identity.Groups, id.Groups) {
		return reach{}, fmt.Errorf("identity-check ran as %s, want %s", r.Identity, id)
	}
	return r, nil
}

// identityCheck runs as one replayed identity and prints what it reaches.
func identityCheck(s settings) error {
	groups, err := os.Getgroups()
	if err != nil {
		return err
	}
	slices.Sort(groups)
	r := reach{Identity: identity{os.Getuid(), os.Getgid(), groups}, Srv: map[string]string{}}
	if r.Identity.Groups == nil {
		r.Identity.Groups = []int{}
	}
	for _, path := range strings.Split(s.sockets, ",") {
		if path == "" {
			continue
		}
		if c, err := net.DialTimeout("unix", path, 2*time.Second); err == nil {
			defer func() { _ = c.Close() }()
			r.Sockets++
		}
	}
	r.Auth = dial(authSocket)
	r.Userdb = userdbPass(s.user)
	for _, path := range strings.Split(s.srv, ",") {
		if path != "" {
			r.Srv[path] = dial(path)
		}
	}
	if _, err := os.Lstat(s.agentDir); err == nil || !errors.Is(err, syscall.ENOENT) {
		r.Conf = readable(filepath.Join(s.agentDir, "keepia.conf"))
		r.Key = readable(filepath.Join(s.agentDir, "client.key"))
	}
	if s.apiSocket != "" {
		r.API = apiReload(s.apiSocket, s.apiKey)
	}
	return json.NewEncoder(os.Stdout).Encode(r)
}

func errName(err error) string {
	for e, name := range map[syscall.Errno]string{syscall.EACCES: "EACCES", syscall.ENOENT: "ENOENT", syscall.ECONNREFUSED: "ECONNREFUSED", syscall.EPERM: "EPERM"} {
		if errors.Is(err, e) {
			return name
		}
	}
	return "error"
}

func dial(path string) string {
	c, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return errName(err)
	}
	_ = c.Close()
	return "connected"
}

func readable(path string) string {
	f, err := os.Open(path) // #nosec G304 -- a fixed fixture path
	if err != nil {
		return errName(err)
	}
	defer func() { _ = f.Close() }()
	if _, err = f.Read(make([]byte, 1)); err != nil && !errors.Is(err, io.EOF) {
		return errName(err)
	}
	return "readable"
}

// userdbPass sends one PASS lookup (service lmtp, the edge's only lookup)
// on Dovecot's auth-userdb socket and classifies the reply without printing
// it: answered (PASS), or the reply's first word.
func userdbPass(user string) string {
	c, err := net.DialTimeout("unix", "/run/dovecot/auth-userdb", 2*time.Second)
	if err != nil {
		return errName(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err = fmt.Fprintf(c, "VERSION\t1\t0\nPASS\t1\t%s\tservice=lmtp\n", user); err != nil {
		return "write-failed"
	}
	r := bufio.NewReader(c)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return "closed"
		}
		word, rest, _ := strings.Cut(strings.TrimRight(line, "\n"), "\t")
		switch word {
		case "VERSION", "SPID", "CUID", "COOKIE", "DONE", "MECH":
			continue
		case "PASS":
			if strings.HasPrefix(rest, "1\t") || rest == "1" {
				return "answered"
			}
		}
		return "refused-" + strings.ToLower(word)
	}
}

// apiReload sends one reload over the doveadm HTTP unix listener.
func apiReload(path, key string) string {
	client := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", path)
		},
	}}
	req, err := http.NewRequest(http.MethodPost, "http://doveadm/doveadm/v1", strings.NewReader(`[["reload",{},"k49"]]`))
	if err != nil {
		return "error"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "X-Dovecot-API "+key)
	resp, err := client.Do(req)
	if err != nil {
		return errName(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusOK && !strings.Contains(string(body), `"error"`) {
		return "200"
	}
	return strconv.Itoa(resp.StatusCode)
}
