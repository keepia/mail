package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/keepia/mail/internal/desiredstate"
	"github.com/keepia/mail/internal/dovecotapi"
	"github.com/keepia/mail/internal/dovecotset"
	"github.com/keepia/mail/internal/privatefile"
	"github.com/keepia/mail/internal/testwait"
)

// TestDovecotApplyNative is one phase of scripts/dovecot-apply-test.sh
// (keepia/mail#40, part 4a) against real edge and store Dovecots: the
// agent's Dovecot step with the real doveadm HTTP client and the real
// greeting probe, its journal and material on the fixture's volumes. Each
// phase is a new Agent (an agent restart); the script starts, restarts and
// signals the Dovecots between phases. Skipped unless the script runs it.
//
//	KEEPIA_DOVECOT_APPLY_PHASE  the phase (below)
//	KEEPIA_APPLY_STATE          the fixture's state directory (journal, material)
//	KEEPIA_EDGE_IMAP, KEEPIA_STORE_IMAP  the Dovecots' plain IMAP addresses
//	KEEPIA_APPLY_PASSWORD       the fixture users' edge password
//	KEEPIA_APPLY_MASTER         the store master user's password
func TestDovecotApplyNative(t *testing.T) {
	phase := os.Getenv("KEEPIA_DOVECOT_APPLY_PHASE")
	if phase == "" {
		t.Skip("run by scripts/dovecot-apply-test.sh")
	}
	n := newNative(t)
	switch phase {
	case "migrate-write": // N9 and the first half of N1
		n.flat()
		for _, v := range []Volume{EdgeDovecot, StoreDovecot} {
			must(t, n.step(v, "m1"))
			if r := n.rec(v); r.Phase != PhasePointerWritten || n.a.DovecotStatus(v).Code != DovecotPending {
				t.Fatalf("%s before Dovecot: %+v %+v", v, r, n.a.DovecotStatus(v))
			}
			n.noFlat(v)
		}
		n.users("a@example.test", "b@example.test")
	case "first": // N1: observed without a reload
		for _, v := range []Volume{EdgeDovecot, StoreDovecot} {
			must(t, n.step(v, "m1"))
			n.observed(v, 1)
		}
		n.reloads(0)
	case "data-only": // N3
		marker := n.rec(StoreDovecot).Marker
		n.users("a@example.test", "b@example.test", "c@example.test")
		for _, v := range []Volume{EdgeDovecot, StoreDovecot} {
			must(t, n.step(v, "m1"))
			n.observed(v, 1)
		}
		n.reloads(0)
		if n.rec(StoreDovecot).Marker != marker {
			t.Fatal("a data-only G changed the store marker")
		}
		n.storeMaster("c@example.test", true)
		n.storeLogin("c@example.test", "", false)
	case "crypt": // N8: mail_crypt with the agent's PKCS#8 pair
		c := n.dial(StoreDovecot)
		if r := c.cmd("AUTHENTICATE PLAIN " + base64.StdEncoding.EncodeToString([]byte("a@example.test\x00master\x00"+n.master))); !strings.HasPrefix(r, "a OK") {
			t.Fatal(r)
		}
		msg := "Subject: crypt\r\n\r\nplaintext-marker-40\r\n"
		_, err := fmt.Fprintf(c.c, "a APPEND INBOX {%d}\r\n", len(msg))
		must(t, err)
		if l := c.line(); !strings.HasPrefix(l, "+") {
			t.Fatal(l)
		}
		_, err = fmt.Fprintf(c.c, "%s\r\n", msg)
		must(t, err)
		for {
			l := c.line()
			if strings.HasPrefix(l, "a ") {
				if !strings.HasPrefix(l, "a OK") {
					t.Fatal(l)
				}
				break
			}
		}
		if r := c.cmd("SELECT INBOX"); !strings.HasPrefix(r, "a OK") {
			t.Fatal(r)
		}
		_, err = fmt.Fprint(c.c, "a FETCH 1 BODY[TEXT]\r\n")
		must(t, err)
		seen := false
		for {
			l := c.line()
			seen = seen || strings.Contains(l, "plaintext-marker-40")
			if strings.HasPrefix(l, "a ") {
				break
			}
		}
		if !seen {
			t.Fatal("IMAP did not return the plaintext")
		}
		c.logout()
	case "deferral": // N4
		s := n.edgeSession("a@example.test")
		must(t, n.step(EdgeDovecot, "m2")) // a current session does not defer
		n.observed(EdgeDovecot, 2)
		n.reloads(1)
		before := n.pointer(EdgeDovecot)
		must(t, n.step(EdgeDovecot, "m3")) // now it is old
		if st := n.a.DovecotStatus(EdgeDovecot); st.Code != DovecotDeferred || !bytes.Equal(n.pointer(EdgeDovecot), before) {
			t.Fatalf("an old-generation session did not defer: %+v", st)
		}
		n.reloads(1)
		s.logout()
		n.untilNoOld()
		must(t, n.step(EdgeDovecot, "m3"))
		n.observed(EdgeDovecot, 3)
		n.reloads(2)
	case "refused": // N5
		for _, v := range []Volume{EdgeDovecot, StoreDovecot} {
			p, before := n.rec(v), n.pointer(v)
			n.a.hook = func(hv Volume, step string) error {
				if hv == v && step == PhasePointerWritten {
					name := "client.pem"
					if v == StoreDovecot {
						name = "mail-crypt-public.pem"
					}
					return n.removeFromSet(v, n.rec(v).Set, name)
				}
				return nil
			}
			must(t, n.step(v, "bad-"+string(v)))
			r := n.rec(v)
			if r.Phase != PhaseObserved || r.Set != p.Set || r.FailedSet == 0 || !bytes.Equal(n.pointer(v), before) || n.a.DovecotStatus(v).Code != DovecotApplyFailed {
				t.Fatalf("%s: refused set not rolled back by the pointer: %+v %+v", v, r, n.a.DovecotStatus(v))
			}
		}
		n.reloads(2)
	case "key-running": // N7, lost while the agent runs
		key := n.pointerKey(StoreDovecot)
		must(t, n.step(StoreDovecot, "m4"))
		n.observed(StoreDovecot, 0)
		must(t, os.Remove(filepath.Join(n.dir(StoreDovecot), "keepia.conf")))
		must(t, n.step(StoreDovecot, "m5"))
		n.observed(StoreDovecot, 0)
		if n.pointerKey(StoreDovecot) != key {
			t.Fatal("a new key while one was held in memory")
		}
	case "key-down": // N7, lost while the agent is down
		key := n.pointerKey(StoreDovecot)
		must(t, os.Remove(filepath.Join(n.dir(StoreDovecot), "keepia.conf")))
		n.restart()
		must(t, n.step(StoreDovecot, "m6"))
		if n.pointerKey(StoreDovecot) == key || n.a.DovecotStatus(StoreDovecot).Healthy || n.rec(StoreDovecot).Phase == PhaseObserved {
			t.Fatalf("lost key not loud: %+v %+v", n.rec(StoreDovecot), n.a.DovecotStatus(StoreDovecot))
		}
	case "key-after-restart": // N7, after the Dovecot restart
		must(t, n.step(StoreDovecot, "m6"))
		n.observed(StoreDovecot, 0)
	case "anvil-baseline": // N11: journals the baseline, prints anvil's pid
		must(t, n.step(EdgeDovecot, "m7"))
		n.observed(EdgeDovecot, 0)
		r := n.rec(EdgeDovecot)
		if r.AnvilPID == 0 {
			t.Fatal("no anvil baseline")
		}
		must(t, os.WriteFile(filepath.Join(n.state, "anvil.pid"), []byte(strconv.Itoa(r.AnvilPID)), 0o600))
	case "anvil-restarted": // N11, after the fixture killed anvil
		before := n.pointer(EdgeDovecot)
		must(t, n.step(EdgeDovecot, "m8"))
		st := n.a.DovecotStatus(EdgeDovecot)
		if st.Cause != causeAnvilRestarted || st.Healthy || !bytes.Equal(n.pointer(EdgeDovecot), before) {
			t.Fatalf("anvil restart not seen across an agent restart: %+v", st)
		}
		n.reloads(0)
	default:
		t.Fatalf("unknown phase %q", phase)
	}
}

