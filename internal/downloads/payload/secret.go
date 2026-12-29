package payload

import "github.com/gpdl49/bonnyread/internal/platform/store/model"

const Redacted = model.Redacted

type Secret = model.Secret

// NewSecret copies value into a Secret.
func NewSecret(value string) Secret { return model.NewSecret(value) }

// NewSecretBytes copies value into a Secret.
func NewSecretBytes(value []byte) Secret { return model.NewSecretBytes(value) }

func containsFunc(value string, fn func(rune) bool) bool {
	for _, r := range value {
		if fn(r) {
			return true
		}
	}
	return false
}
