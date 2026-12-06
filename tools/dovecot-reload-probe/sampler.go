package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// sampler reads one container's cgroup v2 files every 10 ms and keeps the
// maxima of the current window. It runs in the target's PID namespace, so
// the PIDs of cgroup.procs are those of /proc.
type sampler struct {
	dir string

	mu       sync.Mutex
	maxMem   int64
	maxPids  int64
	samples  int
	marks    []uint64 // boot-relative clock ticks of each reload mark
	readErrs int
}

// sharedNames are the processes that serve every generation (Q2 table:
// master, log, anvil, stats, tini).
var sharedNames = map[string]bool{"dovecot": true, "log": true, "anvil": true, "stats": true, "tini": true}

func newSampler(root, container string) (*sampler, error) {
	if len(container) != 64 {
		return nil, errors.New("-container must be a full container ID")
	}
	var found string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil //nolint:nilerr // an unreadable entry is skipped; the search fails if nothing matches
		}
		if strings.Count(strings.TrimPrefix(p, root), "/") > 4 {
			return filepath.SkipDir
		}
		if strings.Contains(d.Name(), container) {
			found = p
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if found == "" {
		return nil, errors.New("container cgroup not found")
	}
	fmt.Println("cgroup", strings.TrimPrefix(found, root))
	return &sampler{dir: found}, nil
}

func (m *sampler) readInt(name string) (int64, error) {
	b, err := os.ReadFile(filepath.Join(m.dir, name)) //nolint:gosec // a fixed cgroup file name
	if err != nil {
		return 0, err
	}
	s := strings.TrimSpace(string(b))
	if s == "max" {
		return -1, nil
	}
	return strconv.ParseInt(s, 10, 64)
}

func (m *sampler) readKV(name string) map[string]int64 {
	out := map[string]int64{}
	b, err := os.ReadFile(filepath.Join(m.dir, name)) //nolint:gosec // a fixed cgroup file name
	if err != nil {
		return out
	}
	return parseKV(b)
}

func parseKV(b []byte) map[string]int64 {
	out := map[string]int64{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 {
			if v, err := strconv.ParseInt(f[1], 10, 64); err == nil {
				out[f[0]] = v
			}
		}
	}
	return out
}

func (m *sampler) run(ctx context.Context) {
	t := time.NewTicker(10 * time.Millisecond)
	defer t.Stop()
	for {
		mem, err1 := m.readInt("memory.current")
		pids, err2 := m.readInt("pids.current")
		m.mu.Lock()
		if err1 != nil || err2 != nil {
			m.readErrs++
		} else {
			m.maxMem = max(m.maxMem, mem)
			m.maxPids = max(m.maxPids, pids)
			m.samples++
		}
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// proc is one process of the container.
type proc struct {
	PID   int    `json:"pid"`
	Name  string `json:"name"`
	Gen   int    `json:"gen"`
	RSSkB int64  `json:"rss_kb"`
	start uint64
}

// procName turns a Dovecot process title into its service name:
// "dovecot/imap-login [..]" → "imap-login", "dovecot/auth -w" →
// "auth-worker", "/usr/sbin/dovecot -F" → "dovecot".
func procName(cmdline []byte) string {
	args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
	first := strings.Fields(args[0])
	if len(first) == 0 {
		return ""
	}
	name := first[0]
	if rest, ok := strings.CutPrefix(name, "dovecot/"); ok {
		// Auth workers run as "dovecot/auth -w".
		if rest == "auth" && slices.Contains(args[1:], "-w") {
			return "auth-worker"
		}
		return rest
	}
	return filepath.Base(name)
}

// startTicks reads field 22 of /proc/<pid>/stat.
func startTicks(stat []byte) (uint64, error) {
	i := bytes.LastIndexByte(stat, ')')
	if i < 0 {
		return 0, errors.New("stat without comm")
	}
	f := strings.Fields(string(stat[i+1:]))
	if len(f) < 20 {
		return 0, errors.New("short stat")
	}
	return strconv.ParseUint(f[19], 10, 64)
}

// genOf returns the generation of a process started at ticks: the number of
// marks at or before its start.
func genOf(marks []uint64, ticks uint64) int {
	return sort.Search(len(marks), func(i int) bool { return marks[i] > ticks })
}

func (m *sampler) procs() ([]proc, error) {
	b, err := os.ReadFile(filepath.Join(m.dir, "cgroup.procs"))
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	marks := append([]uint64(nil), m.marks...)
	m.mu.Unlock()
	var out []proc
	for _, f := range strings.Fields(string(b)) {
		pid, err := strconv.Atoi(f)
		if err != nil || pid <= 0 {
			continue
		}
		cmd, err1 := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		stat, err2 := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err1 != nil || err2 != nil {
			continue // ended meanwhile
		}
		st, err := startTicks(stat)
		if err != nil {
			continue
		}
		p := proc{PID: pid, Name: procName(cmd), start: st}
		p.Gen = genOf(marks, st)
		if status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid)); err == nil {
			p.RSSkB = parseKV(bytes.ReplaceAll(status, []byte(":"), nil))["VmRSS"]
		}
		out = append(out, p)
	}
	return out, nil
}

