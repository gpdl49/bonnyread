package request

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// MaxDeclineReason is the longest decline reason, in characters.
const MaxDeclineReason = 512

// ErrInvalidDeclineReason means that a decline reason is too long or is not
// text that both databases can store.
var ErrInvalidDeclineReason = errors.New("invalid decline reason")

// NormalizeDeclineReason trims an optional reason and then checks it. A missing
// or blank reason is nil.
func NormalizeDeclineReason(raw *string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	reason := strings.TrimSpace(*raw)
	if reason == "" {
		return nil, nil
	}
	if !utf8.ValidString(reason) || strings.ContainsRune(reason, 0) || utf8.RuneCountInString(reason) > MaxDeclineReason {
		return nil, ErrInvalidDeclineReason
	}
	return &reason, nil
}
