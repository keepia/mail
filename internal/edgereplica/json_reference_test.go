package edgereplica

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"strconv"
	"unicode/utf8"
)

// Frozen pre-optimization decoder for differential tests. Do not optimize it.
// Read one value directly into its exact wire type. Unlike Unmarshal this rejects
// duplicate/omitted members, null arrays/scalars and case-insensitive field names.
// Nesting is bounded by the schema, not by attacker-controlled generic objects.
func referenceStrictJSON(data []byte, dst any) error {
	if !utf8.Valid(data) {
		return errInvalid
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := referenceReadValue(d, reflect.ValueOf(dst).Elem()); err != nil {
		return errInvalid
	}
	if _, err := d.Token(); err != io.EOF {
		return errInvalid
	}
	return nil
}

var referenceRawType = reflect.TypeFor[json.RawMessage]()

func referenceReadValue(d *json.Decoder, v reflect.Value) error {
	if v.Type() == referenceRawType {
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil {
			return errInvalid
		}
		v.SetBytes(raw)
		return nil
	}
	tok, err := d.Token()
	if err != nil {
		return errInvalid
	}
	return referenceAssignValue(d, v, tok)
}
func referenceAssignValue(d *json.Decoder, v reflect.Value, tok any) error {
	if v.Kind() == reflect.Pointer {
		if tok == nil {
			return nil
		}
		v.Set(reflect.New(v.Type().Elem()))
		return referenceAssignValue(d, v.Elem(), tok)
	}
	switch v.Kind() {
	case reflect.Struct:
		if tok != json.Delim('{') {
			return errInvalid
		}
		seen := make([]bool, v.NumField())
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return errInvalid
			}
			found := -1
			for i := 0; i < v.NumField(); i++ {
				if key == v.Type().Field(i).Tag.Get("json") {
					found = i
					break
				}
			}
			if found < 0 || seen[found] {
				return errInvalid
			}
			seen[found] = true
			if err := referenceReadValue(d, v.Field(found)); err != nil {
				return err
			}
		}
		for _, s := range seen {
			if !s {
				return errInvalid
			}
		}
		end, err := d.Token()
		if err != nil || end != json.Delim('}') {
			return errInvalid
		}
	case reflect.Slice:
		if tok != json.Delim('[') {
			return errInvalid
		}
		v.Set(reflect.MakeSlice(v.Type(), 0, 0))
		for d.More() {
			if v.Len() >= MaxRecords {
				return errInvalid
			}
			item := reflect.New(v.Type().Elem()).Elem()
			if err := referenceReadValue(d, item); err != nil {
				return err
			}
			v.Set(reflect.Append(v, item))
		}
		end, err := d.Token()
		if err != nil || end != json.Delim(']') {
			return errInvalid
		}
	case reflect.String:
		s, ok := tok.(string)
		if !ok {
			return errInvalid
		}
		v.SetString(s)
	case reflect.Bool:
		b, ok := tok.(bool)
		if !ok {
			return errInvalid
		}
		v.SetBool(b)
	case reflect.Int, reflect.Int64:
		n, ok := tok.(json.Number)
		if !ok {
			return errInvalid
		}
		value, err := strconv.ParseInt(string(n), 10, v.Type().Bits())
		if err != nil {
			return errInvalid
		}
		v.SetInt(value)
	case reflect.Uint64:
		n, ok := tok.(json.Number)
		if !ok {
			return errInvalid
		}
		value, err := strconv.ParseUint(string(n), 10, 64)
		if err != nil {
			return errInvalid
		}
		v.SetUint(value)
	default:
		return errInvalid
	}
	return nil
}
