// Package dovecotset writes the agent's Dovecot material: versioned material
// sets under sets/<seq>/ and the typed keepia.conf pointer that names one of
// them (plan of keepia/mail#2, revision 2, designs 1 and 2). Every file name,
// path and setting is compiled here; wire data supplies only validated bytes
// and tokens. Material is validated before anything is written, because a
// Dovecot reload accepts readable but invalid material (dovecot-reload.md, M3e).
package dovecotset

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"time"
)

// Role is one Dovecot role the agent writes for.
type Role string

// The two Dovecot roles.
const (
	Edge  Role = "edge"
	Store Role = "store"
)

// ErrInvalid refuses material or a pointer before any write.
var ErrInvalid = errors.New("dovecot material refused")

// maxFile bounds every material file.
const maxFile = 16 << 10

// maxAnchors bounds the CA certificates in an edge trust file.
const maxAnchors = 4

// Material is one role's set content. Edge uses ClientPEM (PKCS#8 private key,
// then the leaf certificate) and TrustPEM (CA certificates for
// ssl_client_ca_file, no CRL). Store uses the mail_crypt pair.
type Material struct {
	Role            Role
	ClientPEM       []byte
	TrustPEM        []byte
	CryptPrivatePEM []byte
	CryptPublicPEM  []byte
}

type file struct {
	name string
	data []byte
}

// setNames are the compiled file names of one role's set, in digest order.
func setNames(r Role) []string {
	if r == Edge {
		return []string{"client.pem", "trust.pem"}
	}
	return []string{"mail-crypt-private.pem", "mail-crypt-public.pem"}
}

func (m Material) files() []file {
	if m.Role == Edge {
		return []file{{"client.pem", m.ClientPEM}, {"trust.pem", m.TrustPEM}}
	}
	return []file{{"mail-crypt-private.pem", m.CryptPrivatePEM}, {"mail-crypt-public.pem", m.CryptPublicPEM}}
}

// Validate is the pre-write validation (plan, design 2, B4). Edge: both files
// parse as exactly the expected PEM blocks, the key matches the leaf, and the
// leaf chains to one of accepted (the verified anchors that issue it) and is
// valid at now; the trust file holds only CA certificates valid at now. Store:
// the mail_crypt private key matches its public key.
func (m Material) Validate(accepted []*x509.Certificate, now time.Time) error {
	switch m.Role {
	case Edge:
		if len(m.CryptPrivatePEM) != 0 || len(m.CryptPublicPEM) != 0 {
			return ErrInvalid
		}
		return validateEdge(m.ClientPEM, m.TrustPEM, accepted, now)
	case Store:
		if len(m.ClientPEM) != 0 || len(m.TrustPEM) != 0 {
			return ErrInvalid
		}
		return validateStore(m.CryptPrivatePEM, m.CryptPublicPEM)
	}
	return ErrInvalid
}

// blocks decodes a bounded file of PEM blocks with nothing but whitespace
// around them.
func blocks(raw []byte, limit int) ([]*pem.Block, error) {
	if len(raw) == 0 || len(raw) > maxFile {
		return nil, ErrInvalid
	}
	var out []*pem.Block
	rest := raw
	for len(bytes.TrimSpace(rest)) > 0 {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil || len(b.Headers) != 0 || len(out) == limit {
			return nil, ErrInvalid
		}
		out = append(out, b)
	}
	return out, nil
}

func ecKey(der []byte) (*ecdsa.PrivateKey, error) {
	k, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, ErrInvalid
	}
	ec, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, ErrInvalid
	}
	return ec, nil
}

func validateEdge(client, trust []byte, accepted []*x509.Certificate, now time.Time) error {
	bs, err := blocks(client, 2)
	if err != nil || len(bs) != 2 || bs[0].Type != "PRIVATE KEY" || bs[1].Type != "CERTIFICATE" {
		return ErrInvalid
	}
	key, err := ecKey(bs[0].Bytes)
	if err != nil {
		return err
	}
	leaf, err := x509.ParseCertificate(bs[1].Bytes)
	if err != nil || leaf.IsCA || !key.PublicKey.Equal(leaf.PublicKey) {
		return ErrInvalid
	}
	if len(accepted) == 0 {
		return ErrInvalid
	}
	roots := x509.NewCertPool()
	for _, a := range accepted {
		if a == nil || !a.IsCA {
			return ErrInvalid
		}
		roots.AddCert(a)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return ErrInvalid
	}
	ts, err := blocks(trust, maxAnchors)
	if err != nil || len(ts) == 0 {
		return ErrInvalid
	}
	for _, b := range ts {
		if b.Type != "CERTIFICATE" {
			return ErrInvalid
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil || !c.IsCA || now.Before(c.NotBefore) || now.After(c.NotAfter) {
			return ErrInvalid
		}
	}
	return nil
}

func validateStore(private, public []byte) error {
	pr, err := blocks(private, 1)
	if err != nil || len(pr) != 1 || pr[0].Type != "PRIVATE KEY" {
		return ErrInvalid
	}
	pu, err := blocks(public, 1)
	if err != nil || len(pu) != 1 || pu[0].Type != "PUBLIC KEY" {
		return ErrInvalid
	}
	key, err := ecKey(pr[0].Bytes)
	if err != nil {
		return err
	}
	pub, err := x509.ParsePKIXPublicKey(pu[0].Bytes)
	if err != nil || !key.PublicKey.Equal(pub) {
		return ErrInvalid
	}
	return nil
}
