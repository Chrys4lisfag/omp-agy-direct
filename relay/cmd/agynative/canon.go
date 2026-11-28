package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/bits"
	"sort"
	"strconv"
	"unicode/utf8"
)

// agy.exe serializes requests with Go protojson, so its bytes differ from
// encoding/json in ways this encoder reproduces (raw capture of agy.exe 1.5.19,
// sha256 32cae15a…dfd5e, 2026-11-28):
//
//   - message fields come in declaration order, not sorted;
//   - free-form maps (tool arguments, schema `properties`) are key-sorted;
//   - every comma is followed by a space, colons are not;
//   - `<`, `>`, `&` and non-ASCII text are written raw.
//
// The comma spacing is a protojson build quirk and may differ between agy
// builds; only 1.5.19 was measured.

// ordered is an object whose keys are written in the given order.
type ordered []field

type field struct {
	key   string
	value any
}

// shape names the message a JSON object stands for; it fixes the key order and
// the shape of each child. Keys not listed follow, sorted.
type shape struct {
	order    []string
	children map[string]*shape
	// each is the shape of every value: of a list's elements, or of a map's values.
	each *shape
}

var (
	structShape = &shape{} // google.protobuf.Struct: sorted keys all the way down
	schemaShape = &shape{order: []string{
		"type", "format", "title", "description", "nullable", "enum", "items", "properties", "required",
	}}
	partShape = &shape{
		order: []string{"text", "inlineData", "functionCall", "functionResponse", "thought", "thoughtSignature"},
		children: map[string]*shape{
			"inlineData":       {order: []string{"mimeType", "data"}},
			"functionCall":     {order: []string{"id", "name", "args"}, children: map[string]*shape{"args": structShape}},
			"functionResponse": {order: []string{"id", "name", "response"}, children: map[string]*shape{"response": structShape}},
		},
	}
	contentShape = &shape{
		order:    []string{"role", "parts"},
		children: map[string]*shape{"parts": {each: partShape}},
	}
	contentsShape = &shape{each: contentShape}
	partsShape    = &shape{each: partShape}
	toolsShape    = &shape{each: &shape{
		order: []string{"functionDeclarations"},
		children: map[string]*shape{"functionDeclarations": {each: &shape{
			order:    []string{"name", "description", "parameters"},
			children: map[string]*shape{"parameters": schemaShape},
		}}},
	}}
)

func init() {
	schemaList := &shape{each: schemaShape}
	schemaShape.children = map[string]*shape{
		"items":      schemaShape,
		"properties": {each: schemaShape},
		"anyOf":      schemaList,
	}
}

// shaped pairs a decoded JSON value with the shape used to write it.
type shaped struct {
	value any
	shape *shape
}

// decodeShaped parses client JSON, keeping number literals as written.
func decodeShaped(raw json.RawMessage, s *shape) (shaped, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return shaped{}, err
	}
	return shaped{value: v, shape: s}, nil
}

func encodeCanonical(v any) ([]byte, error) {
	return appendValue(make([]byte, 0, 4096), v, structShape)
}

func appendValue(out []byte, v any, s *shape) ([]byte, error) {
	if s == nil {
		s = structShape
	}
	var err error
	switch x := v.(type) {
	case nil:
		return append(out, "null"...), nil
	case shaped:
		return appendValue(out, x.value, x.shape)
	case bool:
		return strconv.AppendBool(out, x), nil
	case int:
		return strconv.AppendInt(out, int64(x), 10), nil
	case json.Number:
		return append(out, x.String()...), nil
	case string:
		return appendString(out, x)
	case ordered:
		out = append(out, '{')
		for i, f := range x {
			if i > 0 {
				out = append(out, ", "...)
			}
			if out, err = appendString(out, f.key); err != nil {
				return nil, err
			}
			out = append(out, ':')
			if out, err = appendValue(out, f.value, nil); err != nil {
				return nil, err
			}
		}
		return append(out, '}'), nil
	case map[string]any:
		out = append(out, '{')
		for i, key := range orderedKeys(x, s.order) {
			if i > 0 {
				out = append(out, ", "...)
			}
			if out, err = appendString(out, key); err != nil {
				return nil, err
			}
			out = append(out, ':')
			child := s.children[key]
			if child == nil {
				child = s.each
			}
			if child == nil && s == structShape {
				child = structShape
			}
			if out, err = appendValue(out, x[key], child); err != nil {
				return nil, err
			}
		}
		return append(out, '}'), nil
	case []any:
		out = append(out, '[')
		elem := s.each
		if elem == nil && s == structShape {
			elem = structShape
		}
		for i, item := range x {
			if i > 0 {
				out = append(out, ", "...)
			}
			if out, err = appendValue(out, item, elem); err != nil {
				return nil, err
			}
		}
		return append(out, ']'), nil
	default:
		return nil, fmt.Errorf("canonical json: unsupported %T", v)
	}
}

func orderedKeys(m map[string]any, order []string) []string {
	keys := make([]string, 0, len(m))
	listed := make(map[string]bool, len(order))
	for _, key := range order {
		listed[key] = true
		if _, ok := m[key]; ok {
			keys = append(keys, key)
		}
	}
	rest := make([]string, 0, len(m))
	for key := range m {
		if !listed[key] {
			rest = append(rest, key)
		}
	}
	sort.Strings(rest)
	return append(keys, rest...)
}

// appendString writes s the way protojson does: only `"`, `\` and control
// characters are escaped.
func appendString(out []byte, s string) ([]byte, error) {
	if !utf8.ValidString(s) {
		return nil, fmt.Errorf("canonical json: invalid UTF-8 in string")
	}
	out = append(out, '"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			out = append(out, '\\', byte(r))
		case r >= ' ':
			out = utf8.AppendRune(out, r)
		default:
			out = append(out, '\\')
			switch r {
			case '\b':
				out = append(out, 'b')
			case '\f':
				out = append(out, 'f')
			case '\n':
				out = append(out, 'n')
			case '\r':
				out = append(out, 'r')
			case '\t':
				out = append(out, 't')
			default:
				out = append(out, 'u')
				out = append(out, "0000"[1+(bits.Len32(uint32(r))-1)/4:]...)
				out = strconv.AppendUint(out, uint64(r), 16)
			}
		}
	}
	return append(out, '"'), nil
}
