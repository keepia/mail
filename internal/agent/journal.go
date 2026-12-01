// Package agent implements private-gate reconciliation and durable publication.
// Service activation remains a separate consumer responsibility.
package agent

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"sync"

	"github.com/keepia/mail/internal/gatebundle"
	"github.com/keepia/mail/internal/privatefile"
)

// MaxJournal bounds the on-disk journal in bytes.
const MaxJournal = 64 << 10

// ErrRecovery requires explicit recovery; callers must not reset durable floors.
var ErrRecovery = errors.New("agent journal recovery required")

// Volume is a compiled publication destination, never an input path.
type Volume string

// Supported local destination volumes.
const (
	StoreGate    Volume = "store-gate"
	EdgeGate     Volume = "edge-gate"
	EdgeReplica  Volume = "edge-replica"
	EdgeDovecot  Volume = "edge-dovecot"
	StoreDovecot Volume = "store-dovecot"
	Postfix      Volume = "postfix"
	Unbound      Volume = "unbound"
)

var volumes = []Volume{StoreGate, EdgeGate, EdgeReplica, EdgeDovecot, StoreDovecot, Postfix, Unbound}

// Receipt contains identity/digests only, never response bodies or secret bytes.
type Receipt struct {
	Kind   string `json:"kind"`
	SHA256 string `json:"sha256"`
}

// TrustReceipt pins the accepted anchor and signed-list high-water.
type TrustReceipt struct {
	Anchor       string `json:"anchor"`
	AnchorSHA256 string `json:"anchor_sha256"`
	ListSHA256   string `json:"list_sha256"`
	Number       int64  `json:"number"`
}

// Progress records a reserved counter and observed component steps.
type Progress struct {
	Reserved uint64 `json:"reserved"`
	Staged   bool   `json:"staged"`
	Applied  bool   `json:"applied"`
}

// State is the fixed v1 journal. Generations are logical signed-int64 values;
// Progress.Reserved is an independent 19-digit local writer counter.
type State struct {
	Version           int                 `json:"version"`
	DeploymentID      string              `json:"deployment_id"`
	ServerID          int64               `json:"server_id"`
	HighestGeneration int64               `json:"highest_generation"`
	Digests           []Receipt           `json:"digests"`
	NonemptyHistory   bool                `json:"nonempty_history"`
	PendingGeneration int64               `json:"pending_generation"`
	Volumes           map[Volume]Progress `json:"volumes"`
	Trust             []TrustReceipt      `json:"trust"`
	Certificates      []Receipt           `json:"certificates"`
	ErrorCode         string              `json:"error_code"`
}

// Journal owns one locked identity directory and a durable state snapshot.
type Journal struct {
	mu     sync.Mutex
	dir    *privatefile.Dir
	state  State
	failed bool
}

// OpenJournal initializes only a pristine identity directory. A durable marker
// prevents a missing journal from silently discarding an existing high-water.
// The directory is locked until Close; a second agent refuses immediately.
func OpenJournal(dir string, deploymentID string, serverID int64) (*Journal, error) {
	d, err := privatefile.Open(dir)
	if err != nil {
		return nil, ErrRecovery
	}
	ok := false
	defer func() {
		if !ok {
			_ = d.Close()
		}
	}()
	if d.Lock() != nil {
		return nil, ErrRecovery
	}
	if d.CheckNames([]string{"journal.json", "journal.json.tmp", "initialized", "initialized.tmp"}) != nil {
		return nil, ErrRecovery
	}
	j := &Journal{dir: d}
	raw, err := d.Read("journal.json", MaxJournal, 0o600)
	if errors.Is(err, fs.ErrNotExist) {
		if e := d.Check("initialized", 0o600); !errors.Is(e, fs.ErrNotExist) {
			return nil, ErrRecovery
		}
		if e := d.Check("journal.json.tmp", 0o600); !errors.Is(e, fs.ErrNotExist) {
			return nil, ErrRecovery
		}
		j.state = State{Version: 1, DeploymentID: deploymentID, ServerID: serverID, Digests: []Receipt{}, Volumes: map[Volume]Progress{}, Trust: []TrustReceipt{}, Certificates: []Receipt{}}
		if validate(j.state) != nil {
			return nil, ErrRecovery
		}
		if d.Write("initialized", nil, 0o600) != nil {
			return nil, ErrRecovery
		}
		if j.save(j.state) != nil {
			return nil, ErrRecovery
		}
	} else if err != nil {
		return nil, ErrRecovery
	} else {
		if json.Unmarshal(raw, &j.state) != nil || validate(j.state) != nil {
			return nil, ErrRecovery
		}
		canonical, _ := json.Marshal(j.state)
		// Internally generated canonical JSON makes unknown, duplicate, missing,
		// null and trailing members unambiguously invalid, including nested ones.
		if !bytes.Equal(raw, canonical) || j.state.DeploymentID != deploymentID || j.state.ServerID != serverID || d.Check("initialized", 0o600) != nil {
			return nil, ErrRecovery
		}
	}
	ok = true
	return j, nil
}

