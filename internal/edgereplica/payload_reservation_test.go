package edgereplica

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"testing"
)

func TestPayloadReservationCountBounds(t *testing.T) {
	for field := 0; field < reflect.TypeFor[Counts]().NumField(); field++ {
		for _, n := range []int{-1, math.MaxInt} {
			t.Run(fmt.Sprintf("%s/%d", reflect.TypeFor[Counts]().Field(field).Name, n), func(t *testing.T) {
				var c Counts
				reflect.ValueOf(&c).Elem().Field(field).SetInt(int64(n))
				if _, err := payloadForCounts(c, MaxBytes); err == nil {
					t.Fatal("invalid count admitted")
				}
			})
		}
	}
	for name, c := range map[string]Counts{
		"mailboxes": {Mailboxes: MaxMailboxes + 1},
		"aliases":   {Aliases: MaxAliases + 1},
		"crl":       {CRLEntries: MaxCRLEntries + 1},
		"total":     {Groups: MaxRecords, Domains: 1},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := payloadForCounts(c, MaxBytes); err == nil {
				t.Fatal("count limit admitted")
			}
		})
	}
}

func TestStrictJSONReusedRowsPreserveNullAndEmpty(t *testing.T) {
	f := newFixture(t)
	f.p.SendAs = []SendAs{}
	wire, err := json.Marshal(f.p)
	if err != nil {
		t.Fatal(err)
	}
	for name, decoder := range map[string]func([]byte, any) error{"native": strictJSON, "legacy": legacyStrictJSON} {
		t.Run(name, func(t *testing.T) {
			var got Payload
			if err := json.Unmarshal(wire, &got); err != nil {
				t.Fatal(err)
			}
			got.Aliases[3].LocalPart = ptr("previous")
			got.SendAs = []SendAs{{ID: 99}}
			if err := decoder(wire, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, f.p) {
				t.Fatal("reused rows retained prior nullable or empty-array contents")
			}
		})
	}
}
