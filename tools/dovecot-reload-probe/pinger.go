package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"
)

func newReader(r io.Reader) *bufio.Reader { return bufio.NewReader(r) }

// pinger sends NOOP in a loop on old sessions while reloads run (M2-CPU)
// and records the latencies.
type pinger struct {
	stop chan struct{}
	wg   sync.WaitGroup
	mu   sync.Mutex
	lat  []time.Duration
	errs []string
	ss   []*session
}

func (d *driver) pingerStart(q request) (reply, error) {
	if d.ping != nil {
		return nil, errors.New("pinger already runs")
	}
	ss := d.selected(q, false)
	ss = ss[:min(len(ss), q.Count)]
	if len(ss) == 0 {
		return nil, errors.New("no session for the pinger")
	}
	p := &pinger{stop: make(chan struct{}), ss: ss}
	for _, s := range ss {
		if s.proto == "imap" {
			if err := s.done(20 * time.Second); err != nil {
				return nil, err
			}
		}
	}
	for _, s := range ss {
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			for {
				select {
				case <-p.stop:
					return
				default:
				}
				start := time.Now()
				var err error
				if s.proto == "imap" {
					_, err = s.imap("NOOP", 30*time.Second)
				} else {
					err = s.pop3("NOOP", 30*time.Second)
				}
				p.mu.Lock()
				if err != nil {
					p.errs = append(p.errs, fmt.Sprintf("%s: %v", s.user, err))
					p.mu.Unlock()
					return
				}
				p.lat = append(p.lat, time.Since(start))
				p.mu.Unlock()
				select {
				case <-p.stop:
					return
				case <-time.After(50 * time.Millisecond):
				}
			}
		}()
	}
	d.ping = p
	return reply{"sessions": len(ss)}, nil
}

func (d *driver) pingerStop() (reply, error) {
	p := d.ping
	if p == nil {
		return nil, errors.New("no pinger")
	}
	d.ping = nil
	close(p.stop)
	p.wg.Wait()
	for _, s := range p.ss {
		if s.proto == "imap" {
			if err := s.idle(20 * time.Second); err != nil {
				p.errs = append(p.errs, fmt.Sprintf("%s: %v", s.user, err))
			}
		}
	}
	r := reply{"noops": len(p.lat), "noop_p50_ms": percentile(p.lat, 50), "noop_p95_ms": percentile(p.lat, 95), "noop_max_ms": percentile(p.lat, 100), "errors": len(p.errs)}
	if len(p.errs) > 0 {
		r["first_errors"] = p.errs[:min(len(p.errs), 10)]
		return r, fmt.Errorf("%d pinger errors", len(p.errs))
	}
	return r, nil
}

// lagRun measures how long after a login the session appears in who, while
// the script holds the store gate paused (a delayed store-gate connect).
type lagRun struct {
	user            string
	t0              time.Time
	ok, who         time.Duration
	okSeen, whoSeen bool
	loginErr        string
	whoBeforeOK     bool
	polls           int
	done            chan struct{}
	stopWho         chan struct{}
	whoDone         chan struct{}
	mu              sync.Mutex
	s               *session
}

func (d *driver) lagStart(ctx context.Context, q request) (reply, error) {
	if d.lag != nil || len(q.Users) != 1 {
		return nil, errors.New("lag-start needs one user and no running lag")
	}
	l := &lagRun{user: q.Users[0], t0: time.Now(), done: make(chan struct{}), stopWho: make(chan struct{}), whoDone: make(chan struct{})}
	a, _ := d.addr("edge", 993)
	go func() {
		defer close(l.done)
		s, err := d.tlsEdge.openIMAP(context.WithoutCancel(ctx), a, true, l.user, d.pass)
		l.mu.Lock()
		defer l.mu.Unlock()
		if err != nil {
			l.loginErr = err.Error()
			return
		}
		l.ok, l.okSeen, l.s = time.Since(l.t0), true, s
	}()
	go func() {
		defer close(l.whoDone)
		for {
			rows, err := d.who(context.WithoutCancel(ctx), "edge")
			l.mu.Lock()
			l.polls++
			l.mu.Unlock()
			if err == nil && slices.ContainsFunc(rows, func(r whoRow) bool { return r["username"] == l.user }) {
				l.mu.Lock()
				l.who, l.whoSeen = time.Since(l.t0), true
				l.whoBeforeOK = !l.okSeen
				l.mu.Unlock()
				return
			}
			select {
			case <-l.stopWho:
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()
	d.lag = l
	return reply{"started": l.user}, nil
}

func (d *driver) lagFinish(ctx context.Context) (reply, error) {
	l := d.lag
	if l == nil {
		return nil, errors.New("no lag run")
	}
	d.lag = nil
	t := time.NewTimer(120 * time.Second)
	defer t.Stop()
	select {
	case <-l.done:
	case <-t.C:
		close(l.stopWho)
		return nil, errors.New("login did not finish")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case <-l.whoDone:
	case <-t.C:
		close(l.stopWho)
		<-l.whoDone
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	r := reply{"user": l.user, "login_ok_seconds": l.ok.Seconds(), "who_seconds": l.who.Seconds(), "who_seen": l.whoSeen,
		"who_before_login_ok": l.whoBeforeOK, "login_error": l.loginErr}
	if l.okSeen && l.whoSeen {
		r["registration_lag_after_ok_seconds"] = (l.who - l.ok).Seconds()
	}
	if l.s != nil {
		l.s.logout()
	}
	if !l.okSeen || !l.whoSeen {
		return r, errors.New("login or who registration not observed")
	}
	return r, nil
}

// lagPolls waits until the who poller has polled q.Count more times (a
// count of observations while the store gate is held, not a time).
func (d *driver) lagPolls(ctx context.Context, q request) (reply, error) {
	l := d.lag
	if l == nil {
		return nil, errors.New("no lag run")
	}
	l.mu.Lock()
	want := l.polls + q.Count
	l.mu.Unlock()
	deadline := time.Now().Add(60 * time.Second)
	for {
		l.mu.Lock()
		n, seen, ok := l.polls, l.whoSeen, l.okSeen
		l.mu.Unlock()
		if n >= want || seen {
			return reply{"polls": n, "who_seen": seen, "login_ok": ok}, nil
		}
		if time.Now().After(deadline) {
			return nil, errors.New("who poller stalled")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}