type native struct {
	t      *testing.T
	state  string
	a      *Agent
	j      *Journal
	n      atomic.Int64
	skew   atomic.Int64
	ips    map[Volume]netip.Addr
	pass   string
	master string
}

func newNative(t *testing.T) *native {
	n := &native{t: t, state: os.Getenv("KEEPIA_APPLY_STATE"), pass: os.Getenv("KEEPIA_APPLY_PASSWORD"), master: os.Getenv("KEEPIA_APPLY_MASTER"), ips: map[Volume]netip.Addr{}}
	for v, env := range map[Volume]string{EdgeDovecot: "KEEPIA_EDGE_IMAP", StoreDovecot: "KEEPIA_STORE_IMAP"} {
		ip, err := netip.ParseAddr(os.Getenv(env))
		must(t, err)
		n.ips[v] = ip
	}
	n.restart()
	return n
}

func (n *native) dir(v Volume) string { return "/var/lib/keepia/" + string(v) }

// restart is an agent restart: memory is lost, the journal reopened.
func (n *native) restart() {
	if n.j != nil {
		_ = n.j.Close()
	}
	jdir := filepath.Join(n.state, "journal")
	if err := os.Mkdir(jdir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		n.t.Fatal(err)
	}
	j, err := OpenJournal(jdir, strings.Repeat("ab", 16), 1)
	must(n.t, err)
	if s := j.State(); s.HighestGeneration < 1000 {
		s.HighestGeneration = 1000
		must(n.t, j.Update(s))
	}
	n.j = j
	cfg := Config{Volumes: map[Volume]string{EdgeDovecot: n.dir(EdgeDovecot), StoreDovecot: n.dir(StoreDovecot)}, DovecotIMAP: n.ips,
		DovecotAPI: map[Volume]string{EdgeDovecot: "/run/keepia/edge-dovecot-api/doveadm.sock", StoreDovecot: "/run/keepia/store-dovecot-api/doveadm.sock"}}
	// The clock runs ahead by skew: a phase with two reloads skips the
	// 60 s spacing (TestApplyReloadSpacing proves it) without waiting.
	n.a = &Agent{cfg: cfg, journal: j, now: func() time.Time { return time.Now().Add(time.Duration(n.skew.Load())) }, opt: Options{Log: slog.New(slog.NewTextHandler(os.Stderr, nil))}}
	n.a.opt.DovecotAPI = func(v Volume, key string) (DovecotAPI, error) {
		role := dovecotapi.Edge
		if v == StoreDovecot {
			role = dovecotapi.Store
		}
		c, err := dovecotapi.New(cfg.DovecotAPI[v], key, role)
		if err != nil {
			return nil, err
		}
		return countingAPI{c, &n.n}, nil
	}
	n.t.Cleanup(func() { _ = j.Close() })
}

