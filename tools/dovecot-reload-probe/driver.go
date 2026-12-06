package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// driver holds the fixture's sessions and answers control commands. All
// traffic goes to the edge Dovecot (proxied IMAP/POP3 over TLS, LMTP,
// greetings, doveadm) or to the store Dovecot (greetings, doveadm, direct
// logins of case M3d).
type driver struct {
	s        settings
	pass     string
	key      string
	tlsEdge  dialer
	sessions map[int]*session
	nextID   int
	lmtp     map[string][]*lmtpConn
	trackers map[string]*tracker
	starts   map[string]string
	reloadAt map[string]time.Time
	ping     *pinger
	lag      *lagRun
}

func newDriver(s settings) (*driver, error) {
	read := func(name string) (string, error) {
		b, err := os.ReadFile(filepath.Join(s.state, name)) //nolint:gosec // a fixed name in the fixture's state volume
		return strings.TrimSpace(string(b)), err
	}
	pass, err := read("password")
	if err != nil {
		return nil, err
	}
	key, err := read("api.key")
	if err != nil {
		return nil, err
	}
	ca, err := os.ReadFile(filepath.Join(s.state, "public-ca.pem"))
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, errors.New("no public test CA")
	}
	if net.ParseIP(s.edge) == nil || net.ParseIP(s.store) == nil {
		return nil, errors.New("-edge and -store must be IP literals")
	}
	return &driver{s: s, pass: pass, key: key,
		tlsEdge:  dialer{tlsConfig: &tls.Config{RootCAs: roots, ServerName: publicName, MinVersion: tls.VersionTLS12}},
		sessions: map[int]*session{}, lmtp: map[string][]*lmtpConn{},
		trackers: map[string]*tracker{"edge": {}, "store": {}}, starts: map[string]string{}, reloadAt: map[string]time.Time{}}, nil
}

func (d *driver) addr(target string, port int) (string, error) {
	switch target {
	case "edge":
		return net.JoinHostPort(d.s.edge, strconv.Itoa(port)), nil
	case "store":
		return net.JoinHostPort(d.s.store, strconv.Itoa(port)), nil
	}
	return "", fmt.Errorf("unknown target %q", target)
}

// genFor is the ground-truth generation of a session opened now: the
// number of reloads of that Dovecot since its current start.
func (d *driver) genFor(target, start string) int {
	t := d.trackers[target]
	if start != t.start {
		return 0
	}
	return len(t.snaps)
}

