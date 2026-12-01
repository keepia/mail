// Package publictlsfixture generates bounded synthetic keys only for tests.
package publictlsfixture

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"math/big"
	"testing"
	"time"
)

// Now is the injected synthetic certificate clock.
var Now = time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)

// Key generates one bounded synthetic P-256 signer.
func Key(tb testing.TB) *ecdsa.PrivateKey {
	tb.Helper()
	k, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		tb.Fatal(e)
	}
	return k
}

// Bundle emits exactly one key and a valid leaf-first, root-included chain.
func Bundle(tb testing.TB, key crypto.Signer, names []string, padding int) []byte {
	return BundleAt(tb, key, names, padding, Now)
}

// BundleAt supports an actual CLI process without a production clock override.
func BundleAt(tb testing.TB, key crypto.Signer, names []string, padding int, now time.Time) []byte {
	return BundleWithLeaf(tb, key, names, padding, now, nil)
}

// BundleWithLeaf permits deliberately invalid, signed leaf constraints.
func BundleWithLeaf(tb testing.TB, key crypto.Signer, names []string, padding int, now time.Time, modify func(*x509.Certificate)) []byte {
	tb.Helper()
	caKey := Key(tb)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "synthetic public TLS CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(365 * 24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, MaxPathLenZero: true}
	root, e := x509.CreateCertificate(rand.Reader, ca, ca, caKey.Public(), caKey)
	if e != nil {
		tb.Fatal(e)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "synthetic mail TLS"}, DNSNames: names, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(90 * 24 * time.Hour), BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if padding > 0 {
		leaf.ExtraExtensions = []pkix.Extension{{Id: asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 55555, 1}, Value: make([]byte, padding)}}
	}
	if modify != nil {
		modify(leaf)
	}
	der, e := x509.CreateCertificate(rand.Reader, leaf, ca, key.Public(), caKey)
	if e != nil {
		tb.Fatal(e)
	}
	priv, e := x509.MarshalPKCS8PrivateKey(key)
	if e != nil {
		tb.Fatal(e)
	}
	b := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: priv})
	b = append(b, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	return append(b, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root})...)
}
