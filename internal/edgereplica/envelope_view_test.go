package edgereplica

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"reflect"
	"testing"
)

func TestEdgeViewReorderedOwned(t *testing.T) {
	f := newFixture(t)
	raw := f.wire(t)
	for _, order := range []string{"first", "last"} {
		t.Run(order, func(t *testing.T) {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			payload := fields["payload"]
			delete(fields, "payload")
			metadata, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			var reordered []byte
			if order == "first" {
				reordered = append([]byte("{ \"pay\\u006coad\" : \n"), payload...)
				reordered = append(reordered, ',')
				reordered = append(reordered, metadata[1:]...)
			} else {
				reordered = append(bytes.Clone(metadata[:len(metadata)-1]), []byte(", \"pay\\u006coad\" : \n")...)
				reordered = append(reordered, payload...)
				reordered = append(reordered, '}')
			}
			wantDigest := sha256.Sum256(reordered)
			got, err := decode(reordered, f.id, fixtureTime)
			if err != nil || !reflect.DeepEqual(got.payload, f.p) || got.digest != wantDigest {
				t.Fatal("reordered snapshot changed", err)
			}
			clear(reordered)
			if !reflect.DeepEqual(got.payload, f.p) || got.digest != wantDigest {
				t.Fatal("snapshot aliases original wire")
			}
		})
	}
}

func TestEdgeViewMaximumOwnedAcrossGenerations(t *testing.T) {
	f := maximumFixture(t)
	raw := f.wire(t)
	got, err := decode(raw, f.id, fixtureTime)
	if err != nil {
		t.Fatal(err)
	}
	original, err := json.Marshal(got.payload)
	if err != nil {
		t.Fatal(err)
	}
	originalDigest := sha256.Sum256(raw)
	f.renew(t, 2, 2, fixtureTime)
	f.p.Mailboxes[0].LocalPart = "changed"
	next := f.wire(t)
	nextDigest := sha256.Sum256(next)
	nextGot, err := decode(next, f.id, fixtureTime)
	if err != nil {
		t.Fatal(err)
	}
	clear(raw)
	clear(next)
	retained, err := json.Marshal(got.payload)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(retained, original) || !reflect.DeepEqual(nextGot.payload, f.p) || got.digest != originalDigest || nextGot.digest != nextDigest || got.generation != 1 || nextGot.generation != 2 {
		t.Fatal("retained generations alias transient input")
	}
	if got.mailbox(1).LocalPart == nextGot.mailbox(1).LocalPart {
		t.Fatal("retained indexes changed with next generation")
	}
	t.Logf("maximum records=%d wire_bytes=%d", MaxRecords, len(raw))
}
