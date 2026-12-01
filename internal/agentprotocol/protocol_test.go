package agentprotocol

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestClosedRequestAndCompatibility(t *testing.T) {
	valid := `{"version":1,"purpose":"agent","role":"agent","csr_der_b64":"AQ=="}`
	var r CertificateRequest
	if err := Decode([]byte(valid), &r); err != nil {
		t.Fatal(err)
	}
	bad := []string{
		strings.Replace(valid, `"version":1`, `"version":1,"version":1`, 1),
		strings.Replace(valid, `"version":1`, `"Version":1`, 1),
		strings.Replace(valid, `"version":1,`, "", 1),
		strings.Replace(valid, `"version":1`, `"version":null`, 1),
		strings.Replace(valid, `"version":1`, `"version":1.0`, 1),
		strings.Replace(valid, `"version":1`, `"version":1e0`, 1),
		strings.Replace(valid, `"version":1`, `"version":9223372036854775808`, 1),
		strings.Replace(valid, `"version":1`, `"version":"1"`, 1),
		strings.Replace(valid, `"purpose":"agent"`, `"purpose":null`, 1),
		strings.Replace(valid, `"purpose":"agent"`, `"purpose":"`+string([]byte{255})+`"`, 1),
		strings.Replace(valid, `"version":1`, `"version":1,"server_id":1`, 1),
		valid + `{}`, strings.Repeat(" ", MaxRequest) + valid,
	}
	for i, b := range bad {
		if err := Decode([]byte(b), &r); err == nil {
			t.Errorf("accepted malformed request %d", i)
		}
	}
	for _, release := range []string{"dev", "0.2.0"} {
		if !Supports(release, release, "1") {
			t.Fatal("current fixture rejected")
		}
		for _, old := range []string{"", "0.1.0", "0.3.0", "anything"} {
			if Supports(release, old, "1") {
				t.Fatalf("unsupported release %q", old)
			}
		}
		if Supports(release, release, "01") {
			t.Fatal("noncanonical schema")
		}
	}
	if len(Compatible("random-development")) != 0 {
		t.Fatal("wildcard development release")
	}
}
func TestCanonicalLimits(t *testing.T) {
	for _, s := range []string{"1", "9223372036854775807"} {
		if _, err := Generation(s); err != nil {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"0", "-1", "+1", "01", "1.0", "1e0", "9223372036854775808", " 1"} {
		if _, err := Generation(s); err == nil {
			t.Fatalf("generation %q accepted", s)
		}
	}
	for _, n := range []int{1, 4096} {
		if _, err := CSR(base64.StdEncoding.EncodeToString(make([]byte, n))); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []string{"", "AQ\n==", "AR==", base64.StdEncoding.EncodeToString(make([]byte, 4097))} {
		if _, err := CSR(s); err == nil {
			t.Fatal("invalid CSR encoding accepted")
		}
	}
	if _, err := Digest(strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{strings.Repeat("A", 64), strings.Repeat("a", 63), strings.Repeat("z", 64)} {
		if _, err := Digest(s); err == nil {
			t.Fatal("invalid digest accepted")
		}
	}
}
func TestStatusComponents(t *testing.T) {
	g := int64(1)
	sha := strings.Repeat("a", 64)
	valid := StatusRequest{Version: 1, Generation: 1, RoleDigest: RoleDigest{"edge", sha}, Components: []Component{{Name: "postfix", Written: 1, Applied: nil, Counter: MaxCounter, SHA256: sha, Healthy: true}}, Healthy: true, ErrorCode: ""}
	if err := ValidateStatus(valid); err != nil {
		t.Fatal(err)
	}
	mutations := []func(*StatusRequest){
		func(r *StatusRequest) { r.Components[0].Applied = &g },
		func(r *StatusRequest) { r.Components[0].Name = "agent" },
		func(r *StatusRequest) { r.Components[0].Counter = MaxCounter + 1 },
		func(r *StatusRequest) { r.Components[0].Counter = 0 },
		func(r *StatusRequest) { r.Components[0].Written = 2 },
		func(r *StatusRequest) { r.Components[0].Healthy = false },
		func(r *StatusRequest) { r.Components = append(r.Components, r.Components[0]) },
		func(r *StatusRequest) { r.Components = nil },
		func(r *StatusRequest) { r.ErrorCode = "anything" },
		func(r *StatusRequest) { r.ErrorCode = "not_ready" },
		func(r *StatusRequest) { r.RoleDigest.Kind = "control" },
		func(r *StatusRequest) { r.RoleDigest.SHA256 = "bad" },
	}
	raw, _ := json.Marshal(valid)
	for i, mutate := range mutations {
		var r StatusRequest
		if err := Decode(raw, &r); err != nil {
			t.Fatal(err)
		}
		mutate(&r)
		if ValidateStatus(r) == nil {
			t.Errorf("status mutation %d accepted", i)
		}
	}
	valid.RoleDigest.Kind = "agent"
	valid.Components[0].Name = "agent"
	valid.Components[0].Applied = &g
	if ValidateStatus(valid) != nil {
		t.Fatal("agent applied report refused")
	}
	valid.Components[0].Applied = nil
	if ValidateStatus(valid) == nil {
		t.Fatal("agent accepted null applied")
	}
}
