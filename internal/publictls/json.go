package publictls

import (
	"bytes"
	"encoding/json"
	"io"
)

// admitJSON checks the finite schema's maximum container sizes before Unmarshal
// allocates slices. The later exact canonical comparison enforces field names,
// presence, duplicates, types and digest. Token storage is bounded by the already
// capped response; there is no attacker-controlled object or recursion tree.
func admitJSON(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	type frame struct {
		kind  json.Delim
		count int
	}
	stack := make([]frame, 0, 6)
	tokens := 0
	for {
		tok, err := d.Token()
		if err == io.EOF {
			if len(stack) != 0 {
				return ErrInvalid
			}
			return nil
		}
		if err != nil {
			return ErrInvalid
		}
		tokens++
		if tokens > 256 {
			return ErrInvalid
		}
		delim, isDelim := tok.(json.Delim)
		closing := isDelim && (delim == ']' || delim == '}')
		if len(stack) > 0 && !closing {
			f := &stack[len(stack)-1]
			f.count++
			if f.kind == '[' && f.count > MaxNames || f.kind == '{' && f.count > 24 {
				return ErrInvalid
			}
		}
		if isDelim {
			if closing {
				if len(stack) == 0 {
					return ErrInvalid
				}
				stack = stack[:len(stack)-1]
			} else {
				if len(stack) == 6 {
					return ErrInvalid
				}
				stack = append(stack, frame{kind: delim})
			}
		}
	}
}
