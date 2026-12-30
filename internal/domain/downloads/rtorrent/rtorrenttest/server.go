// Package rtorrenttest provides a synthetic rTorrent 0.9.8 HTTP XML-RPC
// gateway for integration tests.
package rtorrenttest

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/metainfo"
)

const (
	Username = "test-downloader"
	Secret   = "synthetic-rtorrent-credential"
	// FreeBytes is every torrent's default d.free_diskspace.
	FreeBytes = 5 << 30
)

const absentFault = "<methodResponse><fault><value><struct><member><name>faultCode</name><value><i4>-501</i4></value></member><member><name>faultString</name><value><string>Could not find info-hash.</string></value></member></struct></value></fault></methodResponse>"

// Torrent is one synthetic download. Getter values are keyed by getter name;
// strings, int64 (sent as i8) and bool (sent as i8 0 or 1) are supported.
type Torrent map[string]any

// File is one file of a synthetic torrent; Path is relative to the torrent.
type File struct {
	Path     string
	Size     int64
	Priority int
}

// Keys of fake-only state in a Torrent; they are not getters.
const (
	filesKey   = "files"
	updatesKey = "priority updates"
)

type Server struct {
	*httptest.Server
	Root string

	mu       sync.Mutex
	version  string
	loads    int
	erases   int
	loseLoad bool
	outage   bool
	torrents map[string]Torrent // keyed by uppercase hash
}

func New(root string) *Server {
	s := &Server{Root: root, version: "0.9.8", torrents: map[string]Torrent{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

// Endpoint is the XML-RPC endpoint URL.
func (s *Server) Endpoint() string { return s.URL + "/RPC2" }

func (s *Server) SetVersion(version string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.version = version
}

type Counts struct{ Loads, Erases int }

func (s *Server) Counts() Counts {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Counts{Loads: s.loads, Erases: s.erases}
}

// LoseLoadResponse makes the gateway accept a load, drop the connection
// before it answers, and fail every request until Recover.
func (s *Server) LoseLoadResponse() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loseLoad = true
}

func (s *Server) Recover() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loseLoad, s.outage = false, false
}

// Set adds or changes getters of one torrent.
func (s *Server) Set(hash string, fields Torrent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	hash = strings.ToUpper(hash)
	if s.torrents[hash] == nil {
		s.torrents[hash] = defaults(hash)
	}
	for name, value := range fields {
		s.torrents[hash][name] = value
	}
}

func (s *Server) Get(hash, getter string) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.torrents[strings.ToUpper(hash)][getter]
}

// SetFiles replaces the file list of one torrent.
func (s *Server) SetFiles(hash string, files ...File) {
	s.Set(hash, Torrent{filesKey: append([]File(nil), files...)})
}

// Files returns the file list of one torrent with its current priorities.
func (s *Server) Files(hash string) []File {
	s.mu.Lock()
	defer s.mu.Unlock()
	files, _ := s.torrents[strings.ToUpper(hash)][filesKey].([]File)
	return append([]File(nil), files...)
}

// PriorityUpdates counts the d.update_priorities calls of one torrent.
func (s *Server) PriorityUpdates(hash string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, _ := s.torrents[strings.ToUpper(hash)][updatesKey].(int)
	return n
}

func (s *Server) Present(hash string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.torrents[strings.ToUpper(hash)] != nil
}

func defaults(hash string) Torrent {
	return Torrent{
		"d.hash": hash, "d.custom1": "", "d.directory_base": "/elsewhere", "d.name": "movie.mp4", "d.message": "",
		"d.is_meta": false, "d.state": true, "d.is_active": true, "d.is_hash_checking": false, "d.hashing_failed": false,
		"d.complete": false, "d.is_private": false, "d.completed_bytes": int64(0), "d.size_bytes": int64(1 << 30),
		"d.left_bytes": int64(1 << 30), "d.ratio": int64(0), "d.timestamp.finished": int64(0),
		"d.peers_complete": int64(0), "d.peers_accounted": int64(0), "d.free_diskspace": int64(FreeBytes),
		"d.down.rate": int64(0), "d.up.rate": int64(0), "d.is_multi_file": false,
	}
}