// countingAPI counts Reload calls.
type countingAPI struct {
	*dovecotapi.Client
	n *atomic.Int64
}

func (c countingAPI) Reload(ctx context.Context) error { c.n.Add(1); return c.Client.Reload(ctx) }

func (n *native) reloads(want int64) {
	n.t.Helper()
	if got := n.n.Load(); got != want {
		n.t.Fatalf("%d reloads, want %d", got, want)
	}
}

func (n *native) rec(v Volume) DovecotProgress { return n.a.journal.State().Dovecot[v] }

func (n *native) pointer(v Volume) []byte {
	raw, err := os.ReadFile(filepath.Join(n.dir(v), "keepia.conf"))
	must(n.t, err)
	return raw
}

func (n *native) pointerKey(v Volume) string {
	p, err := dovecotset.ParsePointer(dovecotRole(v), n.pointer(v))
	must(n.t, err)
	return p.APIKey
}

// observed: the record is observed, the pointer names it and Dovecot greets
// with its marker. set 0 skips the set number.
func (n *native) observed(v Volume, set uint64) {
	n.t.Helper()
	r := n.rec(v)
	p, err := dovecotset.ParsePointer(dovecotRole(v), n.pointer(v))
	must(n.t, err)
	g, err := n.a.greeting(context.Background(), v)
	if err != nil || r.Phase != PhaseObserved || p.Marker != r.Marker || g.Marker != r.Marker || (set != 0 && r.Set != set) || n.a.DovecotStatus(v).Code != DovecotApplied {
		n.t.Fatalf("%s not observed at set %d: %+v, pointer %d, greeting %+v (%v), status %+v", v, set, r, p.Set, g, err, n.a.DovecotStatus(v))
	}
}

