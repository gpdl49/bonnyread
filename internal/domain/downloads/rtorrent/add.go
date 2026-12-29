package rtorrent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"io"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/metainfo"
	strict "github.com/jackpal/bencode-go"
)

var (
	ErrExists      = errors.New("rTorrent already has the expected hash")
	ErrUnconfirmed = errors.New("rTorrent paused load outcome unconfirmed")
	safeRoot       = regexp.MustCompile(`^/[A-Za-z0-9_./+@~:%-]+$`)
	attemptID      = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// AddFilePaused loads one original v1 torrent under root/attempt. An existing
// hash is refused regardless of its path. After dispatch, ErrUnconfirmed
// requires read-only reconciliation; never replay the load on that error.
func (c *Client) AddFilePaused(ctx context.Context, data []byte, expectedHash, root, attempt string) error {
	_, err := c.AddFilePausedWithReceipt(ctx, data, expectedHash, root, attempt)
	return err
}

// AddFilePausedWithReceipt returns the evidence from this invocation only after
// the acknowledged load has been read back in its expected paused state.
func (c *Client) AddFilePausedWithReceipt(ctx context.Context, data []byte, expectedHash, root, attempt string) (*Receipt, error) {
	return c.addFile(ctx, data, expectedHash, root, attempt, false)
}

// AddFileStartedWithReceipt loads and starts one original v1 torrent under
// root/attempt. rTorrent applies the load commands, including the directory,
// before it starts the download. The receipt contract matches the paused load.
func (c *Client) AddFileStartedWithReceipt(ctx context.Context, data []byte, expectedHash, root, attempt string) (*Receipt, error) {
	return c.addFile(ctx, data, expectedHash, root, attempt, true)
}

func (c *Client) addFile(ctx context.Context, data []byte, expectedHash, root, attempt string, start bool) (*Receipt, error) {
	if !attemptID.MatchString(attempt) || !safeRoot.MatchString(root) || path.Clean(root) != root || len(root) > 2048 {
		return nil, ErrConfig
	}
	verified, err := metainfo.Read(bytes.NewReader(data), expectedHash)
	if err != nil {
		return nil, err
	}
	if !safeFileLayout(verified.Bytes) {
		return nil, metainfo.ErrInvalid
	}
	hash := strings.ToUpper(verified.Hash)
	dest := path.Join(root, attempt)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	target := "</methodName><params><param><value><string>" + hash + "</string></value></param></params></methodCall>"
	const call = "<methodCall><methodName>"
	pre, err := c.exchange(ctx, call+"d.hash"+target)
	if err != nil {
		return nil, err
	}
	if !missingHash(pre) {
		v, err := parseReply(pre)
		if err != nil {
			return nil, err
		}
		if v.kind == "string" && strings.EqualFold(v.text, hash) {
			return nil, ErrExists
		}
		return nil, ErrResponse
	}

	// The random suffix distinguishes competing loads even for the same attempt.
	marker := "bonnyread-" + attempt + "-" + rand.Text()
	// Every substitution is base64 or drawn from a restricted ASCII alphabet.
	method := "load.raw"
	if start {
		method = "load.raw_start"
	}
	body := `<methodCall><methodName>` + method + `</methodName><params>
<param><value><string/></value></param>
<param><value><base64>` + base64.StdEncoding.EncodeToString(verified.Bytes) + `</base64></value></param>
<param><value><string>d.directory_base.set=` + dest + `</string></value></param>
<param><value><string>d.custom1.set=` + marker + `</string></value></param>
</params></methodCall>`
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	ack, err := c.post(ctx, body)
	if err != nil {
		return nil, errors.Join(ErrUnconfirmed, err)
	}
	if flag, err := ack.flag(); err != nil || flag {
		return nil, ErrUnconfirmed
	}

	expected := Receipt{Hash: strings.ToLower(hash), Marker: marker, AttemptDir: dest}
	observed, err := c.observeReceipt(ctx, expected, 5)
	if err != nil {
		return nil, errors.Join(ErrUnconfirmed, err)
	}
	if !start && (observed.Started || observed.Active) {
		return nil, ErrUnconfirmed
	}
	return &expected, nil
}

// Accept ordinary file-layout fields only. Session/resume state, alternate
// names, links and daemon-specific extensions are outside this load contract.
// Validate path components independently of the daemon's path parsing.
func safeFileLayout(data []byte) bool {
	d := strict.NewDecoderWithOptions(bytes.NewReader(data), strict.Options{Strict: true, MaxStringLength: int64(len(data)), MaxDepth: 32})
	raw, err := d.Decode()
	if err != nil {
		return false
	}
	top, _ := raw.(map[string]any)
	for k := range top {
		switch k {
		case "info", "announce", "announce-list", "comment", "created by", "creation date", "encoding":
		default:
			return false
		}
	}
	if encoding, exists := top["encoding"]; exists {
		name, ok := encoding.(string)
		if !ok || !strings.EqualFold(name, "UTF-8") {
			return false
		}
	}
	info, _ := top["info"].(map[string]any)
	for k := range info {
		switch k {
		case "name", "files", "length", "piece length", "pieces", "private", "source":
		default:
			return false
		}
	}
	validName := func(v any) bool {
		s, ok := v.(string)
		return ok && utf8.ValidString(s) && s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\") && strings.IndexFunc(s, unicode.IsControl) < 0
	}
	if !validName(info["name"]) {
		return false
	}
	files, _ := info["files"].([]any)
	for _, rawFile := range files {
		file, _ := rawFile.(map[string]any)
		if len(file) != 2 {
			return false
		}
		parts, _ := file["path"].([]any)
		for _, part := range parts {
			if !validName(part) {
				return false
			}
		}
	}
	return true
}

// Match only xmlrpc-c's type-error code and rTorrent's exact missing-target
// string, inside a single fault envelope. Other errors cannot authorize a load.
func missingHash(data []byte) bool {
	const envelope = "<methodResponse><fault><value><struct><member><name>faultCode</name><value><int>-501</int></value></member><member><name>faultString</name><value><string>Could not find info-hash.</string></value></member></struct></value></fault></methodResponse>"
	actual := xml.NewDecoder(bytes.NewReader(data))
	want := xml.NewDecoder(strings.NewReader(envelope))
	declarationAllowed := true
	for {
		a, err := actual.Token()
		switch t := a.(type) {
		case xml.ProcInst:
			if declarationAllowed && t.Target == "xml" {
				declarationAllowed = false
				continue
			}
		case xml.CharData:
			if len(bytes.TrimSpace(t)) == 0 {
				continue
			}
		}
		declarationAllowed = false
		b, end := want.Token()
		if err != nil || end != nil {
			return err == io.EOF && end == io.EOF
		}
		switch x := a.(type) {
		case xml.StartElement:
			for _, attr := range x.Attr {
				if attr.Name.Space != "xmlns" {
					return false
				}
			}
			y, ok := b.(xml.StartElement)
			if !ok || !sameFaultTag(x.Name, y.Name) {
				return false
			}
		case xml.EndElement:
			y, ok := b.(xml.EndElement)
			if !ok || !sameFaultTag(x.Name, y.Name) {
				return false
			}
		case xml.CharData:
			y, ok := b.(xml.CharData)
			if !ok || !bytes.Equal(x, y) {
				return false
			}
		default:
			return false
		}
	}
}

func sameFaultTag(actual, want xml.Name) bool {
	return actual == want || (want.Local == "int" && actual == (xml.Name{Local: "i4"}))
}
