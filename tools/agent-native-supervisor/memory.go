package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Native diagnostics sample fixed kernel counters without resetting peaks or
// collecting the child heap. Their small observation cost stays in the cgroup.
type nativeMemorySample struct {
	Current     uint64 `json:"current"`
	Peak        uint64 `json:"peak"`
	Anonymous   uint64 `json:"anon"`
	File        uint64 `json:"file"`
	Shared      uint64 `json:"shmem"`
	Dirty       uint64 `json:"file_dirty"`
	Writeback   uint64 `json:"file_writeback"`
	ChildRSS    uint64 `json:"child_rss"`
	ChildHWM    uint64 `json:"child_hwm"`
	ObserverRSS uint64 `json:"observer_rss"`
}

func nativeMemory(pid int) (nativeMemorySample, error) {
	var s nativeMemorySample
	for name, dst := range map[string]*uint64{"memory.current": &s.Current, "memory.peak": &s.Peak} {
		raw, e := os.ReadFile("/sys/fs/cgroup/" + name) // #nosec G304 -- names are the two compiled cgroup counters above.
		if e != nil {
			return s, fmt.Errorf("native memory counter unavailable")
		}
		*dst, e = strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
		if e != nil {
			return s, fmt.Errorf("native memory counter invalid")
		}
	}
	raw, e := os.ReadFile("/sys/fs/cgroup/memory.stat")
	if e != nil {
		return s, fmt.Errorf("native memory categories unavailable")
	}
	fields := map[string]*uint64{"anon": &s.Anonymous, "file": &s.File, "shmem": &s.Shared, "file_dirty": &s.Dirty, "file_writeback": &s.Writeback}
	seen := 0
	for _, line := range strings.Split(string(raw), "\n") {
		v := strings.Fields(line)
		if len(v) != 2 {
			continue
		}
		if dst := fields[v[0]]; dst != nil {
			*dst, e = strconv.ParseUint(v[1], 10, 64)
			if e != nil {
				return s, fmt.Errorf("native memory category invalid")
			}
			seen++
		}
	}
	if seen != len(fields) {
		return s, fmt.Errorf("native memory category missing")
	}
	// A child can exit between the sample and /proc read. A missing process is
	// represented by zero RSS, never mistaken for the cgroup's measured peak.
	s.ChildRSS, s.ChildHWM = nativeRSS(pid)
	s.ObserverRSS, _ = nativeRSS(os.Getpid())
	return s, nil
}
func nativeRSS(pid int) (rss, hwm uint64) {
	raw, e := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if e != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		v := strings.Fields(line)
		if len(v) != 3 || v[2] != "kB" {
			continue
		}
		n, e := strconv.ParseUint(v[1], 10, 64)
		if e != nil {
			continue
		}
		switch v[0] {
		case "VmRSS:":
			rss = n * 1024
		case "VmHWM:":
			hwm = n * 1024
		}
	}
	return rss, hwm
}

func observeNativeMemory(pid int) func() error {
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		var highest nativeMemorySample
		count := 0
		sample := func() error {
			s, e := nativeMemory(pid)
			if e != nil {
				return e
			}
			count++
			if s.Current > highest.Current {
				highest = s
			}
			return nil
		}
		for {
			if e := sample(); e != nil {
				done <- e
				return
			}
			select {
			case <-stop:
				raw, _ := json.Marshal(highest)
				fmt.Printf("agent native memory: samples=%d highest_current=%s\n", count, raw)
				done <- nil
				return
			case <-ticker.C:
			}
		}
	}()
	var once sync.Once
	var result error
	return func() error { once.Do(func() { close(stop); result = <-done }); return result }
}