type xvalue struct {
	String  *string   `xml:"string"`
	I4      *string   `xml:"i4"`
	Base64  *string   `xml:"base64"`
	Members []xmember `xml:"struct>member"`
	Values  []xvalue  `xml:"array>data>value"`
	Text    string    `xml:",chardata"`
}

type xmember struct {
	Name  string `xml:"name"`
	Value xvalue `xml:"value"`
}

func (v xvalue) str() string {
	if v.String != nil {
		return *v.String
	}
	if v.I4 != nil {
		return *v.I4
	}
	return v.Text
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if user, secret, _ := r.BasicAuth(); user != Username || secret != Secret {
		http.Error(w, Secret, http.StatusUnauthorized)
		return
	}
	if r.URL.Path != "/RPC2" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	if s.outage {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	data, _ := io.ReadAll(r.Body)
	var call struct {
		Name   string   `xml:"methodName"`
		Params []xvalue `xml:"params>param>value"`
	}
	if xml.NewDecoder(bytes.NewReader(data)).Decode(&call) != nil {
		http.Error(w, "malformed", http.StatusBadRequest)
		return
	}
	arg := func(i int) string {
		if i < len(call.Params) {
			return call.Params[i].str()
		}
		return ""
	}
	switch call.Name {
	case "system.client_version":
		io.WriteString(w, reply("<string>"+s.version+"</string>"))
	case "system.methodHelp":
		io.WriteString(w, reply("<string/>"))
	case "download_list":
		hashes := make([]string, 0, len(s.torrents))
		for hash := range s.torrents {
			hashes = append(hashes, hash)
		}
		sort.Strings(hashes)
		var b strings.Builder
		for _, hash := range hashes {
			b.WriteString("<value><string>" + hash + "</string></value>")
		}
		io.WriteString(w, reply("<array><data>"+b.String()+"</data></array>"))
	case "load.raw_start", "load.start":
		s.loads++
		var hash string
		torrent := Torrent{}
		if call.Name == "load.raw_start" {
			if len(call.Params) < 2 || call.Params[1].Base64 == nil {
				http.Error(w, "malformed", http.StatusBadRequest)
				return
			}
			raw, err := decodeBase64(*call.Params[1].Base64)
			if err != nil {
				http.Error(w, "malformed", http.StatusBadRequest)
				return
			}
			verified, err := metainfo.Identify(bytes.NewReader(raw))
			if err != nil {
				io.WriteString(w, strings.Replace(absentFault, "-501", "-503", 1))
				return
			}
			hash = strings.ToUpper(verified.Hash)
		} else {
			u, err := url.Parse(arg(1))
			if err != nil {
				http.Error(w, "malformed", http.StatusBadRequest)
				return
			}
			hash = strings.ToUpper(strings.TrimPrefix(u.Query().Get("xt"), "urn:btih:"))
			torrent["d.is_meta"] = true
		}
		for i := 2; i < len(call.Params); i++ {
			command := arg(i)
			if dir, ok := strings.CutPrefix(command, "d.directory_base.set="); ok {
				torrent["d.directory_base"] = dir
			}
			if marker, ok := strings.CutPrefix(command, "d.custom1.set="); ok {
				torrent["d.custom1"] = marker
			}
		}
		created := defaults(hash)
		for k, v := range torrent {
			created[k] = v
		}
		s.torrents[hash] = created
		if s.loseLoad {
			s.outage = true
			panic(http.ErrAbortHandler)
		}
		io.WriteString(w, reply("<i4>0</i4>"))
	case "d.multicall2":
		hashes := make([]string, 0, len(s.torrents))
		for hash := range s.torrents {
			hashes = append(hashes, hash)
		}
		sort.Strings(hashes)
		var b strings.Builder
		for _, hash := range hashes {
			b.WriteString("<value><array><data>")
			for i := 2; i < len(call.Params); i++ {
				value, ok := s.getter(strings.TrimSuffix(arg(i), "="), hash)
				if !ok {
					io.WriteString(w, absentFault)
					return
				}
				b.WriteString("<value>" + value + "</value>")
			}
			b.WriteString("</data></array></value>")
		}
		io.WriteString(w, reply("<array><data>"+b.String()+"</data></array>"))
	case "d.erase":
		hash := strings.ToUpper(arg(0))
		if s.torrents[hash] == nil {
			io.WriteString(w, absentFault)
			return
		}
		s.erases++
		delete(s.torrents, hash)
		io.WriteString(w, reply("<i4>0</i4>"))
	case "system.multicall":
		if len(call.Params) != 1 {
			http.Error(w, "malformed", http.StatusBadRequest)
			return
		}
		var b strings.Builder
		for _, entry := range call.Params[0].Values {
			var method string
			var params []xvalue
			for _, m := range entry.Members {
				switch m.Name {
				case "methodName":
					method = m.Value.str()
				case "params":
					params = m.Value.Values
				}
			}
			value, ok := s.command(method, params)
			if !ok {
				b.WriteString("<value><struct><member><name>faultCode</name><value><i4>-501</i4></value></member></struct></value>")
				continue
			}
			b.WriteString("<value><array><data><value>" + value + "</value></data></array></value>")
		}
		io.WriteString(w, reply("<array><data>"+b.String()+"</data></array>"))
	default:
		value, ok := s.command(call.Name, call.Params)
		if !ok {
			io.WriteString(w, absentFault)
			return
		}
		io.WriteString(w, reply(value))
	}
}

// command runs one targeted command: a lifecycle command, a file command or
// a getter. The fake's caller holds the lock.
func (s *Server) command(method string, params []xvalue) (string, bool) {
	arg := func(i int) string {
		if i < len(params) {
			return params[i].str()
		}
		return ""
	}
	hash, index, isFile := strings.Cut(arg(0), ":f")
	torrent := s.torrents[strings.ToUpper(hash)]
	if torrent == nil {
		return "", false
	}
	files, _ := torrent[filesKey].([]File)
	const done = "<i4>0</i4>"
	switch method {
	case "d.stop", "d.start":
		torrent["d.state"], torrent["d.is_active"] = method == "d.start", method == "d.start"
		return done, true
	case "d.tracker_announce":
		torrent["reannounced"] = true
		return done, true
	case "d.update_priorities":
		n, _ := torrent[updatesKey].(int)
		torrent[updatesKey] = n + 1
		return done, true
	case "f.priority.set":
		i, err := strconv.Atoi(index)
		priority, perr := strconv.Atoi(arg(1))
		if !isFile || err != nil || perr != nil || i < 0 || i >= len(files) || priority < 0 || priority > 2 {
			return "", false
		}
		files[i].Priority = priority
		return done, true
	case "f.multicall":
		var b strings.Builder
		for _, file := range files {
			b.WriteString("<value><array><data>")
			for i := 2; i < len(params); i++ {
				var value string
				switch arg(i) {
				case "f.path=":
					var escaped strings.Builder
					xml.EscapeText(&escaped, []byte(file.Path))
					value = "<string>" + escaped.String() + "</string>"
				case "f.size_bytes=":
					value = fmt.Sprintf("<i8>%d</i8>", file.Size)
				case "f.priority=":
					value = fmt.Sprintf("<i8>%d</i8>", file.Priority)
				default:
					return "", false
				}
				b.WriteString("<value>" + value + "</value>")
			}
			b.WriteString("</data></array></value>")
		}
		return "<array><data>" + b.String() + "</data></array>", true
	}
	return s.getter(method, hash)
}

// Getter values. The fake's caller holds the lock.
func (s *Server) getter(method, hash string) (string, bool) {
	torrent := s.torrents[strings.ToUpper(hash)]
	if torrent == nil {
		return "", false
	}
	value, ok := torrent[method]
	if !ok {
		return "", false
	}
	switch v := value.(type) {
	case string:
		var b strings.Builder
		xml.EscapeText(&b, []byte(v))
		return "<string>" + b.String() + "</string>", true
	case bool:
		if v {
			return "<i8>1</i8>", true
		}
		return "<i8>0</i8>", true
	case int64:
		return fmt.Sprintf("<i8>%d</i8>", v), true
	case int:
		return fmt.Sprintf("<i8>%d</i8>", v), true
	}
	return "", false
}

func decodeBase64(s string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
}

func reply(value string) string {
	return "<?xml version=\"1.0\"?><methodResponse><params><param><value>" + value + "</value></param></params></methodResponse>"
}
