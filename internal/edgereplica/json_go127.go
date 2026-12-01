//go:build go1.27

package edgereplica

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"reflect"
	"strconv"
	"unicode/utf8"
)

// Read one value directly into its exact wire type. Unlike Unmarshal this rejects
// duplicate/omitted members, null arrays/scalars and case-insensitive field names.
// Nesting is bounded by the schema, not by attacker-controlled generic objects.
func strictJSON(data []byte, dst any) error { return schemaJSON(data, dst, false) }

// decode consumes the envelope view before returning its fully owned snapshot.
func envelopeView(data []byte, dst *Envelope) error { return schemaJSON(data, dst, true) }

type valueDecoder struct {
	*jsontext.Decoder
	input []byte
}

func schemaJSON(data []byte, dst any, borrow bool) error {
	if !utf8.Valid(data) {
		return errInvalid
	}
	// Preserve the v1 escape behavior; the raw UTF-8 check above still applies.
	// Our fixed-schema presence masks reject duplicates, including escaped names.
	// jsontext reads a bytes.Buffer directly. A generic reader would allocate
	// another growing copy of the complete envelope before reading its payload.
	// Generic schemas own RawMessages; only the synchronous envelope view
	// below may retain a checked span of this unchanged caller input.
	d := &valueDecoder{Decoder: jsontext.NewDecoder(bytes.NewBuffer(data), jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true))}
	if borrow {
		d.input = data
	}
	if err := readValue(d, reflect.ValueOf(dst).Elem()); err != nil {
		return errInvalid
	}
	if _, err := d.ReadToken(); !errors.Is(err, io.EOF) {
		return errInvalid
	}
	return nil
}

func readValue(d *valueDecoder, v reflect.Value) error {
	if v.Type() == rawType {
		raw, err := d.ReadValue()
		if err != nil {
			return errInvalid
		}
		if d.input == nil {
			v.SetBytes(bytes.Clone(raw))
		} else {
			// Keep a checked caller-input span; never retain ReadValue's temporary
			// buffer across subsequent calls to the decoder.
			end := d.InputOffset()
			if end < int64(len(raw)) || end > int64(len(d.input)) {
				return errInvalid
			}
			view := d.input[end-int64(len(raw)) : end]
			if !bytes.Equal(view, raw) {
				return errInvalid
			}
			v.SetBytes(view)
		}
		return nil
	}
	tok, err := d.ReadToken()
	if err != nil {
		return errInvalid
	}
	return assignValue(d, v, tok)
}
func assignValue(d *valueDecoder, v reflect.Value, tok jsontext.Token) error {
	if v.Kind() == reflect.Pointer {
		if tok.Kind() == 'n' {
			return nil
		}
		v.Set(reflect.New(v.Type().Elem()))
		return assignValue(d, v.Elem(), tok)
	}
	switch v.Kind() {
	case reflect.Struct:
		if tok.Kind() != '{' {
			return errInvalid
		}
		var seen uint64
		fields := wireFields[v.Type()]
		for d.PeekKind() != '}' {
			key, err := d.ReadToken()
			if err != nil {
				return errInvalid
			}
			if key.Kind() != '"' {
				return errInvalid
			}
			found, known := fields[key.String()]
			if !known || seen&(uint64(1)<<found) != 0 {
				return errInvalid
			}
			seen |= uint64(1) << found
			if err := readValue(d, v.Field(found)); err != nil {
				return err
			}
		}
		if seen != (uint64(1)<<v.NumField())-1 {
			return errInvalid
		}
		end, err := d.ReadToken()
		if err != nil || end.Kind() != '}' {
			return errInvalid
		}
	case reflect.Slice:
		if tok.Kind() != '[' {
			return errInvalid
		}
		if v.IsNil() {
			v.Set(reflect.MakeSlice(v.Type(), 0, 0))
		} else {
			v.Clear()
			v.SetLen(0)
		}
		for d.PeekKind() != ']' {
			if v.Len() >= MaxRecords {
				return errInvalid
			}
			v.Grow(1)
			v.SetLen(v.Len() + 1)
			v.Index(v.Len() - 1).SetZero()
			if err := readValue(d, v.Index(v.Len()-1)); err != nil {
				return err
			}
		}
		end, err := d.ReadToken()
		if err != nil || end.Kind() != ']' {
			return errInvalid
		}
	case reflect.String:
		if tok.Kind() != '"' {
			return errInvalid
		}
		v.SetString(tok.String())
	case reflect.Bool:
		if tok.Kind() != 't' && tok.Kind() != 'f' {
			return errInvalid
		}
		v.SetBool(tok.Kind() == 't')
	case reflect.Int, reflect.Int64:
		if tok.Kind() != '0' {
			return errInvalid
		}
		value, err := strconv.ParseInt(tok.String(), 10, v.Type().Bits())
		if err != nil {
			return errInvalid
		}
		v.SetInt(value)
	case reflect.Uint64:
		if tok.Kind() != '0' {
			return errInvalid
		}
		value, err := strconv.ParseUint(tok.String(), 10, 64)
		if err != nil {
			return errInvalid
		}
		v.SetUint(value)
	default:
		return errInvalid
	}
	return nil
}
