package dovecotset

import (
	"crypto/x509"
	"errors"
	"io/fs"
	"slices"
	"strconv"
	"time"

	"github.com/keepia/mail/internal/privatefile"
)

// ErrRefused is an unsafe or unexpected volume state, or a failed write.
var ErrRefused = errors.New("dovecot volume refused")

// MaxSets is the most set directories a volume holds: the current set, the
// previous set and at most one in progress (plan, design 2).
const MaxSets = 3

// fileMode is the mode of every file Dovecot reads (owner agent, group 1000).
const fileMode fs.FileMode = 0o440

// Volume is one role's Dovecot output volume, opened by the agent (owner
// 65532, group 1000, directory 0750).
type Volume struct {
	dir  *privatefile.Dir
	role Role
}

// rootNames is the closed name set of the volume root: the pointer, the sets
// directory and, on the store, the data files of design 3 (written by part 4).
func rootNames(r Role) []string {
	n := []string{"keepia.conf", "keepia.conf.tmp", "sets"}
	if r == Store {
		n = append(n, "users", "users.tmp", "master", "master.tmp")
	}
	return n
}

func setEntries(r Role) []string {
	var n []string
	for _, f := range setNames(r) {
		n = append(n, f, f+".tmp")
	}
	return n
}

// Open opens the role's volume with the production group 1000.
func Open(path string, r Role) (*Volume, error) { return open(path, r, 1000) }

func open(path string, r Role, group int) (*Volume, error) {
	if r != Edge && r != Store {
		return nil, ErrRefused
	}
	d, err := privatefile.OpenGroup(path, group)
	if err != nil {
		return nil, ErrRefused
	}
	if d.CheckNames(rootNames(r)) != nil {
		_ = d.Close()
		return nil, ErrRefused
	}
	return &Volume{dir: d, role: r}, nil
}

// Close releases the volume.
func (v *Volume) Close() error { return v.dir.Close() }

func parseSet(name string) (uint64, bool) {
	n, err := strconv.ParseUint(name, 10, 64)
	return n, err == nil && n >= 1 && n <= MaxSet && setName(n) == name
}

// sets opens sets/, creating it if create is set and it is missing.
func (v *Volume) sets(create bool) (*privatefile.Dir, error) {
	d, err := v.dir.Sub("sets")
	if errors.Is(err, fs.ErrNotExist) && create {
		if v.dir.Mkdir("sets") != nil {
			return nil, ErrRefused
		}
		d, err = v.dir.Sub("sets")
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fs.ErrNotExist
	}
	if err != nil {
		return nil, ErrRefused
	}
	return d, nil
}

