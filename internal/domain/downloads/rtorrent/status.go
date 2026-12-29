package rtorrent

import (
	"context"
	"errors"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
)

var (
	ErrMetadata = errors.New("rTorrent has only torrent metadata in progress")
	ErrTorrent  = errors.New("rTorrent reported a torrent problem")
)

// Observation contains daemon-side paths. SavePath is the file-list root,
// which may itself be the multi-file ContentPath. Started is d.state
// (start intent), while Active is the actual transfer engine state.
type Observation struct {
	SavePath, ContentPath                        string
	Started, Active, Checking, Complete, Private bool
	CompletedBytes, SizeBytes                    int64
}

// Observe samples the fixed v0.9.8 scalar getters sequentially. The result is
// not atomic and does not authorize filesystem access or changes to a torrent.
// An unavailable getter or invalid field invalidates the entire observation.
func (c *Client) Observe(ctx context.Context, hash string) (Observation, error) {
	if !hashPattern.MatchString(hash) {
		return Observation{}, ErrHash
	}
	hash = strings.ToUpper(hash)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var o Observation
	var unfrozen bool
	for _, field := range [...]string{
		"d.is_meta", "d.directory", "d.base_path", "d.state", "d.is_active",
		"d.is_private", "d.completed_bytes", "d.size_bytes", "d.complete",
		"d.is_hash_checking", "d.hashing_failed", "d.message",
	} {
		v, err := c.post(ctx, "<methodCall><methodName>"+field+"</methodName><params><param><value><string>"+hash+"</string></value></param></params></methodCall>")
		if err != nil {
			return Observation{}, err
		}
		switch field {
		case "d.is_meta", "d.hashing_failed":
			var flag bool
			flag, err = v.flag()
			if flag {
				if field == "d.is_meta" {
					return Observation{}, ErrMetadata
				}
				return Observation{}, ErrTorrent
			}
		case "d.directory":
			o.SavePath, err = v.absolutePath()
		case "d.base_path":
			unfrozen = v.kind == "string" && v.text == ""
			if !unfrozen {
				o.ContentPath, err = v.absolutePath()
			}
		case "d.state":
			o.Started, err = v.flag()
		case "d.is_active":
			o.Active, err = v.flag()
		case "d.is_private":
			o.Private, err = v.flag()
		case "d.completed_bytes":
			o.CompletedBytes, err = v.byteCount()
		case "d.size_bytes":
			o.SizeBytes, err = v.byteCount()
		case "d.complete":
			o.Complete, err = v.flag()
		case "d.is_hash_checking":
			o.Checking, err = v.flag()
		case "d.message":
			if v.kind != "string" {
				err = ErrResponse
			} else if v.text != "" {
				err = ErrTorrent
			}
		}
		if err != nil {
			return Observation{}, err
		}
	}
	if unfrozen {
		if o.Started || o.Active || o.Checking || o.Complete {
			return Observation{}, ErrResponse
		}
		v, err := c.post(ctx, "<methodCall><methodName>d.is_multi_file</methodName><params>"+stringParam(hash)+"</params></methodCall>")
		if err != nil {
			return Observation{}, err
		}
		multi, err := v.flag()
		if err != nil || !multi {
			return Observation{}, ErrResponse
		}
		// d.base_path reads the frozen root, populated when libtorrent opens
		// the torrent. For multi-file layouts d.directory is the content root.
		o.ContentPath = o.SavePath
	}

	if o.ContentPath == "/" || (o.ContentPath != o.SavePath && !strings.HasPrefix(o.ContentPath, strings.TrimSuffix(o.SavePath, "/")+"/")) {
		return Observation{}, ErrResponse
	}
	if o.CompletedBytes > o.SizeBytes || (o.Complete && o.CompletedBytes != o.SizeBytes) {
		return Observation{}, ErrResponse
	}
	o.Complete = o.Complete && !o.Checking
	return o, nil
}

func (v scalar) absolutePath() (string, error) {
	if v.kind != "string" || !path.IsAbs(v.text) || path.Clean(v.text) != v.text || strings.IndexFunc(v.text, unicode.IsControl) >= 0 {
		return "", ErrResponse
	}
	return v.text, nil
}

// v0.9.8 can narrow numbers to xmlrpc_int32 on builds lacking i8.
// Require the 64-bit wire type even for small values to avoid wrapped counts.
func (v scalar) byteCount() (int64, error) {
	if v.kind != "i8" {
		return 0, ErrResponse
	}
	n, err := strconv.ParseUint(v.text, 10, 63)
	if err != nil {
		return 0, ErrResponse
	}
	return int64(n), nil
}
