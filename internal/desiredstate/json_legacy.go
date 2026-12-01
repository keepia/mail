//go:build !go1.27

package desiredstate

import (
	"bytes"
	"encoding/json"
)

func newSchemaDecoder(data []byte) schemaDecoder {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	return legacySchemaDecoder{d}
}

type legacySchemaDecoder struct{ *json.Decoder }

func (d legacySchemaDecoder) Raw() ([]byte, error) {
	var raw json.RawMessage
	err := d.Decode(&raw)
	return raw, err
}

// The fallback preserves the same synchronous contract with an owned payload.
func newEnvelopeDecoder(data []byte) schemaDecoder { return newSchemaDecoder(data) }
