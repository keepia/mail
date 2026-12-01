package desiredstate

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

// Exercise the public contract using a real published, signed store projection.
// Payload mutations update the outer framing so refusal cannot be attributed
// merely to a stale length/hash. No production validator builds expectations.
func testStoreWireContract(t *testing.T, raw []byte, dep string, server, store, generation int64, now time.Time) {
	t.Helper()
	check := func(t *testing.T, data []byte, valid bool) {
		t.Helper()
		if err := ValidateStore(data, dep, server, store, generation, now); (err == nil) != valid {
			t.Fatalf("store wire acceptance=%v, want %v (error %v)", err == nil, valid, err)
		}
	}
	encode := func(v any) []byte {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var original StoreEnvelope
	if err := json.Unmarshal(raw, &original); err != nil {
		t.Fatal(err)
	}
	payload := func(change func(*StorePayload)) []byte {
		t.Helper()
		var p StorePayload
		if err := json.Unmarshal(original.Payload, &p); err != nil {
			t.Fatal(err)
		}
		change(&p)
		e := original
		e.Payload = encode(p)
		e.PayloadBytes, e.PayloadSHA256 = len(e.Payload), digest(e.Payload)
		e.Counts.Users = len(p.Users)
		return encode(e)
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"unknown-envelope", bytes.Replace(raw, []byte(`{"version":`), []byte(`{"unknown":0,"version":`), 1)},
		{"duplicate-envelope", bytes.Replace(raw, []byte(`{"version":`), []byte(`{"version":1,"version":`), 1)},
		{"missing-envelope", bytes.Replace(raw, []byte(`"version":1,`), nil, 1)},
		{"null-envelope", bytes.Replace(raw, []byte(`"version":1`), []byte(`"version":null`), 1)},
		{"fractional-integer", bytes.Replace(raw, []byte(`"version":1`), []byte(`"version":1.0`), 1)},
		{"integer-overflow", bytes.Replace(raw, []byte(`"version":1`), []byte(`"version":9223372036854775808`), 1)},
		{"wrong-case", bytes.Replace(raw, []byte(`"version"`), []byte(`"Version"`), 1)},
		{"trailing-object", append(bytes.Clone(raw), []byte(`{}`)...)},
		{"invalid-utf8", append(bytes.Clone(raw), 0xff)},
		{"negative-quota", payload(func(p *StorePayload) { p.Users[0].Quota = -1 })},
		{"duplicate-user", payload(func(p *StorePayload) { p.Users = append(p.Users, p.Users[0]) })},
		{"duplicate-address", payload(func(p *StorePayload) {
			u := p.Users[0]
			u.ID = p.Users[len(p.Users)-1].ID + 1
			p.Users = append(p.Users, u)
		})},
		{"uppercase-address", payload(func(p *StorePayload) { p.Users[0].Address = "USER@customer.test" })},
		{"unknown-user-state", payload(func(p *StorePayload) { p.Users[0].State = "deleted" })},
		{"unaligned-port", payload(func(p *StorePayload) { v := 20001; p.EgressPort = &v })},
		{"wrong-address-family", payload(func(p *StorePayload) { v := "::1"; p.GateIPv4 = &v })},
		{"noncanonical-address", payload(func(p *StorePayload) { v := "fd00:0::1"; p.GateIPv6 = &v })},
		{"invalid-master-hash", payload(func(p *StorePayload) { p.MasterHash = "{PLAIN}synthetic" })},
		{"extra-private-key", payload(func(p *StorePayload) { p.MailCryptPrivate += p.MailCryptPrivate })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if bytes.Equal(tc.data, raw) {
				t.Fatal("fixture mutation did not change the response")
			}
			check(t, tc.data, false)
		})
	}
	for _, tc := range []struct {
		name    string
		address string
		valid   bool
	}{
		{"consecutive-local-dots", "a..b@customer.test", false},
		{"single-label-domain", "user@localhost", false},
		{"empty-domain-label", "user@customer..test", false},
		{"domain-label-leading-hyphen", "user@customer.-test", false},
		{"numeric-domain", "user@192.0.2.1", false},
		{"domain-label-too-long", "user@" + strings.Repeat("a", 64) + ".test", false},
		{"local-too-long", strings.Repeat("a", 65) + "@customer.test", false},
		{"address-too-long", strings.Repeat("a", 64) + "@" + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 62), false},
		{"extra-at-sign", "user@customer@test", false},
		{"minimum-local", "a@customer.test", true},
		{"local-punctuation", "a.b_c-d@customer.test", true},
		{"maximum-local", strings.Repeat("a", 64) + "@customer.test", true},
		{"maximum-domain-label", "user@" + strings.Repeat("a", 63) + ".test", true},
		{"maximum-address", strings.Repeat("a", 64) + "@" + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 61), true},
	} {
		t.Run("mailbox-address-"+tc.name, func(t *testing.T) {
			check(t, payload(func(p *StorePayload) { p.Users[0].Address = tc.address }), tc.valid)
		})
	}
	for _, field := range []string{"unknown", "duplicate", "missing", "null"} {
		t.Run("payload-"+field, func(t *testing.T) {
			e := original
			s := string(e.Payload)
			switch field {
			case "unknown":
				s = `{"unknown":0,` + s[1:]
			case "duplicate":
				s = `{"users":[],` + s[1:]
			case "missing":
				s = strings.Replace(s, `,"domain_active":false`, ``, 1)
			case "null":
				s = strings.Replace(s, `"domain_active":false`, `"domain_active":null`, 1)
			}
			if s == string(e.Payload) {
				t.Fatal("fixture mutation did not change the payload")
			}
			e.Payload = []byte(s)
			e.PayloadBytes, e.PayloadSHA256 = len(e.Payload), digest(e.Payload)
			check(t, encode(e), false)
		})
	}
	t.Run("maximum-int64-quota", func(t *testing.T) {
		check(t, payload(func(p *StorePayload) { p.Users[0].Quota = math.MaxInt64 }), true)
	})
	t.Run("maximum-object-size", func(t *testing.T) {
		max := append(bytes.Clone(raw), bytes.Repeat([]byte{' '}, (8<<20)-len(raw))...)
		check(t, max, true)
		check(t, append(max, ' '), false)
	})
}