// uptimeTicks is now in the clock of /proc/<pid>/stat (USER_HZ = 100).
func uptimeTicks() (uint64, error) {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0, err
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0, errors.New("empty uptime")
	}
	v, err := strconv.ParseFloat(f[0], 64)
	return uint64(v * 100), err
}

// summary groups processes by generation and service name. Shared
// processes are listed under "shared".
func summary(ps []proc) map[string]map[string]int {
	out := map[string]map[string]int{}
	for _, p := range ps {
		k := strconv.Itoa(p.Gen)
		if sharedNames[p.Name] {
			k = "shared"
		}
		if out[k] == nil {
			out[k] = map[string]int{}
		}
		out[k][p.Name]++
	}
	return out
}

func (m *sampler) snapshot() (reply, error) {
	r := reply{}
	for _, n := range []string{"memory.current", "memory.peak", "memory.max", "pids.current", "pids.peak", "pids.max"} {
		if v, err := m.readInt(n); err == nil {
			r[n] = v
		}
	}
	r["memory.events"] = m.readKV("memory.events")
	r["pids.events"] = m.readKV("pids.events")
	r["cpu.stat"] = m.readKV("cpu.stat")
	// What the memory is: anonymous, page cache, kernel, socket buffers.
	ms := m.readKV("memory.stat")
	r["memory.stat"] = map[string]int64{"anon": ms["anon"], "file": ms["file"], "kernel": ms["kernel"], "sock": ms["sock"], "shmem": ms["shmem"]}
	r["cpu.max"] = strings.TrimSpace(func() string { b, _ := os.ReadFile(filepath.Join(m.dir, "cpu.max")); return string(b) }())
	ps, err := m.procs()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	r["window_max_memory"] = m.maxMem
	r["window_max_pids"] = m.maxPids
	r["samples"] = m.samples
	r["read_errors"] = m.readErrs
	r["generation"] = len(m.marks)
	m.mu.Unlock()
	r["processes"] = ps
	r["by_generation"] = summary(ps)
	return r, nil
}

func (m *sampler) handle(ctx context.Context, q request) (reply, error) {
	switch q.Cmd {
	case "snapshot":
		return m.snapshot()
	case "window":
		cur, err1 := m.readInt("memory.current")
		pids, err2 := m.readInt("pids.current")
		if err1 != nil || err2 != nil {
			return nil, errors.New("cgroup unreadable")
		}
		m.mu.Lock()
		m.maxMem, m.maxPids, m.samples = cur, pids, 0
		m.mu.Unlock()
		return reply{}, nil
	case "mark":
		t, err := uptimeTicks()
		if err != nil {
			return nil, err
		}
		m.mu.Lock()
		m.marks = append(m.marks, t)
		g := len(m.marks)
		m.mu.Unlock()
		return reply{"generation": g}, nil
	case "reset-marks":
		m.mu.Lock()
		m.marks = nil
		m.mu.Unlock()
		return reply{}, nil
	case "wait-pids":
		// Waits for a state of the cgroup (pids.current at most q.Max).
		deadline := time.Now().Add(time.Duration(q.Timeout * float64(time.Second)))
		start := time.Now()
		for {
			v, err := m.readInt("pids.current")
			if err == nil && v <= int64(q.Max) {
				return reply{"pids.current": v, "seconds": time.Since(start).Seconds()}, nil
			}
			if time.Now().After(deadline) {
				ps, _ := m.procs()
				return reply{"pids.current": v, "processes": ps, "by_generation": summary(ps)}, fmt.Errorf("pids.current %d never reached %d", v, q.Max)
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(20 * time.Millisecond):
			}
		}
	case "wait-gen-started":
		// Waits until a non-shared process of generation q.Gen runs: the
		// reload has started the new generation.
		deadline := time.Now().Add(time.Duration(q.Timeout * float64(time.Second)))
		start := time.Now()
		for {
			ps, err := m.procs()
			if err == nil && slices.ContainsFunc(ps, func(p proc) bool { return p.Gen == q.Gen && !sharedNames[p.Name] }) {
				return reply{"seconds": time.Since(start).Seconds(), "by_generation": summary(ps)}, nil
			}
			if time.Now().After(deadline) {
				return nil, fmt.Errorf("generation %d never started", q.Gen)
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(10 * time.Millisecond):
			}
		}
	case "wait-gen-gone":
		// Waits until no non-shared process of generation q.Gen is left.
		deadline := time.Now().Add(time.Duration(q.Timeout * float64(time.Second)))
		start := time.Now()
		for {
			ps, err := m.procs()
			left := 0
			if err == nil {
				for _, p := range ps {
					if p.Gen == q.Gen && !sharedNames[p.Name] {
						left++
					}
				}
			}
			if err == nil && left == 0 {
				return reply{"seconds": time.Since(start).Seconds()}, nil
			}
			if time.Now().After(deadline) {
				return reply{"processes": ps, "by_generation": summary(ps)}, fmt.Errorf("generation %d keeps %d processes", q.Gen, left)
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	return nil, fmt.Errorf("unknown sampler command %q", q.Cmd)
}
