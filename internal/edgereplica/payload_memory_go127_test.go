//go:build go1.27 && !race

package edgereplica

import (
	"encoding/json"
	"fmt"
	"runtime"
	"testing"
)

// Allocation accounting excludes race instrumentation, whose reflection checks
// add allocations unrelated to the production representation.
// Exercise the complete consumer path, including the owned envelope payload,
// decoded rows, signed material and lookup indexes, at the mailbox limit.
func TestReplicaMaximumMailboxDecodeMemory(t *testing.T) {
	f := newFixture(t)
	template := f.p.Mailboxes[0]
	f.p.Mailboxes = make([]Mailbox, MaxMailboxes)
	for i := range f.p.Mailboxes {
		m := template
		m.ID, m.LocalPart = int64(i+1), fmt.Sprintf("mailbox-%05d", i)
		f.p.Mailboxes[i] = m
	}
	wire := f.wire(t)
	if _, err := decode(wire, f.id, fixtureTime); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, err := decode(wire, f.id, fixtureTime)
	runtime.ReadMemStats(&after)
	if err != nil || len(got.payload.Mailboxes) != MaxMailboxes {
		t.Fatalf("decode: %v", err)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	// Three input sizes cover the owned wire, typed rows, strings and indexes;
	// another 2 MiB allows fixed certificate/schema/runtime overhead.
	limit := uint64(3*len(wire) + 2<<20)
	t.Logf("maximum mailbox input=%d allocated=%d budget=%d", len(wire), allocated, limit)
	if allocated > limit {
		t.Fatalf("decode allocated %d bytes, budget %d", allocated, limit)
	}
	clear(wire)
	if got.payload.Mailboxes[MaxMailboxes-1].LocalPart != "mailbox-19999" {
		t.Fatal("decoded row aliases input")
	}
}

func TestReplicaRejectsOverclaimedCountsBeforeReservation(t *testing.T) {
	f := newFixture(t)
	var e Envelope
	if err := json.Unmarshal(f.wire(t), &e); err != nil {
		t.Fatal(err)
	}
	// A tiny valid payload cannot possibly contain 20,000 mailbox objects.
	e.Counts.Mailboxes = MaxMailboxes
	wire, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = decode(wire, f.id, fixtureTime)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err = decode(wire, f.id, fixtureTime)
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Fatal("accepted overclaimed counts")
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	if allocated > 1<<20 {
		t.Fatalf("overclaimed counts reserved %d bytes before rejection", allocated)
	}
	t.Logf("overclaimed input=%d allocated=%d", len(wire), allocated)
}
