//go:build go1.27

package edgereplica

import (
	"bytes"
	"encoding/json"
	"runtime"
	"testing"
)

// An envelope already resides in a bounded input slice. Parsing it needs one
// owned payload copy, not an additional geometrically growing reader buffer.
func TestStrictJSONEnvelopeMemoryAndOwnership(t *testing.T) {
	payload := append([]byte(`{"padding":"`), bytes.Repeat([]byte{'a'}, 4<<20)...)
	payload = append(payload, []byte(`"}`)...)
	wire, err := json.Marshal(Envelope{Version: Version, Payload: payload})
	if err != nil {
		t.Fatal(err)
	}
	// Warm the fixed schema and decoder metadata before measuring one decode.
	var warm Envelope
	if err := strictJSON(wire, &warm); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	var got Envelope
	runtime.ReadMemStats(&before)
	err = strictJSON(wire, &got)
	runtime.ReadMemStats(&after)
	if err != nil || !bytes.Equal(got.Payload, payload) {
		t.Fatalf("envelope decode: %v", err)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	// Allow another complete payload and 1 MiB of runtime overhead. The old
	// reader path allocates >4 payloads through repeated buffer growth.
	limit := uint64(2*len(wire) + 1<<20)
	if allocated > limit {
		t.Fatalf("envelope allocated %d bytes, budget %d for input %d", allocated, limit, len(wire))
	}
	t.Logf("envelope input=%d allocated=%d budget=%d", len(wire), allocated, limit)
	clear(wire)
	if !bytes.Equal(got.Payload, payload) {
		t.Fatal("decoded payload aliases caller-owned input")
	}
}
