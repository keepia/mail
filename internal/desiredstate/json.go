package desiredstate

import (
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strconv"
	"unicode/utf8"
)

// DecodeJSON reads an exact, closed wire schema into a nonnil struct pointer.
// Callers bound the input first. Null is allowed only for pointer fields; every
// field is mandatory, and unknown or duplicate members are refused.
func DecodeJSON(data []byte, dst any) error { return strictJSON(data, dst) }

// Read one value directly into its exact wire type. Unlike Unmarshal this rejects
// duplicate/omitted members, null arrays/scalars and case-insensitive field names.
// Nesting is bounded by the schema, not by attacker-controlled generic objects.
func strictJSON(data []byte, dst any) error {
	return schemaJSON(data, dst, newSchemaDecoder)
}

// Only DecodeStore consumes this view, synchronously before returning owned
// typed data. Generic DecodeJSON and TLS envelopes retain owned RawMessages.
func storeEnvelopeView(data []byte, dst *StoreEnvelope) error {
	return schemaJSON(data, dst, newEnvelopeDecoder)
}

func schemaJSON(data []byte, dst any, decoder func([]byte) schemaDecoder) error {
	if !utf8.Valid(data) {
		return ErrInvalid
	}
	d := decoder(data)
	if err := readValue(d, reflect.ValueOf(dst).Elem()); err != nil {
		return ErrInvalid
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return ErrInvalid
	}
	return nil
}

var rawType = reflect.TypeFor[json.RawMessage]()

type schemaDecoder interface {
	Token() (json.Token, error)
	More() bool
	Raw() ([]byte, error)
}

func readValue(d schemaDecoder, v reflect.Value) error {
	if v.Type() == rawType {
		raw, err := d.Raw()
		if err != nil {
			return ErrInvalid
		}
		v.SetBytes(raw)
		return nil
	}
	tok, err := d.Token()
	if err != nil {
		return ErrInvalid
	}
	return assignValue(d, v, tok)
}
func assignValue(d schemaDecoder, v reflect.Value, tok any) error {
	if v.Kind() == reflect.Pointer {
		if tok == nil {
			return nil
		}
		v.Set(reflect.New(v.Type().Elem()))
		return assignValue(d, v.Elem(), tok)
	}
	switch v.Kind() {
	case reflect.Struct:
		if tok != json.Delim('{') {
			return ErrInvalid
		}
		seen := make([]bool, v.NumField())
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return ErrInvalid
			}
			found := -1
			for i := 0; i < v.NumField(); i++ {
				if key == v.Type().Field(i).Tag.Get("json") {
					found = i
					break
				}
			}
			if found < 0 || seen[found] {
				return ErrInvalid
			}
			seen[found] = true
			if err := readValue(d, v.Field(found)); err != nil {
				return err
			}
		}
		for _, s := range seen {
			if !s {
				return ErrInvalid
			}
		}
		end, err := d.Token()
		if err != nil || end != json.Delim('}') {
			return ErrInvalid
		}
	case reflect.Slice:
		if tok != json.Delim('[') {
			return ErrInvalid
		}
		v.Set(reflect.MakeSlice(v.Type(), 0, 0))
		for d.More() {
			if v.Len() >= 100000 {
				return ErrInvalid
			}
			item := reflect.New(v.Type().Elem()).Elem()
			if err := readValue(d, item); err != nil {
				return err
			}
			v.Set(reflect.Append(v, item))
		}
		end, err := d.Token()
		if err != nil || end != json.Delim(']') {
			return ErrInvalid
		}
	case reflect.String:
		s, ok := tok.(string)
		if !ok {
			return ErrInvalid
		}
		v.SetString(s)
	case reflect.Bool:
		b, ok := tok.(bool)
		if !ok {
			return ErrInvalid
		}
		v.SetBool(b)
	case reflect.Int, reflect.Int64:
		n, ok := tok.(json.Number)
		if !ok {
			return ErrInvalid
		}
		value, err := strconv.ParseInt(string(n), 10, v.Type().Bits())
		if err != nil {
			return ErrInvalid
		}
		v.SetInt(value)
	case reflect.Uint64:
		n, ok := tok.(json.Number)
		if !ok {
			return ErrInvalid
		}
		value, err := strconv.ParseUint(string(n), 10, 64)
		if err != nil {
			return ErrInvalid
		}
		v.SetUint(value)
	default:
		return ErrInvalid
	}
	return nil
}
