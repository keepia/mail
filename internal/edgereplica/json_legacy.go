//go:build !go1.27

package edgereplica

func strictJSON(data []byte, dst any) error { return legacyStrictJSON(data, dst) }

// The legacy fallback remains owned, preserving its existing semantics.
func envelopeView(data []byte, dst *Envelope) error { return legacyStrictJSON(data, dst) }