// currentStart reads S from a fresh greeting of the target.
func (d *driver) currentStart(ctx context.Context, target string) (string, error) {
	a, _ := d.addr(target, 143)
	deadline := time.Now().Add(30 * time.Second)
	for {
		g, err := greetingOf(ctx, a)
		if err == nil && g.S != "" {
			d.starts[target] = g.S
			return g.S, nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("%s greeting has no start token (%w %q)", target, err, g.Raw)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// selected returns the live sessions matching the request's group, proto
// and users (each filter only if set), in id order.
func (d *driver) selected(q request, includeStalled bool) []*session {
	var out []*session
	for _, s := range d.sessions {
		if q.Group != "" && s.group != q.Group {
			continue
		}
		if q.Proto != "" && s.proto != q.Proto {
			continue
		}
		if len(q.Users) > 0 && !slices.Contains(q.Users, s.user) {
			continue
		}
		s.mu.Lock()
		stalled := s.stalled
		s.mu.Unlock()
		if stalled && !includeStalled {
			continue
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b *session) int { return a.id - b.id })
	return out
}

// parallel runs f on every item with at most n at a time.
func parallel[T any](items []T, n int, f func(T)) {
	sem := make(chan struct{}, n)
	var wg sync.WaitGroup
	for _, it := range items {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			f(it)
		}()
	}
	wg.Wait()
}

type failure struct {
	ID    int    `json:"id"`
	User  string `json:"user"`
	Group string `json:"group"`
	Err   string `json:"err"`
}

func (d *driver) handle(ctx context.Context, q request) (reply, error) {
	switch q.Cmd {
	case "open":
		return d.open(ctx, q)
	case "check":
		return d.check(q)
	case "close":
		ss := d.selected(q, true)
		for _, s := range ss {
			s.logout()
			delete(d.sessions, s.id)
		}
		return reply{"closed": len(ss)}, nil
	case "count":
		live, ended := 0, 0
		for _, s := range d.selected(q, true) {
			if e, _ := s.ended(); e {
				ended++
			} else {
				live++
			}
		}
		return reply{"live": live, "ended": ended}, nil
	case "stall":
		return d.stall(q)
	case "greeting":
		a, err := d.addr(q.Target, 143)
		if err != nil {
			return nil, err
		}
		g, err := greetingOf(ctx, a)
		return reply{"t": g.T, "s": g.S, "waiting": g.Waiting, "raw": g.Raw}, err
	case "marker":
		return d.marker(ctx, q)
	case "reload":
		return d.reload(ctx, q)
	case "api":
		return d.api(ctx, q)
	case "who":
		rows, err := d.who(ctx, q.Target)
		cols := map[string]bool{}
		services := map[string]int{}
		for _, r := range rows {
			for k := range r {
				cols[k] = true
			}
			services[r["service"]]++
		}
		pids := map[string]bool{}
		users := map[string]bool{}
		for _, r := range rows {
			pids[r["pid"]] = true
			users[r["username"]] = true
		}
		return reply{"rows": len(rows), "columns": cols, "services": services, "pids": pids, "users": users, "sample": rows[:min(len(rows), 3)]}, err
	case "kick":
		res, err := doveadmCall(ctx, mustAddr(d.addr(q.Target, 8080)), d.key, "proxyKick", map[string]any{"mask": q.Users})
		return reply{"status": res.Status, "kind": res.Kind, "data": res.Data}, err
	case "kick-check":
		return d.kickCheck(ctx, q)
	case "kick-gen":
		return d.kickGen(ctx, q)
	case "lmtp-hold":
		return d.lmtpHold(ctx, q)
	case "lmtp-finish":
		return d.lmtpFinish(q)
	case "n5":
		return d.n5(ctx, q)
	case "seed":
		return d.seed(ctx, q)
	case "newconn":
		return d.newconn(ctx, q)
	case "login":
		return d.login(ctx, q)
	case "pinger-start":
		return d.pingerStart(q)
	case "pinger-stop":
		return d.pingerStop()
	case "classify":
		return d.classify(ctx, q)
	case "wait-ended":
		return d.waitEnded(ctx, q)
	case "settle":
		at, ok := d.reloadAt[q.Target]
		if !ok {
			return nil, errors.New("no reload to settle after")
		}
		wait := time.Until(at.Add(time.Duration(q.Hold * float64(time.Second))))
		if wait > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
			}
		}
		return reply{"since_reload": time.Since(at).Seconds()}, nil
	case "lag-start":
		return d.lagStart(ctx, q)
	case "lag-polls":
		return d.lagPolls(ctx, q)
	case "lag-finish":
		return d.lagFinish(ctx)
	}
	return nil, fmt.Errorf("unknown driver command %q", q.Cmd)
}

func mustAddr(a string, _ error) string { return a }

