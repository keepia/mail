package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/keepia/mail/internal/testwait"
)

// edgeAdmission is keepia-edge's crypto admission: 2 workers and 8 queued
// verifications (internal/edge/admission.go); a login beyond it is refused
// at once as temporary (queue_full).
const edgeAdmission = 10

// floodPeer stands in for keepia-edge under a login flood: it holds up to
// edgeAdmission verifications until released, refuses every further one at
// once as temporary, and answers LMTP lookups at once.
type floodPeer struct {
	sig     testwait.Signal
	release chan struct{}
	mu      sync.Mutex
	held    int
	refused int
	lookups int
	// abandoned counts held verifications whose client gave up before the
	// release (the Lua client's 15 s request timeout).
	abandoned int
}

func (p *floodPeer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		User     string `json:"user"`
		Protocol string `json:"protocol"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
	response := map[string]any{"version": 1, "verdict": "tempfail", "user": "", "generation": "1"}
	p.mu.Lock()
	switch {
	case body.Protocol == "lmtp":
		p.lookups++
		response["verdict"], response["user"] = "ok", strings.ToLower(body.User)
		response["proxy"] = map[string]any{"host": "s1.store.keepia.internal", "hostip": "172.30.1.2", "port": 20002, "master": "keepia-master", "pass": base64.RawURLEncoding.EncodeToString(make([]byte, 32))}
		p.mu.Unlock()
	case p.held < edgeAdmission:
		p.held++
		p.mu.Unlock()
		p.sig.Notify()
		select {
		case <-p.release:
		case <-r.Context().Done():
			p.mu.Lock()
			p.abandoned++
			p.mu.Unlock()
		}
	default:
		p.refused++
		p.mu.Unlock()
	}
	p.sig.Notify()
	raw, _ := json.Marshal(response)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

func (p *floodPeer) state() (held, refused, lookups, abandoned int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.held, p.refused, p.lookups, p.abandoned
}

// startProductionDovecot runs the pinned Dovecot with the production
// dovecot.conf and keepia.lua at /etc/dovecot, keepia-edge-dovecot's
// Compose limits (256 MiB, pids 128) and the auth socket directory ipc.
func startProductionDovecot(t *testing.T, ipc string, groups ...string) *dovecotProbe {
	t.Helper()
	image := dovecotImage(t)
	etc := t.TempDir()
	if err := os.Chmod(etc, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dovecot.conf", "keepia.lua"} {
		raw, err := os.ReadFile(filepath.Join("../../deploy/edge/dovecot", name))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(etc, name), raw, 0o644); err != nil { // #nosec G306 -- synthetic fixture configuration
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(etc, "keepia-listen.conf"), []byte("listen = 127.0.0.1\n"), 0o644); err != nil { // #nosec G306 -- synthetic fixture configuration
		t.Fatal(err)
	}
	probe := build(t, ".")
	p := &dovecotProbe{t: t, name: fmt.Sprintf("keepia-edge-dovecot-%d-%d", os.Getpid(), time.Now().UnixNano())}
	args := []string{"run", "-d", "--pull", "never", "--name", p.name, "--network", "none", "--cap-drop", "ALL", "--cap-add", "SYS_CHROOT", "--security-opt", "no-new-privileges", "--read-only",
		"--memory", "256m", "--memory-swap", "256m", "--pids-limit", "128", "--user", "1000:1000"}
	for _, g := range groups {
		args = append(args, "--group-add", g)
	}
	must(t, append(args, "--tmpfs", "/run/dovecot:uid=1000,gid=1000,mode=0700,size=16m", "--tmpfs", "/tmp:rw,noexec,nosuid,size=8m,mode=1777", "--tmpfs", "/srv/vmail:rw,noexec,nosuid,size=1m,uid=1000,gid=1000,mode=0700",
		"-v", etc+":/etc/dovecot:ro", "-v", probe+":/probe:ro", "-v", ipc+":/run/keepia-edge-auth:ro", "--entrypoint", "dovecot", image, "-F")...)
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := docker(t, "logs", p.name)
			t.Log(out)
		}
		_, _ = docker(t, "rm", "-f", "-v", p.name)
	})
	waitLog(t, p.name, "starting up")
	return p
}

// TestDovecotLoginFlood is review finding B1 of keepia/mail#46 through the
// production dovecot.conf: password verifications and LMTP lookups share
// Dovecot's auth workers. While a login flood above keepia-edge's admission
// holds every admitted verification, the excess still reaches the edge and
// is refused at once as temporary, and an LMTP lookup is answered: it does
// not wait behind the held verifications. With too few auth workers the
// excess never reaches the edge and the lookup queues inside Dovecot.
func TestDovecotLoginFlood(t *testing.T) {
	dovecotImage(t)
	ipc := t.TempDir()
	if err := os.Chmod(ipc, 0o750); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", filepath.Join(ipc, "auth.sock"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(filepath.Join(ipc, "auth.sock"), 0o660); err != nil {
		t.Fatal(err)
	}
	peer := &floodPeer{release: make(chan struct{})}
	srv := &http.Server{Handler: peer, ReadHeaderTimeout: 2 * time.Second}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	release := sync.OnceFunc(func() { close(peer.release) })
	t.Cleanup(release)
	p := startProductionDovecot(t, ipc, strconv.Itoa(os.Getgid()))
	t.Cleanup(func() {
		if t.Failed() {
			held, refused, lookups, abandoned := peer.state()
			t.Logf("edge saw held %d, refused %d, lookups %d, abandoned %d", held, refused, lookups, abandoned)
		}
	})

	// 20 concurrent logins, each from its own address (Dovecot's auth
	// penalty is per address): 10 are held, 10 are refused.
	const flood = 20
	type result struct {
		code int
		out  string
	}
	results := make(chan result, flood)
	t.Cleanup(func() {
		for t.Failed() {
			select {
			case r := <-results:
				t.Logf("flood login: exit %d: %s", r.code, r.out)
			default:
				return
			}
		}
	})
	var answered atomic.Int32
	for i := range flood {
		go func() {
			out, code := docker(t, "exec", p.name, "doveadm", "auth", "test", "-x", "service=imap", "-x", fmt.Sprintf("rip=10.79.0.%d", i+1), fmt.Sprintf("flood%d@example.test", i), "flood-password")
			results <- result{code, out}
			answered.Add(1)
			peer.sig.Notify()
		}()
	}
	testwait.Until(t, &peer.sig, fmt.Sprintf("%d logins held at the edge and the other %d answered (too few Dovecot auth workers queue the excess inside Dovecot)", edgeAdmission, flood-edgeAdmission), func() bool {
		held, _, _, abandoned := peer.state()
		if abandoned != 0 {
			t.Fatal("held verifications reached the Lua client's request timeout before the other logins were answered: they waited in Dovecot's auth-worker queue")
		}
		return held == edgeAdmission && answered.Load() == flood-edgeAdmission
	})
	// The other logins have returned, as temporary failures, while the
	// admitted ones are still held.
	limit := time.After(testwait.Limit(t))
	var excess []string
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("excess logins: %q", excess)
		}
	})
	for range flood - edgeAdmission {
		select {
		case r := <-results:
			if r.code != 75 {
				t.Fatalf("an excess login during the flood: exit %d, want 75 (temporary failure): %s", r.code, r.out)
			}
			excess = append(excess, r.out)
		case <-limit:
			t.Fatal("excess logins not answered while the admitted ones are held")
		}
	}
	// The LMTP lookup is answered while every admitted verification is held.
	out := p.auth("lookup", "lmtp", "rcpt@example.test", "", 0)
	if f := fields(out); f["port"] != "20002" {
		t.Fatalf("LMTP lookup during the flood: %s", out)
	}
	held, refused, lookups, abandoned := peer.state()
	// Every excess login reached the edge and was refused there; one lost on
	// the way (a client-side error) fails here, with the logins' output.
	if held != edgeAdmission || refused != flood-edgeAdmission || lookups != 1 || abandoned != 0 {
		t.Fatalf("edge saw held %d, refused %d, lookups %d, abandoned %d", held, refused, lookups, abandoned)
	}
	release()
	for range edgeAdmission {
		select {
		case r := <-results:
			if r.code != 75 {
				t.Fatalf("a held login after release: exit %d, want 75: %s", r.code, r.out)
			}
		case <-limit:
			t.Fatal("held logins not answered after release")
		}
	}
	// keepia-edge-dovecot's memory with every auth worker started, against
	// its 256 MiB Compose limit.
	mem := map[string]string{}
	for _, line := range strings.Fields(must(t, "exec", p.name, "/probe", "-mode", "cgroup")) {
		k, v, _ := strings.Cut(line, "=")
		mem[k] = v
	}
	peak, err1 := strconv.ParseInt(mem["memory.peak"], 10, 64)
	maximum, err2 := strconv.ParseInt(mem["memory.max"], 10, 64)
	if err1 != nil || err2 != nil || maximum != 256<<20 || peak <= 0 || peak > maximum*9/10 {
		t.Fatalf("edge Dovecot memory: %v", mem)
	}
	t.Logf("edge Dovecot memory with %d logins in flight: peak %.1f MiB of %d MiB", flood, float64(peak)/(1<<20), maximum>>20)
}