// material returns the named material, made once and kept in the state
// directory so that every phase sees the same bytes.
func (n *native) material(v Volume, name string) (dovecotset.Material, dovecotset.Trust) {
	n.t.Helper()
	now := time.Now()
	if v == StoreDovecot {
		path := filepath.Join(n.state, "store-"+name+".pem")
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			m := storeSet(n.t)
			raw = append(append([]byte{}, m.CryptPrivatePEM...), m.CryptPublicPEM...)
			must(n.t, os.WriteFile(path, raw, 0o600))
		} else {
			must(n.t, err)
		}
		i := bytes.Index(raw, []byte("-----BEGIN PUBLIC KEY-----"))
		return dovecotset.Material{Role: dovecotset.Store, CryptPrivatePEM: raw[:i], CryptPublicPEM: raw[i:]}, dovecotset.Trust{Now: now}
	}
	ca := func(file string) *testPair {
		path := filepath.Join(n.state, file)
		if raw, err := os.ReadFile(path); err == nil {
			return parsePair(n.t, raw)
		}
		p := issueTest(n.t, file, nil, now)
		must(n.t, os.WriteFile(path, pairPEM(n.t, p), 0o600))
		return p
	}
	pki := edgePKI{client: ca("store-client.pem"), service: ca("service.pem")}
	path := filepath.Join(n.state, "edge-"+name+".pem")
	var leaf *testPair
	if raw, err := os.ReadFile(path); err == nil {
		leaf = parsePair(n.t, raw)
	} else {
		leaf = issueTest(n.t, "edge-dovecot", pki.client, now)
		must(n.t, os.WriteFile(path, pairPEM(n.t, leaf), 0o600))
	}
	c := &candidate{edgeLeaf: leaf.cert, edgeKey: leaf.key, trust: []heldTrust{{Name: "service", Anchor: pki.service.cert.Raw}, {Name: "store-client", Anchor: pki.client.cert.Raw}}}
	must(n.t, c.buildEdgeSet(now))
	return *c.edgeSet, c.edgeTrust
}

func pairPEM(t testing.TB, p *testPair) []byte {
	key, err := keyPEM(p.key)
	must(t, err)
	return append(key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: p.cert.Raw})...)
}

func parsePair(t testing.TB, raw []byte) *testPair {
	kb, rest := pem.Decode(raw)
	cb, _ := pem.Decode(rest)
	if kb == nil || cb == nil {
		t.Fatal("bad fixture pair")
	}
	k, err := x509.ParsePKCS8PrivateKey(kb.Bytes)
	must(t, err)
	c, err := x509.ParseCertificate(cb.Bytes)
	must(t, err)
	return &testPair{c, k.(*ecdsa.PrivateKey)}
}

func (n *native) step(v Volume, name string) error {
	n.skew.Add(int64(reloadSpacing + time.Second))
	m, tr := n.material(v, name)
	return n.a.dovecotStep(context.Background(), v, m, tr, n.a.journal.State().HighestGeneration, nil)
}

// flat writes main's flat files into both volumes (N9).
func (n *native) flat() {
	for _, v := range []Volume{EdgeDovecot, StoreDovecot} {
		d, err := privatefile.OpenDovecot(n.dir(v))
		must(n.t, err)
		names := map[string][]byte{"trust.pem": []byte("flat\n"), "keepia.conf": dovecotsetOldRendering(v)}
		if v == EdgeDovecot {
			names["client.pem"] = []byte("flat\n")
		} else {
			names["mail-crypt-private.pem"], names["mail-crypt-public.pem"] = []byte("flat\n"), []byte("flat\n")
		}
		for name, raw := range names {
			must(n.t, d.Write(name, raw, 0o440))
		}
		_ = d.Close()
	}
}

// dovecotsetOldRendering is main's flat keepia.conf of the role.
func dovecotsetOldRendering(v Volume) []byte {
	if v == EdgeDovecot {
		return []byte("# Agent material interface; service activation is incomplete.\nssl_client_cert_file = /var/lib/keepia/edge-dovecot/client.pem\nssl_client_key_file = /var/lib/keepia/edge-dovecot/client.pem\nssl_client_ca_file = /var/lib/keepia/edge-dovecot/trust.pem\n")
	}
	return []byte("# Agent material interface; full mail policy belongs to role configuration.\nmail_uid = 1000\nmail_gid = 1000\n")
}

func (n *native) noFlat(v Volume) {
	for _, name := range []string{"trust.pem", "client.pem", "mail-crypt-private.pem", "mail-crypt-public.pem"} {
		if _, err := os.Lstat(filepath.Join(n.dir(v), name)); !errors.Is(err, os.ErrNotExist) {
			n.t.Fatalf("%s: flat %s left", v, name)
		}
	}
}