// Close releases the single-writer lock and directory handle.
func (j *Journal) Close() error { return j.dir.Close() }
func clone(s State) State {
	b, _ := json.Marshal(s)
	var out State
	_ = json.Unmarshal(b, &out)
	return out
}

// State returns a detached copy of the last durable snapshot.
func (j *Journal) State() State {
	j.mu.Lock()
	defer j.mu.Unlock()
	return clone(j.state)
}
func (j *Journal) save(s State) error {
	if j.failed || validate(s) != nil {
		return ErrRecovery
	}
	b, err := json.Marshal(s)
	if err != nil || len(b) > MaxJournal {
		return ErrRecovery
	}
	// A failed fsync can be ambiguous. This instance refuses all subsequent
	// operations; restart must read durable state before another reservation.
	if j.dir.Write("journal.json", b, 0o600) != nil {
		j.failed = true
		return ErrRecovery
	}
	j.state = clone(s)
	return nil
}

// Update persists validated progress, refusing identity, generation, digest,
// nonempty-history, local-counter and same-anchor signed-list rollback.
func (j *Journal) Update(s State) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	o := j.state
	if s.DeploymentID != o.DeploymentID || s.ServerID != o.ServerID || s.HighestGeneration < o.HighestGeneration || (o.NonemptyHistory && !s.NonemptyHistory) {
		return ErrRecovery
	}
	if s.HighestGeneration == o.HighestGeneration && !slices.Equal(s.Digests, o.Digests) {
		return ErrRecovery
	}
	for v, p := range o.Volumes {
		if s.Volumes[v].Reserved < p.Reserved {
			return ErrRecovery
		}
	}
	for _, held := range o.Trust {
		i := slices.IndexFunc(s.Trust, func(t TrustReceipt) bool { return t.Anchor == held.Anchor })
		if i < 0 {
			return ErrRecovery
		}
		n := s.Trust[i]
		if n.AnchorSHA256 != held.AnchorSHA256 || n.Number < held.Number || (n.Number == held.Number && n.ListSHA256 != held.ListSHA256) {
			return ErrRecovery
		}
	}
	return j.save(s)
}

// Reserve is suitable as gatebundle.WriteWithFloor's callback. It is durable
// before returning, and refuses reuse even if a prior publication failed.
func (j *Journal) Reserve(volume Volume, counter uint64) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	s := clone(j.state)
	p := s.Volumes[volume]
	if !slices.Contains(volumes, volume) || counter <= p.Reserved || counter > gatebundle.MaxGeneration {
		return ErrRecovery
	}
	p.Reserved, p.Staged, p.Applied = counter, false, false
	s.Volumes[volume] = p
	return j.save(s)
}

func digest(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32 && s == hex.EncodeToString(b)
}
func receipts(rs []Receipt, kinds []string) bool {
	seen := map[string]bool{}
	if rs == nil || len(rs) > len(kinds) {
		return false
	}
	for _, r := range rs {
		if !slices.Contains(kinds, r.Kind) || seen[r.Kind] || !digest(r.SHA256) {
			return false
		}
		seen[r.Kind] = true
	}
	return true
}
func validate(s State) error {
	if s.Version != 1 || !deploymentID(s.DeploymentID) || s.ServerID < 1 || s.HighestGeneration < 0 || s.PendingGeneration < 0 || (s.PendingGeneration != 0 && s.PendingGeneration < s.HighestGeneration) || s.Volumes == nil || len(s.Volumes) > len(volumes) || s.Trust == nil || len(s.Trust) > 4 {
		return ErrRecovery
	}
	if !receipts(s.Digests, []string{"agent", "edge", "edge-dovecot", "store"}) || !receipts(s.Certificates, []string{"agent", "store-gate", "edge-dovecot"}) {
		return ErrRecovery
	}
	for v, p := range s.Volumes {
		if !slices.Contains(volumes, v) || p.Reserved == 0 || p.Reserved > gatebundle.MaxGeneration || (p.Applied && (!p.Staged || v == Postfix || v == Unbound)) {
			return ErrRecovery
		}
	}
	seen := map[string]bool{}
	for _, t := range s.Trust {
		if !slices.Contains([]string{"service", "agent", "store-client", "groupware-client"}, t.Anchor) || seen[t.Anchor] || !digest(t.AnchorSHA256) || !digest(t.ListSHA256) || t.Number < 1 {
			return ErrRecovery
		}
		seen[t.Anchor] = true
	}
	if !slices.Contains([]string{"", "waiting", "control_rollback", "publication_refused", "gate_not_ready", "join_outcome_unknown", "reload_failed"}, s.ErrorCode) {
		return ErrRecovery
	}
	return nil
}

func deploymentID(s string) bool {
	b, e := hex.DecodeString(s)
	return e == nil && len(b) == 16 && hex.EncodeToString(b) == s
}
