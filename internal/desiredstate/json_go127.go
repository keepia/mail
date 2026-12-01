//go:build go1.27

package desiredstate

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
)

// Keep the shared schema walk and v1 token meanings, but let jsontext borrow the
// bounded input while decoding. encoding/json.Decoder deliberately hides this
// bytes.Buffer fast path and grows another complete buffer for RawMessage.
// No borrowed bytes escape: Raw clones its value and Token.String owns strings.
func newSchemaDecoder(data []byte) schemaDecoder { return newDirectSchemaDecoder(data) }

func newDirectSchemaDecoder(data []byte) directSchemaDecoder {
	return directSchemaDecoder{jsontext.NewDecoder(bytes.NewBuffer(data),
		jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true))}
}

type directSchemaDecoder struct{ *jsontext.Decoder }

func (d directSchemaDecoder) Raw() ([]byte, error) {
	v, err := d.ReadValue()
	if err != nil {
		return nil, err
	}
	return bytes.Clone(v), nil
}

func (d directSchemaDecoder) More() bool {
	k := d.PeekKind()
	return k != '}' && k != ']' && k != 0
}

func (d directSchemaDecoder) Token() (json.Token, error) {
	t, err := d.ReadToken()
	if err != nil {
		return nil, err
	}
	switch t.Kind() {
	case '{', '}', '[', ']':
		return json.Delim(t.Kind()), nil
	case '"':
		return t.String(), nil
	case '0':
		return json.Number(t.String()), nil
	case 't':
		return true, nil
	case 'f':
		return false, nil
	case 'n':
		return nil, nil
	default:
		return nil, ErrInvalid
	}
}

// The view is a checked span of the caller's input, not jsontext's temporary
// ReadValue buffer (which may be invalidated by its next call).
func newEnvelopeDecoder(data []byte) schemaDecoder {
	return envelopeSchemaDecoder{newDirectSchemaDecoder(data), data}
}

type envelopeSchemaDecoder struct {
	directSchemaDecoder
	input []byte
}

func (d envelopeSchemaDecoder) Raw() ([]byte, error) {
	value, err := d.ReadValue()
	if err != nil {
		return nil, err
	}
	end := d.InputOffset()
	if end < int64(len(value)) || end > int64(len(d.input)) {
		return nil, ErrInvalid
	}
	view := d.input[end-int64(len(value)) : end]
	if !bytes.Equal(view, value) {
		return nil, ErrInvalid
	}
	return view, nil
}
