// Package metainfo validates the v1 identity and declared privacy of original
// torrent metadata before submission. It does not open payload paths or URLs.
package metainfo

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"math"

	"github.com/autobrr/go-torrent/bencode"
	bt "github.com/autobrr/go-torrent/metainfo"
	strict "github.com/jackpal/bencode-go"
)

// MaxBytes bounds the original payload before any decoding or base64 expansion.
const MaxBytes = 512 << 10

var (
	ErrInvalid  = errors.New("invalid or unsupported v1 torrent metainfo")
	ErrSize     = errors.New("torrent metainfo exceeds size limit")
	ErrRead     = errors.New("unable to read torrent metainfo")
	ErrExpected = errors.New("invalid expected v1 info hash")
	ErrMismatch = errors.New("torrent info hash differs from expected hash")
)

type Verified struct {
	// Bytes is the original, caller-owned payload to submit unchanged.
	Bytes []byte
	Hash  string
	// Private is nil if absent, otherwise the declared BEP 27 value.
	Private *bool
}

// Read requires a 40-character hexadecimal expected hash. On failure it
// returns no metadata. V2 and hybrid torrents are outside this v1 contract.
func Read(r io.Reader, expected string) (Verified, error) {
	want, err := bt.NewHashFromHex(expected)
	if err != nil {
		return Verified{}, ErrExpected
	}
	return readVerified(r, &want)
}

// Identify validates metainfo like Read and returns the v1 info hash it
// computes. Use it when no hash is known in advance, for example to submit a
// fetched torrent file to a client whose identity is the info hash.
func Identify(r io.Reader) (Verified, error) {
	return readVerified(r, nil)
}

func readVerified(r io.Reader, want *bt.Hash) (Verified, error) {
	if r == nil {
		return Verified{}, ErrRead
	}
	data, err := io.ReadAll(io.LimitReader(r, MaxBytes+1))
	if len(data) > MaxBytes {
		return Verified{}, ErrSize
	}
	if err != nil {
		return Verified{}, ErrRead
	}

	// The metainfo library tolerates duplicate keys. Validate the entire
	// envelope with a strict, depth-limited parser before capturing raw info.
	reader := bufio.NewReader(bytes.NewReader(data))
	decoder := strict.NewDecoderWithOptions(reader, strict.Options{
		Strict: true, MaxStringLength: int64(len(data)), MaxDepth: 32,
	})
	root, err := decoder.Decode()
	if err != nil {
		return Verified{}, ErrInvalid
	}
	if _, err := reader.ReadByte(); err != io.EOF {
		return Verified{}, ErrInvalid
	}
	dict, _ := root.(map[string]any)
	info, _ := dict["info"].(map[string]any)
	private, err := validateInfo(info)
	if err != nil {
		return Verified{}, err
	}

	// Capture the source encoding directly. Rebuilding the dictionary from
	// recognized fields would discard extensions that contribute to identity.
	var envelope struct {
		Info bencode.Bytes `bencode:"info"`
	}
	if bencode.Unmarshal(data, &envelope) != nil {
		return Verified{}, ErrInvalid
	}
	mi := bt.MetaInfo{InfoBytes: envelope.Info}
	hash := mi.HashInfoBytes()
	if want != nil && hash != *want {
		return Verified{}, ErrMismatch
	}
	return Verified{Bytes: data, Hash: hash.HexString(), Private: private}, nil
}

func validateInfo(info map[string]any) (*bool, error) {
	name, _ := info["name"].(string)
	pieceLength, _ := info["piece length"].(int64)
	pieces, ok := info["pieces"].(string)
	if name == "" || pieceLength <= 0 || !ok || len(pieces)%bt.HashSize != 0 || info["meta version"] != nil || info["file tree"] != nil {
		return nil, ErrInvalid
	}
	total, ok := payloadLength(info)
	if !ok || !validatePaths(info) {
		return nil, ErrInvalid
	}
	count := total / pieceLength
	if total%pieceLength != 0 {
		count++
	}
	if count != int64(len(pieces)/bt.HashSize) {
		return nil, ErrInvalid
	}
	if value, declared := info["private"]; declared {
		n, ok := value.(int64)
		if !ok || (n != 0 && n != 1) {
			return nil, ErrInvalid
		}
		private := n == 1
		return &private, nil
	}
	return nil, nil
}

// BEP 3 permits exactly one length layout: a single length or a file list.
func payloadLength(info map[string]any) (int64, bool) {
	if length, present := info["length"]; present {
		n, ok := length.(int64)
		return n, ok && n >= 0 && info["files"] == nil
	}
	files, _ := info["files"].([]any)
	if len(files) == 0 {
		return 0, false
	}
	var total int64
	for _, row := range files {
		file, _ := row.(map[string]any)
		length, ok := file["length"].(int64)
		path, _ := file["path"].([]any)
		if !ok || length < 0 || length > math.MaxInt64-total || len(path) == 0 {
			return 0, false
		}
		for _, part := range path {
			if s, ok := part.(string); !ok || s == "" {
				return 0, false
			}
		}
		total += length
	}
	return total, true
}
