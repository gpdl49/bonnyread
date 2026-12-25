package metainfo

import (
	"encoding/base32"
	"encoding/hex"
	"net/url"
	"regexp"
	"strings"
)

var hexHash = regexp.MustCompile("^[0-9a-f]{40}$")

// MagnetHash returns the lowercase hexadecimal v1 info hash of a magnet URI.
// It accepts the hexadecimal and base32 btih forms.
func MagnetHash(uri string) (string, bool) {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "magnet" {
		return "", false
	}
	var hash string
	for _, xt := range u.Query()["xt"] {
		value, ok := strings.CutPrefix(strings.ToLower(xt), "urn:btih:")
		if !ok {
			continue
		}
		switch len(value) {
		case 40:
			if !hexHash.MatchString(value) {
				return "", false
			}
		case 32:
			raw, err := base32.StdEncoding.DecodeString(strings.ToUpper(value))
			if err != nil {
				return "", false
			}
			value = hex.EncodeToString(raw)
		default:
			return "", false
		}
		if hash != "" && hash != value {
			return "", false
		}
		hash = value
	}
	return hash, hash != ""
}
