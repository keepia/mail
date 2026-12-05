package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"sort"
	"time"
)

// identity is the plan's session identity (design 4): the first 16 bytes
// of SHA-256 over the length-prefixed fields (S, pid, user, remote IP).
type identity [16]byte

func newIdentity(start, pid, user, ip string) identity {
	h := sha256.New()
	for _, f := range []string{start, pid, user, ip} {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(f))) //nolint:gosec // fields are short strings
		h.Write(n[:])
		h.Write([]byte(f))
	}
	var id identity
	copy(id[:], h.Sum(nil))
	return id
}

// tracker keeps one sorted snapshot of who identities per reload. A
// changed start token S means Dovecot restarted: the snapshots reset.
type tracker struct {
	start string
	snaps [][]identity
}

// snapshot records the identities alive before a reload.
func (t *tracker) snapshot(start string, ids []identity) {
	if start != t.start {
		t.start, t.snaps = start, nil
	}
	s := slices.Clone(ids)
	sort.Slice(s, func(i, j int) bool { return bytes.Compare(s[i][:], s[j][:]) < 0 })
	t.snaps = append(t.snaps, s)
}

// classify returns the generation of a live session: the index of the
// oldest snapshot that contains its identity, or len(snaps) (the current
// generation) if none does or the start token changed.
func (t *tracker) classify(start string, id identity) int {
	if start != t.start {
		return 0
	}
	for i, s := range t.snaps {
		if _, ok := slices.BinarySearchFunc(s, id, func(a, b identity) int { return bytes.Compare(a[:], b[:]) }); ok {
			return i
		}
	}
	return len(t.snaps)
}

// percentile returns the p-th percentile (nearest rank) in milliseconds.
func percentile(d []time.Duration, p float64) float64 {
	if len(d) == 0 {
		return 0
	}
	s := slices.Clone(d)
	slices.Sort(s)
	rank := int(p/100*float64(len(s))+0.999999) - 1
	rank = max(0, min(rank, len(s)-1))
	return float64(s[rank].Microseconds()) / 1000
}