func (d *driver) open(ctx context.Context, q request) (reply, error) {
	port := map[string]int{"imap": 993, "pop3": 995}[q.Proto]
	if port == 0 || q.Group == "" {
		return nil, errors.New("open needs proto imap or pop3 and a group")
	}
	addr, err := d.addr("edge", port)
	if err != nil {
		return nil, err
	}
	storeStart, err := d.currentStart(ctx, "store")
	if err != nil {
		return nil, err
	}
	storeGen := d.genFor("store", storeStart)
	var mu sync.Mutex
	var fails []failure
	var opened []*session
	// q.Max: logins at once (default 16). q.Count: plain TCP connections
	// to the same port, shuffled in between the logins and closed at the
	// end, so that the logins spread over as many login processes as a
	// generation that served the whole workload has (M2).
	width := 16
	if q.Max > 0 {
		width = q.Max
	}
	items := slices.Clone(q.Users)
	for range q.Count {
		items = append(items, "")
	}
	rand.Shuffle(len(items), func(i, j int) { items[i], items[j] = items[j], items[i] }) //nolint:gosec // an order, not a secret
	var fillers []net.Conn
	var fillErrs int
	defer func() {
		for _, c := range fillers {
			_ = c.Close()
		}
	}()
	parallel(items, width, func(u string) {
		if u == "" {
			var nd net.Dialer
			dctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			c, err := nd.DialContext(dctx, "tcp", addr)
			cancel()
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				fillErrs++
				return
			}
			fillers = append(fillers, c)
			return
		}
		var s *session
		var err error
		if q.Proto == "imap" {
			s, err = d.tlsEdge.openIMAP(ctx, addr, true, u, d.pass)
		} else {
			s, err = d.tlsEdge.openPOP3(ctx, addr, true, u, d.pass)
		}
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			fails = append(fails, failure{User: u, Group: q.Group, Err: err.Error()})
			return
		}
		opened = append(opened, s)
	})
	gens := map[int]int{}
	for _, s := range opened {
		d.nextID++
		s.id, s.group = d.nextID, q.Group
		s.gen = d.genFor("edge", s.greet.S)
		s.storeGen = storeGen
		d.sessions[s.id] = s
		gens[s.gen]++
	}
	if len(fails) > 0 {
		return reply{"opened": len(opened), "failures": fails[:min(len(fails), 20)], "failed": len(fails)}, fmt.Errorf("%d of %d sessions did not open", len(fails), len(q.Users))
	}
	if fillErrs > 0 {
		return reply{"opened": len(opened), "filler_errors": fillErrs}, fmt.Errorf("%d of %d filler connections failed", fillErrs, q.Count)
	}
	return reply{"opened": len(opened), "fillers": len(fillers), "edge_generations": gens, "store_generation": storeGen}, nil
}

func (d *driver) check(q request) (reply, error) {
	ss := d.selected(q, false)
	var mu sync.Mutex
	var fails []failure
	var lat []time.Duration
	parallel(ss, 64, func(s *session) {
		l, err := s.check(20 * time.Second)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			fails = append(fails, failure{ID: s.id, User: s.user, Group: s.group, Err: err.Error()})
			return
		}
		lat = append(lat, l)
	})
	extra := 0
	for _, s := range ss {
		s.mu.Lock()
		extra += len(s.extra)
		s.mu.Unlock()
	}
	r := reply{"checked": len(ss), "failed": len(fails), "noop_p50_ms": percentile(lat, 50), "noop_p95_ms": percentile(lat, 95), "noop_max_ms": percentile(lat, 100), "unexpected_lines": extra}
	if len(fails) > 0 {
		slices.SortFunc(fails, func(a, b failure) int { return a.ID - b.ID })
		r["failures"] = fails[:min(len(fails), 20)]
		return r, fmt.Errorf("%d of %d sessions failed the check", len(fails), len(ss))
	}
	if len(ss) == 0 && q.Count >= 0 {
		return r, errors.New("no session selected")
	}
	return r, nil
}

func (d *driver) stall(q request) (reply, error) {
	q.Proto = "imap"
	n := 0
	for _, s := range d.selected(q, false) {
		if err := s.done(20 * time.Second); err != nil {
			return nil, fmt.Errorf("stall %s: %w", s.user, err)
		}
		s.mu.Lock()
		s.stalled = true
		s.mu.Unlock()
		s.tag++
		if _, err := fmt.Fprintf(s.conn, "p%d FETCH 1 BODY[]\r\n", s.tag); err != nil {
			return nil, err
		}
		n++
	}
	return reply{"stalled": n}, nil
}

