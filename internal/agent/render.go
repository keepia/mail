package agent

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/netip"
	"slices"
	"time"

	"github.com/keepia/mail/internal/agentprotocol"
	"github.com/keepia/mail/internal/desiredstate"
	"github.com/keepia/mail/internal/edgereplica"
	"github.com/keepia/mail/internal/gate"
	"github.com/keepia/mail/internal/gatebundle"
	"github.com/keepia/mail/internal/pki"
	"github.com/keepia/mail/internal/privatefile"
)

type renderedFile struct {
	stage, name string
	volume      Volume
}

// Names are compiled; no wire string is ever used as a file path.
var renderedFiles = []renderedFile{
	{"store-users", "users", StoreDovecot}, {"store-master", "master", StoreDovecot},
	{"store-crypt-private", "mail-crypt-private.pem", StoreDovecot}, {"store-crypt-public", "mail-crypt-public.pem", StoreDovecot},
	{"store-trust", "trust.pem", StoreDovecot}, {"store-config", "keepia.conf", StoreDovecot},
	{"edge-tls", "client.pem", EdgeDovecot}, {"edge-trust", "trust.pem", EdgeDovecot}, {"edge-config", "keepia.conf", EdgeDovecot},
}

func stageName(kind string) (string, bool) {
	switch kind {
	case "agent":
		return "agent.json", true
	case "edge":
		return "edge.json", true
	case "edge-dovecot":
		return "edge-dovecot.json", true
	case "store":
		return "store.json", true
	}
	return "", false
}
func stageNames() []string {
	names := []string{}
	for _, k := range []string{"agent", "edge", "edge-dovecot", "store"} {
		n, _ := stageName(k)
		names = append(names, n, n+".tmp")
	}
	for _, f := range renderedFiles {
		names = append(names, f.stage, f.stage+".tmp")
	}
	return names
}

type candidate struct {
	manifest       agentprotocol.Manifest
	trust          []heldTrust
	certificates   map[string][]byte
	gateBundle     *gatebundle.Bundle
	routes         []byte
	routeDigest    string
	materialDigest string
	nonempty       bool
	storeID        int64
}

