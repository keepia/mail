//go:build go1.27 && !race

package desiredstate

import (
	"bytes"
	"encoding/json"
	"runtime"
	"testing"
)

// Total allocations isolate the envelope reader's copy cost, not process RSS or
// cgroup peak. No collection, memory-limit override or cache advice is used.
func TestSchemaEnvelopeMemoryAndOwnership(t *testing.T) {
	payload := append([]byte(`{"large":"`), bytes.Repeat([]byte("x"), 6<<20)...)
	payload = append(payload, []byte(`"}`)...)
	wire, err := json.Marshal(StoreEnvelope{Version: 1, DeploymentID: "owned-deployment", Payload: payload})
	if err != nil {
		t.Fatal(err)
	}
	var warm StoreEnvelope
	if err := DecodeJSON(wire, &warm); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	var got StoreEnvelope
	runtime.ReadMemStats(&before)
	err = DecodeJSON(wire, &got)
	runtime.ReadMemStats(&after)
	if err != nil || !bytes.Equal(got.Payload, payload) || got.DeploymentID != "owned-deployment" {
		t.Fatal("large envelope changed", err)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	// One owned payload plus 128KiB fixed parsing/runtime allowance. Borrowing
	// the already bounded caller input must not add another growing wire copy.
	budget := uint64(len(wire) + 128<<10)
	t.Logf("envelope input=%d allocated=%d budget=%d", len(wire), allocated, budget)
	if allocated > budget {
		t.Fatalf("envelope allocated %d bytes, budget %d", allocated, budget)
	}
	clear(wire)
	if !bytes.Equal(got.Payload, payload) || got.DeploymentID != "owned-deployment" {
		t.Fatal("decoded envelope aliases input")
	}
}