func (d *driver) marker(ctx context.Context, q request) (reply, error) {
	a, err := d.addr(q.Target, 143)
	if err != nil {
		return nil, err
	}
	timeout := time.Duration(q.Timeout * float64(time.Second))
	start := time.Now()
	deadline := start.Add(timeout)
	waiting, attempts := 0, 0
	var last greeting
	for {
		attempts++
		g, err := greetingOf(ctx, a)
		if err == nil {
			last = g
			if g.Waiting {
				waiting++
			} else if g.T == q.Marker {
				d.starts[q.Target] = g.S
				r := reply{"t": g.T, "s": g.S, "attempts": attempts, "waiting_greetings": waiting, "seconds": time.Since(start).Seconds()}
				if at, ok := d.reloadAt[q.Target]; ok {
					r["since_reload"] = time.Since(at).Seconds()
				}
				return r, nil
			}
		}
		if time.Now().After(deadline) {
			return reply{"last": last.Raw, "last_t": last.T, "attempts": attempts}, fmt.Errorf("%s never greeted with marker %s", q.Target, q.Marker)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (d *driver) who(ctx context.Context, target string) ([]whoRow, error) {
	a, err := d.addr(target, 8080)
	if err != nil {
		return nil, err
	}
	res, err := doveadmCall(ctx, a, d.key, "who", map[string]any{"separateConnections": true})
	if err != nil {
		return nil, err
	}
	if res.Kind != "doveadmResponse" {
		return nil, fmt.Errorf("who: %s %s", res.Kind, res.Data)
	}
	return parseWho(res.Data)
}

func (d *driver) identities(start string, rows []whoRow) []identity {
	ids := make([]identity, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, newIdentity(start, r["pid"], r["username"], r["ip"]))
	}
	return ids
}

// reload snapshots the session identities (design 4) and then reloads
// through the doveadm HTTP API.
func (d *driver) reload(ctx context.Context, q request) (reply, error) {
	a, err := d.addr(q.Target, 8080)
	if err != nil {
		return nil, err
	}
	start, err := d.currentStart(ctx, q.Target)
	if err != nil {
		return nil, err
	}
	rows, err := d.who(ctx, q.Target)
	if err != nil {
		return nil, err
	}
	d.trackers[q.Target].snapshot(start, d.identities(start, rows))
	at := time.Now()
	res, err := doveadmCall(ctx, a, d.key, "reload", nil)
	if err != nil {
		return nil, err
	}
	d.reloadAt[q.Target] = at
	r := reply{"status": res.Status, "kind": res.Kind, "snapshot_rows": len(rows), "generation": len(d.trackers[q.Target].snaps)}
	if res.Kind != "doveadmResponse" {
		return r, fmt.Errorf("reload answered %s %s", res.Kind, res.Data)
	}
	return r, nil
}

func (d *driver) api(ctx context.Context, q request) (reply, error) {
	a, err := d.addr(q.Target, 8080)
	if err != nil {
		return nil, err
	}
	key := map[string]string{"good": d.key, "wrong": "wrong-" + d.key, "none": ""}[q.Key]
	if q.Key != "none" && key == "" {
		return nil, errors.New("key must be good, wrong or none")
	}
	var params map[string]any
	if q.Body != "" {
		if err := json.Unmarshal([]byte(q.Body), &params); err != nil {
			return nil, err
		}
	}
	if q.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(q.Timeout*float64(time.Second)))
		defer cancel()
	}
	start := time.Now()
	res, err := doveadmCallConn(ctx, a, key, q.Name, params, q.KeepAlive)
	r := reply{"status": res.Status, "kind": res.Kind, "data": res.Data, "seconds": time.Since(start).Seconds()}
	if err != nil {
		r["transport_error"] = err.Error()
	}
	return r, nil
}

