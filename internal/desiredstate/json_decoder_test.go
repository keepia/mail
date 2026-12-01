package desiredstate

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// The legacy decoder supplies an independent token/RawMessage implementation to
// the unchanged shared schema walk, including its exact closed-field rules.
type referenceSchemaDecoder struct{ *json.Decoder }

func (d referenceSchemaDecoder) Raw() ([]byte, error) {
	var raw json.RawMessage
	err := d.Decode(&raw)
	return raw, err
}

func referenceSchema(data []byte, dst any) error {
	if !utf8.Valid(data) {
		return ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := readValue(referenceSchemaDecoder{d}, reflect.ValueOf(dst).Elem()); err != nil {
		return ErrInvalid
	}
	if _, err := d.Token(); err != io.EOF {
		return ErrInvalid
	}
	return nil
}

type decoderContract struct {
	Text   string          `json:"text"`
	Signed int64           `json:"signed"`
	Count  int             `json:"count"`
	Uint   uint64          `json:"uint"`
	Yes    bool            `json:"yes"`
	No     bool            `json:"no"`
	Ptr    *string         `json:"ptr"`
	Rows   []int           `json:"rows"`
	Raw    json.RawMessage `json:"raw"`
}

func TestSchemaDecoderCompatibility(t *testing.T) {
	valid := `{"text":"owned\u0061\ud800","signed":-9223372036854775808,"count":12,"uint":18446744073709551615,"yes":true,"no":false,"ptr":null,"rows":[1,2],"raw":{"x":[true,null,3]}}`
	cases := []struct {
		name, wire string
		valid      bool
	}{
		{"valid", valid, true},
		{"pointer", strings.Replace(valid, `"ptr":null`, `"ptr":"owned-pointer"`, 1), true},
		{"empty-array", strings.Replace(valid, `"rows":[1,2]`, `"rows":[]`, 1), true},
		{"escaped-key", strings.Replace(valid, `"text"`, `"te\u0078t"`, 1), true},
		{"space", " \n" + valid + "\t ", true},
		{"unknown", strings.Replace(valid, `"text":`, `"unknown":0,"text":`, 1), false},
		{"duplicate-escaped", strings.Replace(valid, `"text":`, `"te\u0078t":"first","text":`, 1), false},
		{"missing", strings.Replace(valid, `"count":12,`, "", 1), false},
		{"wrong-case", strings.Replace(valid, `"text"`, `"Text"`, 1), false},
		{"null-scalar", strings.Replace(valid, `"count":12`, `"count":null`, 1), false},
		{"null-array", strings.Replace(valid, `"rows":[1,2]`, `"rows":null`, 1), false},
		{"wrong-type", strings.Replace(valid, `"yes":true`, `"yes":"true"`, 1), false},
		{"fraction", strings.Replace(valid, `"count":12`, `"count":1.2`, 1), false},
		{"exponent", strings.Replace(valid, `"count":12`, `"count":1e2`, 1), false},
		{"signed-overflow", strings.Replace(valid, `-9223372036854775808`, `9223372036854775808`, 1), false},
		{"unsigned-overflow", strings.Replace(valid, `18446744073709551615`, `18446744073709551616`, 1), false},
		{"unsigned-negative", strings.Replace(valid, `18446744073709551615`, `-1`, 1), false},
		{"array-limit", strings.Replace(valid, `"rows":[1,2]`, `"rows":[`+strings.Repeat("0,", 100000)+`0]`, 1), false},
		{"nested-wrong-type", strings.Replace(valid, `"rows":[1,2]`, `"rows":[[1]]`, 1), false},
		{"depth", strings.Replace(valid, `{"x":[true,null,3]}`, strings.Repeat("[", 10001)+"0"+strings.Repeat("]", 10001), 1), false},
		{"invalid-utf8", strings.Replace(valid, "owned", "\xff", 1), false},
		{"trailing-value", valid + `{}`, false},
		{"trailing-invalid", valid + `!`, false},
		{"comma", strings.Replace(valid, `"rows":[1,2]`, `"rows":[1,2,]`, 1), false},
		{"broken-escape", strings.Replace(valid, `\u0061`, `\u00zz`, 1), false},
	}
	check := func(t *testing.T, wire []byte, valid bool) {
		t.Helper()
		var got, want decoderContract
		actual, reference := DecodeJSON(wire, &got), referenceSchema(wire, &want)
		if (actual == nil) != valid || (reference == nil) != valid {
			t.Fatalf("acceptance actual=%v reference=%v valid=%v", actual, reference, valid)
		}
		if valid {
			clear(wire)
			if !reflect.DeepEqual(got, want) {
				t.Fatal("decoded value differs from legacy or aliases input")
			}
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { check(t, []byte(tc.wire), tc.valid) })
	}
	t.Run("all-truncations", func(t *testing.T) {
		for i := range len(valid) {
			check(t, []byte(valid[:i]), false)
		}
	})
}
