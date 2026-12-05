package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestDovecotWorkload is the edge pair under load (keepia/mail#35): the real
// keepia-edge (384 MiB, 2 CPUs, pids 128) with a replica of production-cost
// Argon2id hashes, and the pinned Dovecot with the production dovecot.conf
// in edge-dovecot's limits (256 MiB, pids 128, group 2526). For 30 s, 40
// real IMAP connections log in and stay open (an imap-login process each),
// a distributed login flood of 16 concurrent clients (Dovecot's auth worker
// limit; each from its own address, half with a wrong password) runs, and
// LMTP sessions time RCPT, the edge's lookup through the auth workers the
// flood keeps busy. It requires: every RCPT answered without a temporary
// lookup failure and within 1 s; the flood's logins verified or refused at
// the edge, with queue_full there; every IMAP connection still open after
// the hold; both memory peaks at most 90 % of their limits; no OOM,
// restart or exit.
func TestDovecotWorkload(t *testing.T) {
	e := startEdgeService(t)
	e.load("1", "-argon2id")
	p := startProductionDovecot(t, e.authVol, "2526")
	counters := e.counters()
	before := counters.read()
	const hold = 30 * time.Second

	type result struct {
		out  string
		code int
	}
	imap, lmtp := make(chan result, 1), make(chan result, 1)
	go func() {
		out, code := docker(t, "exec", p.name, "/probe", "-mode", "imap-hold", "-count", "40", "-hold", (hold + 5*time.Second).String(), "-user", "one@example.test", "-password-b64", "c2hvcnQ=")
		imap <- result{out, code}
	}()
	go func() {
		out, code := docker(t, "exec", p.name, "/probe", "-mode", "lmtp-latency", "-hold", hold.String(), "-user", "one@example.test")
		lmtp <- result{out, code}
	}()
	var ok, failed, tempfail atomic.Int64
	var other sync.Map
	var wg sync.WaitGroup
	start := time.Now()
	for i := range 16 {
		wg.Go(func() {
			pw := "short"
			if i%2 == 1 {
				pw = "wrong-password"
			}
			for n := 0; time.Since(start) < hold; n++ {
				out, code := docker(t, "exec", p.name, "doveadm", "auth", "test", "-x", "service=imap", "-x", fmt.Sprintf("rip=10.81.%d.%d", i, n%250+1), "one@example.test", pw)
				switch {
				case code == 0 && pw == "short":
					ok.Add(1)
				case code == 77 && pw != "short":
					failed.Add(1)
				case code == 75:
					tempfail.Add(1)
				default:
					other.Store(fmt.Sprintf("client %d exit %d", i, code), out)
				}
			}
		})
	}
	wg.Wait()
	elapsed := time.Since(start)
	l := <-lmtp
	im := <-imap
	delta := counterDelta(before, counters.read())
	dovecotPeak, dovecotMax := cgroupOf(t, p.name)
	edgePeak, edgeMax := cgroupOf(t, e.name)
	logins := ok.Load() + failed.Load()
	line := fmt.Sprintf("dovecot_workload elapsed=%s logins=%d logins_per_s=%.2f ok=%d failed=%d tempfail=%d edge_queue_full=%d edge_auth_requests=%d dovecot_peak_mib=%.1f dovecot_limit_mib=%d edge_peak_mib=%.1f edge_limit_mib=%d %s %s",
		elapsed.Round(time.Millisecond), logins, float64(logins)/elapsed.Seconds(), ok.Load(), failed.Load(), tempfail.Load(), delta.QueueFull, delta.AuthRequests,
		float64(dovecotPeak)/(1<<20), dovecotMax>>20, float64(edgePeak)/(1<<20), edgeMax>>20, strings.TrimSpace(l.out), strings.TrimSpace(im.out))
	t.Log(line)
	other.Range(func(k, v any) bool {
		t.Errorf("flood login %s: %s", k, v)
		return true
	})
	if l.code != 0 || im.code != 0 {
		t.Fatalf("LMTP exit %d, IMAP hold exit %d: %s", l.code, im.code, line)
	}
	m := regexp.MustCompile(`lmtp_latency probes=(\d+) max=(\S+) `).FindStringSubmatch(l.out)
	if m == nil {
		t.Fatalf("no LMTP result: %s", l.out)
	}
	maximum, err := time.ParseDuration(m[2])
	if probes, _ := strconv.Atoi(m[1]); err != nil || probes < 10 || maximum > time.Second {
		t.Errorf("LMTP RCPT during the workload: %s", line)
	}
	if ok.Load() == 0 || failed.Load() == 0 || delta.QueueFull == 0 {
		t.Errorf("the flood did not reach the edge's admission: %s", line)
	}
	if dovecotMax != 256<<20 || dovecotPeak <= 0 || dovecotPeak > dovecotMax*9/10 || edgeMax != 384<<20 || edgePeak <= 0 || edgePeak > edgeMax*9/10 {
		t.Errorf("memory: %s", line)
	}
	e.checkNoRestart()
	if got := must(t, "inspect", "--format", "{{.State.OOMKilled}} {{.RestartCount}} {{.State.Running}}", p.name); got != "false 0 true" {
		t.Errorf("edge Dovecot OOM, restart or exit: %s", got)
	}
}

// cgroupOf reads a container's memory peak and limit with the probe.
func cgroupOf(t *testing.T, name string) (peak, limit int64) {
	t.Helper()
	mem := map[string]string{}
	for _, line := range strings.Fields(must(t, "exec", name, "/probe", "-mode", "cgroup")) {
		k, v, _ := strings.Cut(line, "=")
		mem[k] = v
	}
	peak, _ = strconv.ParseInt(mem["memory.peak"], 10, 64)
	limit, _ = strconv.ParseInt(mem["memory.max"], 10, 64)
	return peak, limit
}
