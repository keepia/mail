package password

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestVerifySHAcryptLongIndependent uses actual pinned Dovecot-generated hashes,
// not Key or the code under test. v1.0.7's original checker panics here.
func TestVerifySHAcryptLongIndependent(t *testing.T) {
	data, err := os.ReadFile("testdata/dovecot-shacrypt.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		Scheme string
		Length int
		Stored string
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, v := range vectors {
		t.Run(v.Scheme, func(t *testing.T) {
			if good, err := Verify(v.Stored, []byte(strings.Repeat("a", v.Length))); err != nil || !good {
				t.Fatal("pinned Dovecot long password rejected")
			}
			if good, _ := Verify(v.Stored, []byte(strings.Repeat("b", v.Length))); good {
				t.Fatal("wrong long password accepted")
			}
		})
	}
}

type shaReferenceVector struct {
	Scheme    string `json:"scheme"`
	Length    int    `json:"length"`
	Rounds    int    `json:"rounds"`
	SaltBytes int    `json:"salt_bytes"`
	LastByte  string `json:"last_byte"`
	Stored    string `json:"stored"`
}

func shaReferenceVectors(t testing.TB) []shaReferenceVector {
	t.Helper()
	data, err := os.ReadFile("testdata/sha-crypt-independent.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []shaReferenceVector
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	return vectors
}

// These expected values come from installed libxcrypt's separately implemented
// C core, NOT this package or the copied Go core. Provenance and the exact
// generator/ABI checks are recorded in tools/edge-probe/README.md.
func TestVerifySHAcryptReferenceBoundaries(t *testing.T) {
	for _, v := range shaReferenceVectors(t) {
		t.Run(fmt.Sprintf("%s/bytes%d/rounds%d/salt%d", v.Scheme, v.Length, v.Rounds, v.SaltBytes), func(t *testing.T) {
			pw := strings.Repeat("a", v.Length-1) + v.LastByte
			if good, err := Verify(v.Stored, []byte(pw)); err != nil || !good {
				t.Fatalf("independent C reference rejected: %v", err)
			}
			wrong := strings.Repeat("a", v.Length-1) + "b"
			if good, err := Verify(v.Stored, []byte(wrong)); err != nil || good {
				t.Fatal("last byte ignored or comparison failed")
			}
		})
	}
}
