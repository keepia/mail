package dovecotset

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"strconv"
)

// MaxSet bounds a set sequence number.
const MaxSet = 1<<53 - 1

// Mount is the fixed path at which the role's Dovecot mounts its volume read
// only (plan, design 13). keepia.conf names set files under it.
func Mount(r Role) string {
	if r == Edge {
		return "/var/lib/keepia/edge-dovecot"
	}
	return "/var/lib/keepia/store-dovecot"
}

// Pointer is the content of keepia.conf: the set it names, the doveadm API key
// and the marker T. The per-start token S is the compiled constant
// %{env:KEEPIA_START} of the template, never a value.
type Pointer struct {
	Role   Role
	Set    uint64
	APIKey string
	Marker string
}

// NewAPIKey returns a fresh doveadm API key: 256 random bits in hex. It is
// written only into keepia.conf (plan, design 1).
func NewAPIKey() (string, error) { return randomHex(32) }

// NewMarker returns a fresh marker T: 128 random bits in hex.
func NewMarker() (string, error) { return randomHex(16) }

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func isHex(s string, n int) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == n && hex.EncodeToString(b) == s
}

func (p Pointer) valid() bool {
	return (p.Role == Edge || p.Role == Store) && p.Set >= 1 && p.Set <= MaxSet && isHex(p.APIKey, 32) && isHex(p.Marker, 16)
}

func setName(seq uint64) string { return strconv.FormatUint(seq, 10) }

// render emits the closed template of the role (plan, design 2): global keys
// only, no filter block, no passdb or userdb; the store's one fixed
// crypt_global_private_key block. set and marker are rendered as given, so
// the digest can render them as fixed placeholders.
func render(r Role, set, key, marker string) []byte {
	dir := Mount(r) + "/sets/" + set + "/"
	var b bytes.Buffer
	b.WriteString("# Written by keepia-mail agent. Closed template; never edit.\n")
	if r == Edge {
		b.WriteString("ssl_client_cert_file = " + dir + "client.pem\n")
		b.WriteString("ssl_client_key_file = " + dir + "client.pem\n")
		b.WriteString("ssl_client_ca_file = " + dir + "trust.pem\n")
	}
	b.WriteString("doveadm_api_key = " + key + "\n")
	b.WriteString("login_greeting = Keepia ready " + marker + " %{env:KEEPIA_START}\n")
	if r == Store {
		b.WriteString("crypt_global_public_key_file = " + dir + "mail-crypt-public.pem\n")
		b.WriteString("crypt_global_private_key main {\n")
		b.WriteString("  crypt_private_key_file = " + dir + "mail-crypt-private.pem\n")
		b.WriteString("}\n")
	}
	return b.Bytes()
}

// Render returns keepia.conf for p.
func (p Pointer) Render() ([]byte, error) {
	if !p.valid() {
		return nil, ErrInvalid
	}
	return render(p.Role, setName(p.Set), p.APIKey, p.Marker), nil
}

// maxPointer bounds keepia.conf.
const maxPointer = 2048

// ParsePointer reads back keepia.conf (plan, design 1, N4: the API key is read
// back from here on agent start). Only an exact rendering of the closed
// template is accepted.
func ParsePointer(r Role, raw []byte) (Pointer, error) {
	if len(raw) > maxPointer {
		return Pointer{}, ErrInvalid
	}
	lines := bytes.Split(raw, []byte("\n"))
	value := func(prefix string) string {
		for _, l := range lines {
			if v, ok := bytes.CutPrefix(l, []byte(prefix)); ok {
				return string(v)
			}
		}
		return ""
	}
	var p Pointer
	p.Role = r
	p.APIKey = value("doveadm_api_key = ")
	greeting, ok := bytes.CutSuffix([]byte(value("login_greeting = Keepia ready ")), []byte(" %{env:KEEPIA_START}"))
	if !ok {
		return Pointer{}, ErrInvalid
	}
	p.Marker = string(greeting)
	first := "ssl_client_cert_file = "
	file := "/client.pem"
	if r == Store {
		first, file = "crypt_global_public_key_file = ", "/mail-crypt-public.pem"
	}
	set, ok := bytes.CutSuffix([]byte(value(first+Mount(r)+"/sets/")), []byte(file))
	if !ok {
		return Pointer{}, ErrInvalid
	}
	n, err := strconv.ParseUint(string(set), 10, 64)
	if err != nil || setName(n) != string(set) {
		return Pointer{}, ErrInvalid
	}
	p.Set = n
	want, err := p.Render()
	if err != nil || !bytes.Equal(want, raw) {
		return Pointer{}, ErrInvalid
	}
	return p, nil
}

// Digest is the role's set digest (plan, design 3): SHA-256 over the role,
// every set file's name and bytes and keepia.conf rendered without the marker
// and the set number. A new set number or marker alone never changes it, so it
// says whether Dovecot must reload. It reveals neither the key nor material.
func Digest(m Material, p Pointer) (string, error) {
	if m.Role != p.Role || !p.valid() {
		return "", ErrInvalid
	}
	h := sha256.New()
	field := func(b []byte) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(b)))
		h.Write(n[:])
		h.Write(b)
	}
	field([]byte("keepia-dovecot-set-v1"))
	field([]byte(p.Role))
	for _, f := range m.files() {
		field([]byte(f.name))
		field(f.data)
	}
	field(render(p.Role, "0", p.APIKey, "00000000000000000000000000000000"))
	return hex.EncodeToString(h.Sum(nil)), nil
}