// Sets lists the set numbers on the volume, ascending. A name that is not a
// set number, an entry that is not an owned 0750 directory, or more than
// MaxSets sets, is refused.
func (v *Volume) Sets() ([]uint64, error) {
	d, err := v.sets(false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	names, err := d.List(MaxSets)
	if err != nil {
		return nil, ErrRefused
	}
	out := make([]uint64, 0, len(names))
	for _, n := range names {
		s, ok := parseSet(n)
		if !ok {
			return nil, ErrRefused
		}
		// Each entry must be an owned 0750 directory, never a link.
		sub, err := d.Sub(n)
		if err != nil {
			return nil, ErrRefused
		}
		_ = sub.Close()
		out = append(out, s)
	}
	slices.Sort(out)
	return out, nil
}

// WriteSet validates m and only then writes it as set seq: each file by
// temporary file, fsync and rename, then the directory fsync. A set the
// pointer names is never rewritten. An unreferenced set of the same number
// (an earlier attempt) is replaced. A fourth set is refused; Prune first.
func (v *Volume) WriteSet(seq uint64, m Material, accepted []*x509.Certificate, now time.Time) error {
	if m.Role != v.role || seq < 1 || seq > MaxSet {
		return ErrInvalid
	}
	if err := m.Validate(accepted, now); err != nil {
		return err
	}
	if p, err := v.ReadPointer(); err == nil && p.Set == seq {
		return ErrRefused
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	have, err := v.Sets()
	if err != nil {
		return err
	}
	if !slices.Contains(have, seq) && len(have) >= MaxSets {
		return ErrRefused
	}
	d, err := v.sets(true)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	name := setName(seq)
	if slices.Contains(have, seq) {
		if d.RemoveDir(name, setEntries(v.role), fileMode) != nil {
			return ErrRefused
		}
	}
	if d.Mkdir(name) != nil {
		return ErrRefused
	}
	s, err := d.Sub(name)
	if err != nil {
		return ErrRefused
	}
	defer func() { _ = s.Close() }()
	for _, f := range m.files() {
		if s.Write(f.name, f.data, fileMode) != nil {
			return ErrRefused
		}
	}
	return nil
}

// checkSet requires set seq to be complete: exactly its role's files, owned,
// mode 0440, no temporary file.
func (v *Volume) checkSet(seq uint64) error {
	d, err := v.sets(false)
	if err != nil {
		return ErrRefused
	}
	defer func() { _ = d.Close() }()
	s, err := d.Sub(setName(seq))
	if err != nil {
		return ErrRefused
	}
	defer func() { _ = s.Close() }()
	names := setNames(v.role)
	if s.CheckNames(names) != nil {
		return ErrRefused
	}
	for _, n := range names {
		if s.Check(n, fileMode) != nil {
			return ErrRefused
		}
	}
	return nil
}

// ReadSet returns the material of a complete set, for the digest of a set
// already on the volume (rollback, restart).
func (v *Volume) ReadSet(seq uint64) (Material, error) {
	if err := v.checkSet(seq); err != nil {
		return Material{}, err
	}
	d, err := v.sets(false)
	if err != nil {
		return Material{}, ErrRefused
	}
	defer func() { _ = d.Close() }()
	s, err := d.Sub(setName(seq))
	if err != nil {
		return Material{}, ErrRefused
	}
	defer func() { _ = s.Close() }()
	m := Material{Role: v.role}
	out := []*[]byte{&m.ClientPEM, &m.TrustPEM}
	if v.role == Store {
		out = []*[]byte{&m.CryptPrivatePEM, &m.CryptPublicPEM}
	}
	for i, n := range setNames(v.role) {
		b, err := s.Read(n, maxFile, fileMode)
		if err != nil {
			return Material{}, ErrRefused
		}
		*out[i] = b
	}
	return m, nil
}

// WritePointer writes keepia.conf last (temporary file, fsync, rename,
// directory fsync), only for a complete set. The rename is the commit point.
func (v *Volume) WritePointer(p Pointer) error {
	if p.Role != v.role {
		return ErrInvalid
	}
	raw, err := p.Render()
	if err != nil {
		return err
	}
	if err := v.checkSet(p.Set); err != nil {
		return err
	}
	if v.dir.Write("keepia.conf", raw, fileMode) != nil {
		return ErrRefused
	}
	return nil
}

// ReadPointer reads back keepia.conf; fs.ErrNotExist if there is none.
func (v *Volume) ReadPointer() (Pointer, error) {
	raw, err := v.dir.Read("keepia.conf", maxPointer, fileMode)
	if errors.Is(err, fs.ErrNotExist) {
		return Pointer{}, fs.ErrNotExist
	}
	if err != nil {
		return Pointer{}, ErrRefused
	}
	p, err := ParsePointer(v.role, raw)
	if err != nil {
		return Pointer{}, ErrRefused
	}
	return p, nil
}

// Prune removes every set except keep and the set the pointer names. Running
// processes hold the contents they read at parse time, so a removed set does
// not affect an old generation (plan, design 2).
func (v *Volume) Prune(keep ...uint64) error {
	p, err := v.ReadPointer()
	if err == nil {
		keep = append(keep, p.Set)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	have, err := v.Sets()
	if err != nil || len(have) == 0 {
		return err
	}
	d, err := v.sets(false)
	if err != nil {
		return ErrRefused
	}
	defer func() { _ = d.Close() }()
	for _, s := range have {
		if slices.Contains(keep, s) {
			continue
		}
		if d.RemoveDir(setName(s), setEntries(v.role), fileMode) != nil {
			return ErrRefused
		}
	}
	return nil
}
