//go:build go1.27 && !race

package edgereplica

import (
	"runtime"
	"testing"
)

func TestReplicaCompactDecodeBudget(t *testing.T) {
	for _, tc := range []struct {
		name        string
		makeFixture func(testing.TB) fixture
		counts      Counts
	}{
		{"maximum", maximumFixture, Counts{Groups: 1, Domains: 1, AliasDomains: 1, Stores: 1, Mailboxes: 20000, Aliases: 792, Targets: 79200, SendAs: 4}},
		{"aliases", aliasHeavyFixture, Counts{Groups: 1, Domains: 1, Stores: 1, Mailboxes: 20000, Aliases: 19960, Targets: 59880}},
		{"send-as", sendAsHeavyFixture, Counts{Groups: 1, Domains: 1, Stores: 1, Mailboxes: 1, SendAs: 49990}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.makeFixture(t)
			raw := f.wire(t)
			if len(raw) > MaxBytes || count(f.p, 0) != tc.counts {
				t.Fatal("bounded allocation fixture changed shape")
			}
			// Initialize schema/crypto caches outside allocation accounting. Retain the
			// original wire and decoded result through the final read; no native-peak or
			// RSS claim follows from this process-local, non-race allocation regression.
			if _, err := decode(raw, f.id, fixtureTime); err != nil {
				t.Fatal(err)
			}
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			got, err := decode(raw, f.id, fixtureTime)
			runtime.ReadMemStats(&after)
			if err != nil {
				t.Fatal(err)
			}
			allocated := after.TotalAlloc - before.TotalAlloc
			// Each shape allocates below 13 MiB with single-owned rows/keys.
			// Leave over 1 MiB for runtime variation while rejecting the old
			// maximum's >15 MiB even with just by-value row maps restored.
			budget := uint64(14 << 20)
			t.Logf("shape=%s wire=%d allocated=%d budget=%d", tc.name, len(raw), allocated, budget)
			if allocated > budget {
				t.Fatalf("duplicated decoded/index data: allocated=%d budget=%d", allocated, budget)
			}
			runtime.KeepAlive(got)
			runtime.KeepAlive(raw)
		})
	}
}

func TestReplicaCompactRowIndexBudget(t *testing.T) {
	f := aliasHeavyFixture(t)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	s := rowSnapshot(f.p)
	runtime.ReadMemStats(&after)
	// Capacity for 20,000 mailbox IDs, 20,000 canonical addresses and 19,960
	// aliases plus tiny structural maps fits 4 MiB. By-value Mailbox/Alias maps
	// duplicate several MiB of already-owned payload rows before any validation.
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("row index capacity allocated=%d budget=%d", allocated, 4<<20)
	if allocated > 4<<20 {
		t.Fatalf("row values duplicated into indexes: %d", allocated)
	}
	if s.validate() != nil {
		t.Fatal("index fixture rejected")
	}
	runtime.KeepAlive(s)
}