// users writes the store's users and master files as the agent does.
func (n *native) users(addresses ...string) {
	d, err := privatefile.OpenDovecot(n.dir(StoreDovecot))
	must(n.t, err)
	defer func() { _ = d.Close() }()
	var b []byte
	for i, a := range addresses {
		b = userLine(b, desiredstate.User{ID: int64(i + 1), Address: a, Quota: 1 << 20})
	}
	must(n.t, d.Write("users", b, 0o440))
	must(n.t, d.Write("master", []byte("master:{PLAIN}"+n.master+"\n"), 0o440))
}

func (n *native) removeFromSet(v Volume, set uint64, name string) error {
	path := filepath.Join(n.dir(v), "sets", strconv.FormatUint(set, 10), name)
	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return err
	}
	if err := os.Chmod(filepath.Dir(path), info.Mode().Perm()|0o200); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return os.Chmod(filepath.Dir(path), info.Mode().Perm())
}

// imapConn is one plain IMAP session.
type imapConn struct {
	t testing.TB
	c net.Conn
	r *bufio.Reader
}

func (n *native) dial(v Volume) *imapConn {
	c, err := net.DialTimeout("tcp", netip.AddrPortFrom(n.ips[v], 143).String(), testwait.Limit(n.t))
	must(n.t, err)
	ic := &imapConn{n.t, c, bufio.NewReader(c)}
	_ = c.SetDeadline(time.Now().Add(testwait.Limit(n.t)))
	ic.line() // greeting
	return ic
}

func (c *imapConn) line() string {
	l, err := c.r.ReadString('\n')
	must(c.t, err)
	return l
}

// cmd sends one tagged command and returns the tagged reply.
func (c *imapConn) cmd(s string) string {
	_, err := fmt.Fprintf(c.c, "a %s\r\n", s)
	must(c.t, err)
	for {
		if l := c.line(); strings.HasPrefix(l, "a ") {
			return l
		}
	}
}

func (c *imapConn) logout() {
	c.cmd("LOGOUT")
	if _, err := c.r.ReadString(0); err == nil {
		c.t.Fatal("data after LOGOUT")
	}
	_ = c.c.Close()
}

func (n *native) edgeSession(user string) *imapConn {
	c := n.dial(EdgeDovecot)
	if r := c.cmd(fmt.Sprintf("LOGIN %q %q", user, n.pass)); !strings.HasPrefix(r, "a OK") {
		n.t.Fatalf("edge login %s: %s", user, r)
	}
	return c
}

// storeMaster logs in as user with the master user (SASL PLAIN authzid),
// as the edge proxy does.
func (n *native) storeMaster(user string, ok bool) {
	n.t.Helper()
	c := n.dial(StoreDovecot)
	defer func() { _ = c.c.Close() }()
	r := c.cmd("AUTHENTICATE PLAIN " + base64.StdEncoding.EncodeToString([]byte(user+"\x00master\x00"+n.master)))
	if strings.HasPrefix(r, "a OK") != ok {
		n.t.Fatalf("store master login %s: %s, want ok=%v", user, r, ok)
	}
}

func (n *native) storeLogin(user, pass string, ok bool) {
	n.t.Helper()
	c := n.dial(StoreDovecot)
	defer func() { _ = c.c.Close() }()
	r := c.cmd(fmt.Sprintf("LOGIN %q %q", user, pass))
	if strings.HasPrefix(r, "a OK") != ok {
		n.t.Fatalf("store login %s: %s, want ok=%v", user, r, ok)
	}
}

// untilNoOld waits until edge Dovecot lists no old-generation session: the
// login process reports the closed session to anvil after the proxy closed
// the connection (logout reads to EOF first).
func (n *native) untilNoOld() {
	n.t.Helper()
	deadline := time.Now().Add(testwait.Limit(n.t))
	for {
		api, err := n.a.dovecotAPI(EdgeDovecot, n.pointerKey(EdgeDovecot))
		must(n.t, err)
		p := &apply{a: n.a, v: EdgeDovecot, api: api}
		st, err := p.classifySessions(context.Background())
		if err == nil && st.old == 0 {
			return
		}
		if time.Now().After(deadline) {
			n.t.Fatalf("old session still listed: %+v %v", st, err)
		}
		// No sleep: each round is one who and one processStatus request.
	}
}