func (a *Agent) validateManifest(raw []byte) (agentprotocol.Manifest, error) {
	var m agentprotocol.Manifest
	if len(raw) > agentprotocol.MaxManifest || desiredstate.DecodeJSON(raw, &m) != nil || m.Version != 1 || m.DeploymentID != a.id.state.DeploymentID || m.ServerID != a.id.state.ServerID || m.Generation <= 0 || !agentprotocol.Supports(m.Release, a.cfg.Release, "1") || !slices.Equal(m.CompatibleReleases, agentprotocol.Compatible(m.Release)) {
		return m, ErrPublication
	}
	kinds := agentprotocol.Kinds(a.cfg.Roles)
	if len(m.Bundles) != len(kinds) {
		return m, ErrPublication
	}
	receipts := make([]Receipt, 0, len(kinds))
	for i, b := range m.Bundles {
		limit := agentprotocol.MaxRoleResponse
		if b.Kind == "agent" || b.Kind == "edge-dovecot" {
			limit = desiredstate.MaxMetadataBytes
		}
		if b.Kind != kinds[i] || b.Bytes <= 0 || b.Bytes > limit {
			return m, ErrPublication
		}
		if _, e := agentprotocol.Digest(b.SHA256); e != nil {
			return m, ErrPublication
		}
		receipts = append(receipts, Receipt{b.Kind, b.SHA256})
	}
	s := a.journal.State()
	if m.Generation < s.HighestGeneration || m.Generation == s.HighestGeneration && !slices.Equal(receipts, s.Digests) {
		return m, a.journal.rejectRollback()
	}
	return m, nil
}
func (a *Agent) validateRole(c *candidate, b agentprotocol.Bundle, raw []byte) error {
	if len(raw) != b.Bytes || sum(raw) != b.SHA256 {
		return ErrPublication
	}
	dep, sid, g := a.id.state.DeploymentID, a.id.state.ServerID, c.manifest.Generation
	switch b.Kind {
	case "agent", "edge-dovecot":
		if desiredstate.ValidateTLS(raw, dep, sid, g, b.Kind, a.now()) != nil {
			return ErrPublication
		}
		var env desiredstate.TLSEnvelope
		var p desiredstate.TLSPayload
		if json.Unmarshal(raw, &env) != nil || json.Unmarshal(env.Payload, &p) != nil {
			return ErrPublication
		}
		if e := a.acceptTrust(c, p.Trust); e != nil {
			return e
		}
		kind := b.Kind
		leaf, key, e := a.matchCertificate(kind, p.Certificates)
		if e != nil {
			return e
		}
		c.certificates[kind] = leaf.Raw
		if kind == "edge-dovecot" {
			material, e := keyPEM(key)
			if e != nil {
				return e
			}
			material = append(material, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Raw})...)
			return a.stageFiles(map[string][]byte{"edge-tls": material, "edge-trust": trustPEM(p.Trust), "edge-config": []byte("# Agent material interface; service activation is incomplete.\nssl_client_cert_file = /var/lib/keepia/edge-dovecot/client.pem\nssl_client_key_file = /var/lib/keepia/edge-dovecot/client.pem\nssl_client_ca_file = /var/lib/keepia/edge-dovecot/trust.pem\n")})
		}
	case "store":
		// Read only the store selector before shared validation; do not retain
		// another full RawMessage while that validator decodes the bounded body.
		// This preliminary read grants nothing: the exact closed validator below
		// rejects duplicates/unknown fields and checks every identity/reference.
		var selector struct {
			StoreID int64 `json:"store_id"`
		}
		if json.Unmarshal(raw, &selector) != nil {
			return ErrPublication
		}
		if a.id.state.StoreID > 0 && selector.StoreID != a.id.state.StoreID {
			return ErrPublication
		}
		c.storeID = selector.StoreID
		p, e := desiredstate.DecodeStore(raw, dep, sid, selector.StoreID, g, a.now())
		if e != nil {
			return ErrPublication
		}
		name, e := pki.GateName(a.cfg.Name, "store")
		if e != nil || p.GateName != name {
			return ErrPublication
		}
		if e = a.acceptTrust(c, p.Trust); e != nil {
			return e
		}
		leaf, key, e := a.matchCertificate("store-gate", p.Certificates)
		if e != nil {
			return e
		}
		c.certificates["store-gate"] = leaf.Raw
		bundle, e := makeBundle(leaf, key, p.Trust)
		if e != nil {
			return e
		}
		c.gateBundle = bundle
		c.materialDigest = materialDigest(bundle)
		if e := a.stageUsers(p.Users); e != nil {
			return e
		}
		return a.stageFiles(map[string][]byte{"store-master": []byte(p.MasterUser + ":" + p.MasterHash + "\n"), "store-crypt-private": []byte(p.MailCryptPrivate), "store-crypt-public": []byte(p.MailCryptPublic), "store-trust": trustPEM(p.Trust), "store-config": []byte("# Agent material interface; full mail policy belongs to role configuration.\nmail_uid = 1000\nmail_gid = 1000\n")})
	case "edge":
		info, e := edgereplica.Inspect(raw, edgereplica.Identity{DeploymentID: dep, EdgeServerID: sid, EdgeGateIP: a.cfg.EdgeGateIP}, a.now())
		if e != nil || info.Generation != uint64(g) { // #nosec G115 -- manifest validates positive signed G.
			return ErrPublication
		}
		c.nonempty = info.Mailboxes > 0
		if a.journal.State().NonemptyHistory && !c.nonempty {
			return ErrRecovery
		}
		tr := desiredstate.Trust{Anchor: "store-client", AnchorDER: info.Material.AnchorDER, CRLDER: info.Material.CRLDER, Generation: g}
		if e = a.acceptTrust(c, []desiredstate.Trust{tr}); e != nil {
			return e
		}
		c.routes, e = renderRoutes(info.Stores, a.cfg.Mesh)
		if e != nil {
			return e
		}
		routes, e := gate.ValidateEgress(c.routes, a.cfg.Mesh)
		if e != nil {
			return ErrPublication
		}
		c.routeDigest = gate.RouteDigest(routes)
	default:
		return ErrPublication
	}
	return nil
}
func (a *Agent) stageFiles(files map[string][]byte) error {
	for name, raw := range files {
		allowed := false
		for _, f := range renderedFiles {
			if name == f.stage {
				allowed = true
			}
		}
		if !allowed || a.staging.Write(name, raw, 0600) != nil {
			return ErrPublication
		}
	}
	return nil
}
func (a *Agent) acceptTrust(c *candidate, trust []desiredstate.Trust) error {
	for _, tr := range trust {
		if tr.Generation != c.manifest.Generation {
			return ErrPublication
		}
		ad, e := decodeDER(tr.AnchorDER, 4096)
		if e != nil {
			return e
		}
		ld, e := decodeDER(tr.CRLDER, 32768)
		if e != nil {
			return e
		}
		n := heldTrust{tr.Anchor, ad, ld}
		anchor, list, e := parseTrust(n, a.now())
		if e != nil || !anchorIdentity(anchor, a.id.state.DeploymentID, tr.Anchor) {
			return ErrPublication
		}
		for _, existing := range c.trust {
			if existing.Name == tr.Anchor {
				if !bytes.Equal(existing.Anchor, ad) || !bytes.Equal(existing.List, ld) {
					return ErrPublication
				}
				goto next
			}
		}
		if held, ok := a.id.trust(tr.Anchor); ok {
			ha, hl, e := parseTrust(held, time.Time{})
			if e != nil || !bytes.Equal(ha.Raw, anchor.Raw) {
				return ErrRecovery
			}
			if _, e = pki.VerifyCRL(ld, anchor, hl, a.now()); e != nil {
				if listRollback(e) {
					return a.journal.rejectRollback()
				}
				return ErrRecovery
			}
		}
		for _, held := range a.journal.State().Trust {
			if held.Anchor == tr.Anchor && held.AnchorSHA256 != sum(ad) {
				return ErrRecovery
			}
		}
		if a.journal.trustRegressed([]TrustReceipt{{Anchor: tr.Anchor, AnchorSHA256: sum(ad), Number: list.Number.Int64(), ListSHA256: sum(ld)}}) {
			return a.journal.rejectRollback()
		}
		c.trust = append(c.trust, n)
	next:
	}
	return nil
}
func (a *Agent) matchCertificate(kind string, certs []desiredstate.Certificate) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	if len(certs) != 1 {
		return nil, nil, ErrNotReady
	}
	k := a.id.key(kind)
	if k == nil {
		return nil, nil, ErrRecovery
	}
	der, e := decodeDER(certs[0].LeafDER, 4096)
	if e != nil {
		return nil, nil, e
	}
	leaf, e := x509.ParseCertificate(der)
	if e != nil {
		return nil, nil, ErrPublication
	}
	for _, raw := range [][]byte{k.Pending, k.Current} {
		if len(raw) == 0 {
			continue
		}
		key, e := parseKey(raw)
		if e == nil && key.PublicKey.Equal(leaf.PublicKey) {
			return leaf, key, nil
		}
	}
	return nil, nil, ErrPublication
}
func keyPEM(key *ecdsa.PrivateKey) ([]byte, error) {
	der, e := x509.MarshalPKCS8PrivateKey(key)
	if e != nil {
		return nil, ErrPublication
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}
func trustPEM(trust []desiredstate.Trust) []byte {
	var b []byte
	for _, tr := range trust {
		der, _ := base64.StdEncoding.DecodeString(tr.AnchorDER)
		b = append(b, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	return b
}
func makeBundle(leaf *x509.Certificate, key *ecdsa.PrivateKey, trust []desiredstate.Trust) (*gatebundle.Bundle, error) {
	b := &gatebundle.Bundle{Key: key, Anchors: map[pki.AnchorName]*x509.Certificate{}, Lists: map[pki.AnchorName][]byte{}}
	for _, t := range trust {
		ad, _ := decodeDER(t.AnchorDER, 4096)
		a, e := x509.ParseCertificate(ad)
		if e != nil {
			return nil, ErrPublication
		}
		ld, _ := decodeDER(t.CRLDER, 32768)
		b.Anchors[pki.AnchorName(t.Anchor)] = a
		b.Lists[pki.AnchorName(t.Anchor)] = ld
	}
	b.Chain = []*x509.Certificate{leaf, b.Anchors[pki.AnchorService]}
	if gatebundle.CheckPublicSize(b) != nil {
		return nil, ErrPublication
	}
	return b, nil
}
func materialDigest(b *gatebundle.Bundle) string {
	tr := []gate.StatusTrust{}
	for n, anchor := range b.Anchors {
		l, _ := x509.ParseRevocationList(b.Lists[n])
		tr = append(tr, gate.StatusTrust{Anchor: string(n), AnchorSHA256: sum(anchor.Raw), ListSHA256: sum(l.Raw), Number: l.Number.String()})
	}
	slices.SortFunc(tr, func(a, b gate.StatusTrust) int { return stringsCompare(a.Anchor, b.Anchor) })
	raw, _ := json.Marshal(struct {
		Leaf  string             `json:"leaf_sha256"`
		Trust []gate.StatusTrust `json:"trust"`
	}{sum(b.Leaf().Raw), tr})
	return sum(raw)
}
func renderRoutes(stores []edgereplica.Store, mesh []netip.Prefix) ([]byte, error) {
	type entry struct {
		Port   int    `json:"port"`
		Remote string `json:"remote"`
		Store  string `json:"store"`
	}
	entries := []entry{}
	active := 0
	for _, s := range stores {
		if s.Removed || s.State != "active" {
			continue
		}
		active++
		if active > 64 || s.EgressPort == nil || *s.EgressPort < 20000 || *s.EgressPort > 29996 || *s.EgressPort%4 != 0 {
			return nil, ErrPublication
		}
		var ip netip.Addr
		for _, p := range []*string{s.GateIPv4, s.GateIPv6} {
			if p != nil && !ip.IsValid() {
				var e error
				ip, e = netip.ParseAddr(*p)
				if e != nil {
					return nil, ErrPublication
				}
			}
		}
		for offset, port := range []uint16{7143, 7110, 7024} {
			entries = append(entries, entry{*s.EgressPort + offset, netip.AddrPortFrom(ip, port).String(), s.GateName})
		}
	}
	slices.SortFunc(entries, func(a, b entry) int { return a.Port - b.Port })
	raw, e := json.Marshal(struct {
		Version   int     `json:"version"`
		Listeners []entry `json:"listeners"`
	}{1, entries})
	if e != nil {
		return nil, ErrPublication
	}
	if _, e = gate.ValidateEgress(raw, mesh); e != nil {
		return nil, ErrPublication
	}
	return raw, nil
}
func readStage(d *privatefile.Dir, kind string) ([]byte, error) {
	n, ok := stageName(kind)
	if !ok {
		return nil, ErrPublication
	}
	return d.Read(n, agentprotocol.MaxRoleResponse, 0600)
}
