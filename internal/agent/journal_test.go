package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keepia/mail/internal/gatebundle"
)

func journalDir(t *testing.T) string {
	t.Helper()
	p := t.TempDir()
	if e := os.Chmod(p, 0700); e != nil {
		t.Fatal(e)
	}
	return p
}
func TestJournalDurableFloorsAndRollback(t *testing.T) {
	p := journalDir(t)
	j, e := OpenJournal(p, strings.Repeat("ab", 16), 2)
	if e != nil {
		t.Fatal(e)
	}
	if e = j.Reserve(StoreGate, 11); e != nil {
		t.Fatal(e)
	}
	s := j.State()
	s.HighestGeneration = 7
	s.PendingGeneration = 7
	s.NonemptyHistory = true
	s.Digests = []Receipt{{Kind: "store", SHA256: strings.Repeat("a", 64)}}
	s.Trust = []TrustReceipt{{Anchor: "service", AnchorSHA256: strings.Repeat("b", 64), ListSHA256: strings.Repeat("c", 64), Number: 9}}
	if e = j.Update(s); e != nil {
		t.Fatal(e)
	}
	_ = j.Close()
	j, e = OpenJournal(p, strings.Repeat("ab", 16), 2)
	if e != nil {
		t.Fatal(e)
	}
	defer j.Close()
	if got := j.State(); got.Volumes[StoreGate].Reserved != 11 || got.HighestGeneration != 7 || !got.NonemptyHistory {
		t.Fatal("lost high-water")
	}
	for _, kind := range []string{"generation", "digest", "nonempty", "counter", "trust-missing", "trust-number", "trust-conflict", "anchor-change", "identity", "code", "secret-field", "volume", "watcher-applied"} {
		t.Run(kind, func(t *testing.T) {
			s := j.State()
			switch kind {
			case "generation":
				s.HighestGeneration = 6
			case "digest":
				s.Digests[0].SHA256 = strings.Repeat("d", 64)
			case "nonempty":
				s.NonemptyHistory = false
			case "counter":
				s.Volumes[StoreGate] = Progress{Reserved: 10}
			case "trust-missing":
				s.Trust = []TrustReceipt{}
			case "trust-number":
				s.Trust[0].Number = 8
			case "trust-conflict":
				s.Trust[0].ListSHA256 = strings.Repeat("d", 64)
			case "anchor-change":
				s.Trust[0].AnchorSHA256 = strings.Repeat("d", 64)
			case "identity":
				s.ServerID = 3
			case "code":
				s.ErrorCode = "private material"
			case "secret-field":
				s.Certificates = []Receipt{{Kind: "agent", SHA256: "plaintext"}}
			case "watcher-applied":
				s.Volumes[Postfix] = Progress{Reserved: 1, Staged: true, Applied: true}
			case "volume":
				s.Volumes["arbitrary-path"] = Progress{Reserved: 1}
			}
			if e := j.Update(s); !errors.Is(e, ErrRecovery) {
				t.Fatalf("rollback accepted: %v", e)
			}
		})
	}
	if e = j.Reserve(StoreGate, 11); e == nil {
		t.Fatal("reused reservation")
	}
	if e = j.Reserve(StoreGate, gatebundle.MaxGeneration); e != nil {
		t.Fatal(e)
	}
	if e = j.Reserve(StoreGate, gatebundle.MaxGeneration+1); e == nil {
		t.Fatal("overflow accepted")
	}
}
func TestJournalMissingCorruptAndLockedRefuse(t *testing.T) {
	for _, kind := range []string{"missing", "corrupt", "unknown", "duplicate", "null", "identity", "locked", "unexpected-file", "oversize", "missing-marker"} {
		t.Run(kind, func(t *testing.T) {
			p := journalDir(t)
			j, e := OpenJournal(p, strings.Repeat("ab", 16), 2)
			if e != nil {
				t.Fatal(e)
			}
			if kind == "locked" {
				defer j.Close()
				if _, e := OpenJournal(p, strings.Repeat("ab", 16), 2); e == nil {
					t.Fatal("second agent accepted")
				}
				return
			}
			_ = j.Close()
			path := filepath.Join(p, "journal.json")
			raw, e := os.ReadFile(path)
			if e != nil {
				t.Fatal(e)
			}
			switch kind {
			case "unexpected-file":
				if e := os.WriteFile(filepath.Join(p, "unexpected"), nil, 0600); e != nil {
					t.Fatal(e)
				}
			case "oversize":
				raw = []byte(strings.Repeat("x", MaxJournal+1))
			case "missing-marker":
				if e := os.Remove(filepath.Join(p, "initialized")); e != nil {
					t.Fatal(e)
				}
			case "missing":
				if e := os.Remove(path); e != nil {
					t.Fatal(e)
				}
			case "corrupt":
				raw = []byte("{")
			case "unknown":
				raw = append([]byte(`{"password":"fixture",`), raw[1:]...)
			case "duplicate":
				raw = append([]byte(`{"version":1,`), raw[1:]...)
			case "null":
				raw = []byte(strings.Replace(string(raw), `"digests":[]`, `"digests":null`, 1))
			}
			if kind != "missing" {
				if e := os.WriteFile(path, raw, 0600); e != nil {
					t.Fatal(e)
				}
			}
			server := int64(2)
			if kind == "identity" {
				server = 3
			}
			if _, e := OpenJournal(p, strings.Repeat("ab", 16), server); e == nil {
				t.Fatal("damaged state accepted")
			}
		})
	}
}
func TestReservedPublicationRestart(t *testing.T) {
	p := journalDir(t)
	out := journalDir(t)
	j, e := OpenJournal(p, strings.Repeat("ab", 16), 2)
	if e != nil {
		t.Fatal(e)
	}
	// Complete the first publication. Subsequent restarts skip every reserved N.
	publish := func(j *Journal, g int64) (uint64, error) {
		return gatebundle.PublishWithFloor(out, "egress.json", []byte(`{"version":1,"listeners":[]}`), j.State().Volumes[EdgeGate].Reserved, g, func(n uint64) error { return j.Reserve(EdgeGate, n) })
	}
	n, e := publish(j, 7)
	if e != nil || n != 7 {
		t.Fatalf("first: %d %v", n, e)
	}
	if e = j.Reserve(EdgeGate, 8); e != nil {
		t.Fatal(e)
	}
	_ = j.Close()
	j, e = OpenJournal(p, strings.Repeat("ab", 16), 2)
	if e != nil {
		t.Fatal(e)
	}
	defer j.Close()
	n, e = publish(j, 7)
	if e != nil || n != 9 {
		t.Fatalf("retry reused reservation: %d %v", n, e)
	}
}
