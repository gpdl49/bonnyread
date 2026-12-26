package rtorrent

import (
	"context"
	"errors"
	"path"
	"strings"
	"time"
)

// Receipt is Add evidence for persistence by the originating claimant. The
// caller must separately bind it to the configured backend and selected plan.
type Receipt struct {
	Hash       string `json:"hash"`
	Marker     string `json:"marker"`
	AttemptDir string `json:"attemptDir"`
}

// ReceiptObservation describes a read of an already confirmed torrent. The
// directory and marker are compared byte-for-byte and the hash is canonicalized.
type ReceiptObservation struct {
	Hash, Marker, AttemptDir string
	Started, Active          bool
}

var ErrReceiptMismatch = errors.New("rTorrent observation differs from confirmed receipt")

// ObserveReceipt requires a receipt from a previously confirmed Add on this
// backend. Sequential getters cannot provide an atomic snapshot. No payload
// path is required: a newly loaded, closed torrent can lack a frozen base path.
func (c *Client) ObserveReceipt(ctx context.Context, receipt Receipt) (ReceiptObservation, error) {
	attempt := path.Base(receipt.AttemptDir)
	root := path.Dir(receipt.AttemptDir)
	prefix := "bonnyread-" + attempt + "-"
	suffix, ok := strings.CutPrefix(receipt.Marker, prefix)
	if !hashPattern.MatchString(receipt.Hash) || strings.ToLower(receipt.Hash) != receipt.Hash ||
		!attemptID.MatchString(attempt) || !safeRoot.MatchString(root) || len(root) > 2048 ||
		path.Join(root, attempt) != receipt.AttemptDir || !ok || len(suffix) < 26 || strings.Trim(suffix, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
		return ReceiptObservation{}, ErrConfig
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.observeReceipt(ctx, receipt, 1)
}

func (c *Client) observeReceipt(ctx context.Context, want Receipt, markerReads int) (ReceiptObservation, error) {
	const start = "<methodCall><methodName>"
	target := "</methodName><params><param><value><string>" + strings.ToUpper(want.Hash) + "</string></value></param></params></methodCall>"
	// The load factory is asynchronous. Only the submitting caller polls for
	// visibility, only for the exact missing-target fault, and only via reads.
	for i := 1; ; i++ {
		raw, err := c.exchange(ctx, start+"d.custom1"+target)
		if err != nil {
			return ReceiptObservation{}, err
		}
		if i == markerReads || !missingHash(raw) {
			marker, err := parseReply(raw)
			if err != nil {
				return ReceiptObservation{}, err
			}
			if marker.kind != "string" || marker.text != want.Marker {
				return ReceiptObservation{}, ErrReceiptMismatch
			}
			break
		}
		select {
		case <-ctx.Done():
			return ReceiptObservation{}, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	var got ReceiptObservation
	// d.directory_base is the directory the load set. d.directory adds the
	// torrent name for a multi-file torrent.
	for _, method := range [...]string{"d.hash", "d.directory_base", "d.state", "d.is_active", "d.hashing_failed", "d.message", "d.custom1"} {
		v, err := c.post(ctx, start+method+target)
		if err != nil {
			return ReceiptObservation{}, err
		}
		switch method {
		case "d.hash":
			if v.kind != "string" || !hashPattern.MatchString(v.text) || !strings.EqualFold(v.text, want.Hash) {
				return ReceiptObservation{}, ErrReceiptMismatch
			}
			got.Hash = strings.ToLower(v.text)
		case "d.directory_base":
			if v.kind != "string" || v.text != want.AttemptDir {
				return ReceiptObservation{}, ErrReceiptMismatch
			}
			got.AttemptDir = v.text
		case "d.state":
			got.Started, err = v.flag()
		case "d.is_active":
			got.Active, err = v.flag()
		case "d.hashing_failed":
			var failed bool
			failed, err = v.flag()
			if failed {
				return ReceiptObservation{}, ErrTorrent
			}
		case "d.message":
			if v.kind != "string" {
				return ReceiptObservation{}, ErrResponse
			}
			if v.text != "" {
				return ReceiptObservation{}, ErrTorrent
			}
		case "d.custom1":
			if v.kind != "string" || v.text != want.Marker {
				return ReceiptObservation{}, ErrReceiptMismatch
			}
			got.Marker = v.text
		}
		if err != nil {
			return ReceiptObservation{}, err
		}
	}
	return got, nil
}
