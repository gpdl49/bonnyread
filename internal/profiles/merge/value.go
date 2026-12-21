package merge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Value is the canonical JSON at one path, or absent. The zero Value is
// absent, which differs from a JSON null. Values are comparable with ==:
// object keys are sorted and whitespace is dropped (PRF-021). Array order is
// significant, so ordered profile items compare as one list (PRF-039).
// Numbers compare by their literal, so both sides must use the same encoder.
type Value struct{ canonical string }

// Absent is the value of a path that does not exist.
var Absent = Value{}

// ParseValue canonicalises one JSON document.
func ParseValue(raw []byte) (Value, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return Absent, fmt.Errorf("parse patch value: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Absent, errors.New("parse patch value: unexpected data after the JSON value")
	}
	canonical, err := json.Marshal(decoded)
	if err != nil {
		return Absent, fmt.Errorf("encode patch value: %w", err)
	}
	return Value{string(canonical)}, nil
}

// ValueOf encodes a Go value.
func ValueOf(v any) (Value, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return Absent, fmt.Errorf("encode patch value: %w", err)
	}
	return ParseValue(raw)
}

// IsAbsent reports whether the path does not exist.
func (v Value) IsAbsent() bool { return v.canonical == "" }

// JSON returns the canonical JSON, or nil when absent.
func (v Value) JSON() json.RawMessage {
	if v.IsAbsent() {
		return nil
	}
	return json.RawMessage(v.canonical)
}

// String returns the canonical JSON, or "<absent>".
func (v Value) String() string {
	if v.IsAbsent() {
		return "<absent>"
	}
	return v.canonical
}