// kickCheck waits until every session of the kicked users has ended and
// then checks that every other session lives. Flip makes the probe wrongly
// expect one kicked user's sessions to survive (counter-proof).
func (d *driver) kickCheck(ctx context.Context, q request) (reply, error) {
	kicked := slices.Clone(q.Users)
	if q.Flip && len(kicked) > 0 {
		kicked = kicked[1:]
	}
	deadline := time.Now().Add(time.Duration(q.Timeout * float64(time.Second)))
	var ends []map[string]any
	for _, s := range d.selected(request{Users: kicked}, true) {
		for {
			e, why := s.ended()
			if e {
				ends = append(ends, map[string]any{"user": s.user, "gen": s.gen, "end": why})
				break
			}
			if time.Now().After(deadline) {
				return reply{"ended": ends}, fmt.Errorf("kicked session of %s (generation %d) still open", s.user, s.gen)
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	var others []*session
	for _, s := range d.selected(request{Group: q.Group}, false) {
		if !slices.Contains(kicked, s.user) {
			others = append(others, s)
		}
	}
	var mu sync.Mutex
	var fails []failure
	parallel(others, 64, func(s *session) {
		if _, err := s.check(20 * time.Second); err != nil {
			mu.Lock()
			fails = append(fails, failure{ID: s.id, User: s.user, Group: s.group, Err: err.Error()})
			mu.Unlock()
		}
	})
	for _, s := range d.selected(request{Users: kicked}, true) {
		delete(d.sessions, s.id)
		s.close()
	}
	r := reply{"ended": ends, "survivors_checked": len(others), "survivors_failed": len(fails)}
	if len(fails) > 0 {
		r["failures"] = fails[:min(len(fails), 20)]
		return r, fmt.Errorf("%d sessions expected to survive the kick did not", len(fails))
	}
	return r, nil
}

func (d *driver) lmtpHold(ctx context.Context, q request) (reply, error) {
	a, _ := d.addr("edge", 24)
	for _, u := range q.Users {
		l, g, err := dialLMTP(ctx, a, 30*time.Second)
		if err != nil {
			return reply{"greeting": g}, err
		}
		if err = l.begin([]string{u}); err != nil {
			l.quit()
			return nil, fmt.Errorf("hold %s: %w", u, err)
		}
		d.lmtp[q.Name] = append(d.lmtp[q.Name], l)
	}
	return reply{"held": len(d.lmtp[q.Name])}, nil
}

func (d *driver) lmtpFinish(q request) (reply, error) {
	held := d.lmtp[q.Name]
	delete(d.lmtp, q.Name)
	var codes []string
	var first error
	for _, l := range held {
		c, err := l.finish(1, 256)
		codes = append(codes, c...)
		if err != nil && first == nil {
			first = err
		}
		l.quit()
	}
	if len(held) == 0 {
		first = errors.New("no held transaction")
	}
	return reply{"codes": codes}, first
}

// n5 holds q.Count LMTP transactions (the edge LMTP process_limit), opens
// one more connection and records what a client such as Postfix sees:
// whether the connection is accepted and when the greeting arrives, first
// while all processes are busy, then after one transaction completes.
func (d *driver) n5(ctx context.Context, q request) (reply, error) {
	if len(q.Users) < q.Count+1 {
		return nil, errors.New("n5 needs count+1 users")
	}
	if _, err := d.lmtpHold(ctx, request{Name: "n5", Users: q.Users[:q.Count]}); err != nil {
		return nil, err
	}
	a, _ := d.addr("edge", 24)
	var nd net.Dialer
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	c, err := nd.DialContext(dctx, "tcp", a)
	cancel()
	r := reply{"held": q.Count}
	if err != nil {
		r["extra_connect"] = "refused: " + err.Error()
		_, _ = d.lmtpFinish(request{Name: "n5"})
		return r, nil //nolint:nilerr // a refused extra connection is an observation, not a probe error
	}
	r["extra_connect"] = "accepted"
	extra := &lmtpConn{c: c, r: newReader(c)}
	got := make(chan string, 1)
	t0 := time.Now()
	go func() {
		g, err := extra.reply(time.Duration(q.Timeout*float64(time.Second)) + 60*time.Second)
		if err != nil {
			g = "error: " + err.Error()
		}
		got <- g
	}()
	select {
	case g := <-got:
		r["greeting_while_full"] = g
		r["greeting_while_full_seconds"] = time.Since(t0).Seconds()
		_, _ = d.lmtpFinish(request{Name: "n5"})
		_ = c.Close()
		return r, nil
	case <-time.After(time.Duration(q.Timeout * float64(time.Second))):
		r["greeting_while_full"] = fmt.Sprintf("none within %.0f s", q.Timeout)
	}
	// Free one process: the waiting connection must then be greeted.
	held := d.lmtp["n5"]
	codes, err := held[0].finish(1, 256)
	held[0].quit()
	d.lmtp["n5"] = held[1:]
	r["released"] = codes
	t1 := time.Now()
	g := <-got
	r["greeting_after_release"] = g
	r["greeting_after_release_seconds"] = time.Since(t1).Seconds()
	r["greeting_total_seconds"] = time.Since(t0).Seconds()
	extra.quit()
	if _, ferr := d.lmtpFinish(request{Name: "n5"}); ferr != nil && err == nil {
		err = ferr
	}
	if !strings.HasPrefix(g, "220 ") && err == nil {
		err = fmt.Errorf("waiting LMTP connection got %q", g)
	}
	return r, err
}

func (d *driver) seed(ctx context.Context, q request) (reply, error) {
	a, _ := d.addr("edge", 24)
	size := max(q.Size, 256)
	n := 0
	for i := 0; i < len(q.Users); i += 50 {
		batch := q.Users[i:min(i+50, len(q.Users))]
		l, _, err := dialLMTP(ctx, a, 30*time.Second)
		if err != nil {
			return nil, err
		}
		if err = l.begin(batch); err != nil {
			l.quit()
			return nil, err
		}
		if _, err = l.finish(len(batch), size); err != nil {
			l.quit()
			return nil, err
		}
		l.quit()
		n += len(batch)
	}
	return reply{"delivered": n}, nil
}

func (d *driver) newconn(ctx context.Context, q request) (reply, error) {
	port := map[string]int{"imap": 993, "pop3": 995}[q.Proto]
	a, _ := d.addr("edge", port)
	c, leaf, err := d.tlsEdge.dial(ctx, a, true)
	r := reply{"leaf": leaf}
	if err != nil {
		r["tls"] = err.Error()
		return r, fmt.Errorf("TLS to %s: %w", a, err)
	}
	_ = c.Close()
	if q.Name != "" {
		want, err := leafFile(filepath.Join(d.s.state, q.Name))
		if err != nil {
			return r, err
		}
		q.Leaf = want
	}
	if q.Leaf != "" && leaf != q.Leaf {
		return r, fmt.Errorf("leaf %s, want %s", leaf, q.Leaf)
	}
	if len(q.Users) == 0 {
		return r, nil
	}
	var s *session
	if q.Proto == "imap" {
		s, err = d.tlsEdge.openIMAP(ctx, a, true, q.Users[0], d.pass)
	} else {
		s, err = d.tlsEdge.openPOP3(ctx, a, true, q.Users[0], d.pass)
	}
	if err != nil {
		r["login"] = err.Error()
		return r, err
	}
	r["login"] = "ok"
	r["greeting_t"], r["greeting_s"] = s.greet.T, s.greet.S
	s.logout()
	return r, nil
}

// login tries one direct plain IMAP login at the store (case M3d).
func (d *driver) login(ctx context.Context, q request) (reply, error) {
	a, _ := d.addr("store", 143)
	c, _, err := dialer{}.dial(ctx, a, false)
	if err != nil {
		return nil, err
	}
	s := newSession(c, "imap")
	defer s.close()
	if _, err = s.next(time.Now().Add(10 * time.Second)); err != nil {
		return nil, err
	}
	line, err := s.imap(fmt.Sprintf("LOGIN %q %q", q.Users[0], q.Password), 20*time.Second)
	result := "OK"
	if err != nil {
		result = line
		if result == "" {
			result = err.Error()
		}
	}
	s.logout()
	return reply{"result": result}, nil
}

// classify compares the plan's generation classification (design 4) with
// the generation each session was opened in. Flip misattributes one
// session (counter-proof).
func (d *driver) classify(ctx context.Context, q request) (reply, error) {
	start, err := d.currentStart(ctx, q.Target)
	if err != nil {
		return nil, err
	}
	rows, err := d.who(ctx, q.Target)
	if err != nil {
		return nil, err
	}
	byUser := map[string][]*session{}
	for _, s := range d.sessions {
		if e, _ := s.ended(); !e {
			byUser[s.user] = append(byUser[s.user], s)
		}
	}
	t := d.trackers[q.Target]
	checked, wrong := 0, 0
	perGen := map[int]int{}
	var mismatches []string
	flipped := false
	for _, r := range rows {
		ss := byUser[r["username"]]
		if len(ss) != 1 {
			continue // only users with exactly one live session have a known truth
		}
		want := ss[0].gen
		if q.Target == "store" {
			want = ss[0].storeGen
		}
		id := newIdentity(start, r["pid"], r["username"], r["ip"])
		if q.Flip && !flipped && want < len(t.snaps) {
			id = newIdentity(start, r["pid"]+"0", r["username"], r["ip"])
			flipped = true
		}
		got := t.classify(start, id)
		checked++
		perGen[got]++
		if got != want {
			wrong++
			if len(mismatches) < 10 {
				mismatches = append(mismatches, fmt.Sprintf("%s pid %s: classified %d, opened in %d", r["username"], r["pid"], got, want))
			}
		}
	}
	res := reply{"rows": len(rows), "checked": checked, "wrong": wrong, "per_generation": perGen, "snapshots": len(t.snaps), "mismatches": mismatches}
	if checked == 0 {
		return res, errors.New("no session to classify")
	}
	if wrong > 0 {
		return res, fmt.Errorf("%d of %d sessions misclassified", wrong, checked)
	}
	return res, nil
}

// leafFile is the SHA-256 of the first certificate in a PEM file.
func leafFile(path string) (string, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // a certificate path the fixture script passes
	if err != nil {
		return "", err
	}
	b, _ := pem.Decode(raw)
	if b == nil {
		return "", errors.New("no PEM block in " + path)
	}
	h := sha256.Sum256(b.Bytes)
	return hex.EncodeToString(h[:]), nil
}

// waitEnded waits until every session of the group has ended (case M1's
// counter-proof with shutdown_clients = yes) and reports when, counted from
// the target's last reload.
func (d *driver) waitEnded(ctx context.Context, q request) (reply, error) {
	ss := d.selected(request{Group: q.Group}, true)
	if len(ss) == 0 {
		return nil, errors.New("no session in the group")
	}
	at := d.reloadAt[q.Target]
	deadline := time.Now().Add(time.Duration(q.Timeout * float64(time.Second)))
	var latest time.Duration
	var reasons []string
	for _, s := range ss {
		for {
			e, why := s.ended()
			if e {
				s.mu.Lock()
				end := s.endAt
				s.mu.Unlock()
				latest = max(latest, end.Sub(at))
				if len(reasons) < 4 {
					reasons = append(reasons, s.proto+" "+why)
				}
				break
			}
			if time.Now().After(deadline) {
				return reply{"reasons": reasons}, fmt.Errorf("session of %s still open", s.user)
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	for _, s := range ss {
		delete(d.sessions, s.id)
		s.close()
	}
	return reply{"ended": len(ss), "latest_after_reload_seconds": latest.Seconds(), "reasons": reasons}, nil
}

// kickGen kicks, with proxyKick in batches of 50 usernames, every user
// whose edge session the classification (design 4) puts in generation
// q.Gen: the agent's kick-then-reload rule (maintainer, #2, 2026-12-06).
// proxyKick is by username, so it also ends that user's sessions in other
// generations; the fixture's users have one session each. The reply lists
// the kicked users by the protocol of the driver's session.
func (d *driver) kickGen(ctx context.Context, q request) (reply, error) {
	start, err := d.currentStart(ctx, "edge")
	if err != nil {
		return nil, err
	}
	rows, err := d.who(ctx, "edge")
	if err != nil {
		return nil, err
	}
	t := d.trackers["edge"]
	set := map[string]bool{}
	for _, r := range rows {
		if t.classify(start, newIdentity(start, r["pid"], r["username"], r["ip"])) == q.Gen {
			set[r["username"]] = true
		}
	}
	users := make([]string, 0, len(set))
	for u := range set {
		users = append(users, u)
	}
	slices.Sort(users)
	a, err := d.addr("edge", 8080)
	if err != nil {
		return nil, err
	}
	batches := 0
	for i := 0; i < len(users); i += 50 {
		res, err := doveadmCall(ctx, a, d.key, "proxyKick", map[string]any{"mask": users[i:min(i+50, len(users))]})
		if err != nil {
			return nil, err
		}
		if res.Kind != "doveadmResponse" {
			return reply{"kind": res.Kind, "data": res.Data}, fmt.Errorf("proxyKick answered %s", res.Kind)
		}
		batches++
	}
	byProto := map[string][]string{"imap": {}, "pop3": {}}
	for _, s := range d.sessions {
		if set[s.user] {
			byProto[s.proto] = append(byProto[s.proto], s.user)
		}
	}
	for _, l := range byProto {
		slices.Sort(l)
	}
	return reply{"kicked": len(users), "batches": batches, "who_rows": len(rows), "imap": byProto["imap"], "pop3": byProto["pop3"]}, nil
}
