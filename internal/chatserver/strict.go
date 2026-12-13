package chatserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
)

// CheckKeys is the pre-pass of a strict decode into v, run on both sides
// of the protocol: it refuses an object that repeats a key, and an object
// key of a struct that is not byte-equal to one of its fields' JSON names.
// encoding/json alone takes the last of a repeated key and matches names
// without regard to case, so {"text":"a","TEXT":"b"} would decode as "b".
// Map keys are only checked for repeats. It does not check types or the
// end of the input; the decode after it does.
func CheckKeys(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return checkValue(dec, reflect.TypeOf(v), 0)
}

// maxDepth bounds nesting: no message of the protocol nests deeper than a
// few levels, and the body comes from a peer in central mode.
const maxDepth = 32

// checkValue reads one value from dec, checking its object keys against t
// (nil when the value's type is not known: keys are then only checked for
// repeats).
func checkValue(dec *json.Decoder, t reflect.Type, depth int) error {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return nil // a scalar
	}
	if depth >= maxDepth {
		return fmt.Errorf("nested deeper than %d", maxDepth)
	}
	switch d {
	case '{':
		var fields map[string]reflect.Type
		var elem reflect.Type
		switch {
		case t == nil:
		case t.Kind() == reflect.Struct:
			fields = jsonFields(t)
		case t.Kind() == reflect.Map:
			elem = t.Elem()
		default:
			t = nil // not an object: the decode refuses it
		}
		seen := map[string]bool{}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return err
			}
			k, _ := kt.(string)
			if seen[k] {
				return fmt.Errorf("the key %q appears twice", k)
			}
			seen[k] = true
			next := elem
			if fields != nil {
				ft, ok := fields[k]
				if !ok {
					return fmt.Errorf("the key %q is not a field", k)
				}
				next = ft
			}
			if err := checkValue(dec, next, depth+1); err != nil {
				return err
			}
		}
	case '[':
		var elem reflect.Type
		if t != nil && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
			elem = t.Elem()
		}
		for dec.More() {
			if err := checkValue(dec, elem, depth+1); err != nil {
				return err
			}
		}
	default:
		return errors.New("unexpected delimiter")
	}
	_, err = dec.Token() // the closing delimiter
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// jsonFields is t's exported fields by JSON name. A type that decodes
// itself (time.Time) has no keys to check: its fields map is empty, which
// refuses any key, as its own decode would.
func jsonFields(t reflect.Type) map[string]reflect.Type {
	out := map[string]reflect.Type{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name := f.Name
		if tag, ok := f.Tag.Lookup("json"); ok {
			n, _, _ := strings.Cut(tag, ",")
			if n == "-" {
				continue
			}
			if n != "" {
				name = n
			}
		}
		out[name] = f.Type
	}
	return out
}
