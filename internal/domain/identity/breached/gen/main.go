// Command gen builds the embedded breached-password table from the pinned
// SecLists list. Fetch the list with scripts/fetch-breached-passwords, which
// runs this command; the source must match the pinned SHA-256.
//
// The table keeps entries of 12 to 1024 bytes (shorter ones already fail the
// IAM-022 length rule), stores the first 8 bytes of each entry's SHA-1 as
// big-endian uint64 values, and is sorted with duplicates removed.
package main

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
)

// SourceSHA256 pins SecLists fb7510824dd6a711b52efc1c92de145e4796731c
// Passwords/Common-Credentials/xato-net-10-million-passwords-1000000.txt.
const SourceSHA256 = "424a3e03a17df0a2bc2b3ca749d81b04e79d59cb7aeec8876a5a3f308d0caf51"

const (
	minBytes = 12
	maxBytes = 1024
)

func main() {
	source := flag.String("source", "", "path to the pinned source list")
	out := flag.String("out", "internal/domain/identity/breached/breached.bin", "table to write")
	flag.Parse()
	data, err := os.ReadFile(*source)
	if err != nil {
		log.Fatal(err)
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != SourceSHA256 {
		log.Fatalf("source SHA-256 %x does not match the pin %s", sum, SourceSHA256)
	}
	keys, lines, err := build(bytes.NewReader(data))
	if err != nil {
		log.Fatal(err)
	}
	table := make([]byte, 0, len(keys)*8)
	for _, key := range keys {
		table = binary.BigEndian.AppendUint64(table, key)
	}
	if err := os.WriteFile(*out, table, 0o644); err != nil {
		log.Fatal(err)
	}
	sum := sha256.Sum256(table)
	fmt.Printf("source lines %d, entries %d, bytes %d, sha256 %x\n", lines, len(keys), len(table), sum)
}

func build(r io.Reader) ([]uint64, int, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	var keys []uint64
	lines := 0
	for scanner.Scan() {
		lines++
		line := bytes.TrimSuffix(scanner.Bytes(), []byte("\r"))
		if len(line) < minBytes || len(line) > maxBytes {
			continue
		}
		sum := sha1.Sum(line)
		keys = append(keys, binary.BigEndian.Uint64(sum[:8]))
	}
	if err := scanner.Err(); err != nil {
		return nil, 0, err
	}
	slices.Sort(keys)
	return slices.Compact(keys), lines, nil
}
