package payload

import (
	"fmt"
	"log/slog"
)

// Redacted is what every public rendering of a secret-bearing value shows.
const Redacted = "[redacted]"

// Secret holds a value that may carry a credential: a tracker passkey in a
// magnet or torrent announce URL, an NZB with indexer tokens, or a host URL,
// header or cookie returned by a DDL host resolver. fmt, slog, encoding/json,
// encoding/text and encoding/gob never see the value; only Reveal and Bytes
// return it, and only an adapter that sends it to its client should call them.
type Secret struct{ value []byte }

// NewSecret copies value into a Secret.
func NewSecret(value string) Secret { return Secret{value: []byte(value)} }

// NewSecretBytes copies value into a Secret.
func NewSecretBytes(value []byte) Secret { return Secret{value: append([]byte(nil), value...)} }

// Reveal returns the value. Do not log, wrap into an error or serialise it.
func (s Secret) Reveal() string { return string(s.value) }

// Bytes returns a copy of the value under the same rules as Reveal.
func (s Secret) Bytes() []byte { return append([]byte(nil), s.value...) }

// Len reports the value's length in bytes, which is safe to show.
func (s Secret) Len() int { return len(s.value) }

func (s Secret) IsZero() bool { return len(s.value) == 0 }

func (Secret) String() string                     { return Redacted }
func (Secret) GoString() string                   { return Redacted }
func (Secret) Format(f fmt.State, _ rune)         { _, _ = f.Write([]byte(Redacted)) }
func (Secret) LogValue() slog.Value               { return slog.StringValue(Redacted) }
func (Secret) MarshalText() ([]byte, error)       { return []byte(Redacted), nil }
func (Secret) MarshalJSON() ([]byte, error)       { return []byte(`"` + Redacted + `"`), nil }
func (Secret) GobEncode() ([]byte, error)         { return nil, errSerialise }
func (*Secret) UnmarshalText([]byte) error        { return errSerialise }
func (*Secret) UnmarshalJSON([]byte) error        { return errSerialise }
func (*Secret) GobDecode([]byte) error            { return errSerialise }
func (s Secret) contains(fn func(rune) bool) bool { return containsFunc(string(s.value), fn) }

func containsFunc(value string, fn func(rune) bool) bool {
	for _, r := range value {
		if fn(r) {
			return true
		}
	}
	return false
}
