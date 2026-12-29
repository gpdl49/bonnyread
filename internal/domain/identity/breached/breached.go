// Package breached checks passwords against breached-password lists
// (IAM-022): a bundled offline table and, when the Owner enables it, the Have
// I Been Pwned k-anonymity range API.
//
// The bundled table holds the entries of 12 to 1024 bytes from the
// 1,000,000 most common passwords of the Ten Million Passwords dataset, as
// published by SecLists (see NOTICE.seclists.md). Each entry is the first
// 8 bytes of its SHA-1 as a big-endian uint64, sorted, without duplicates.
// Rebuild it with scripts/fetch-breached-passwords.
package breached

import (
	"crypto/sha1"
	_ "embed"
	"encoding/binary"
	"sort"
)

//go:embed breached.bin
var table []byte

// Len reports the number of bundled entries.
func Len() int { return len(table) / 8 }

// Bundled reports whether password is in the bundled table. The match is
// exact (case-sensitive), like the HIBP range API. A false positive needs a
// 64-bit SHA-1 prefix collision with one of the entries.
func Bundled(password string) bool {
	sum := sha1.Sum([]byte(password))
	key := binary.BigEndian.Uint64(sum[:8])
	n := Len()
	i := sort.Search(n, func(i int) bool { return entry(i) >= key })
	return i < n && entry(i) == key
}

func entry(i int) uint64 { return binary.BigEndian.Uint64(table[i*8:]) }
