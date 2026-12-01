//go:build go1.27 && !race

package desiredstate

import (
	"bytes"
	"encoding/json"
	"runtime"
	"testing"
)

// This measures the eliminated complete-payload copy, not a cgroup/RSS peak.
// The private view's lifetime ends with its synchronous validator call.
func TestStoreEnvelopeViewBudget(t *testing.T) {
	payload := append([]byte(`{"large":"`), bytes.Repeat([]byte("x"), 6<<20)...)
	payload = append(payload, []byte(`"}`)...)
	wire, err := json.Marshal(StoreEnvelope{Version: 1, Payload: payload})
	if err != nil {
		t.Fatal(err)
	}
	var warm StoreEnvelope
	if err := storeEnvelopeView(wire, &warm); err != nil {
		t.Fatal(err)
	}
	var got StoreEnvelope
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err = storeEnvelopeView(wire, &got)
	runtime.ReadMemStats(&after)
	if err != nil || !bytes.Equal(got.Payload, payload) {
		t.Fatal("payload view changed", err)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("wire=%d payload=%d allocated=%d", len(wire), len(payload), allocated)
	if allocated > 128<<10 {
		t.Fatalf("transient envelope copied payload: %d allocated", allocated)
	}
	start := bytes.Index(wire, payload)
	if start < 0 || &got.Payload[0] != &wire[start] {
		t.Fatal("view does not borrow caller span")
	}
	// Keep every input alive through the measurement; no collection or soft
	// target manipulation is used to make the allocation check pass.
	runtime.KeepAlive(wire)
	runtime.KeepAlive(payload)
}
