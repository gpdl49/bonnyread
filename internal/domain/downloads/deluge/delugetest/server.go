// Package delugetest provides a synthetic Deluge 2 Web JSON-RPC endpoint for
// integration tests.
package delugetest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/metainfo"
)

const (
	Secret  = "synthetic-deluge-password"
	Version = "2.1.1"
)

// Torrent holds core.get_torrents_status fields, keyed by their RPC names.
type Torrent map[string]any

type Server struct {
	*httptest.Server
	Root string

	mu          sync.Mutex
	session     int
	logins      int
	adds        int
	removes     int
	dataRemoves int
	unscoped    int
	loseAdd     bool
	outage      bool
	connected   bool
	torrents    map[string]Torrent
}

func New(root string) *Server {
	s := &Server{Root: root, session: 1, connected: true, torrents: map[string]Torrent{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

type Counts struct {
	Logins, Adds, Removes, DataRemoves int
	// Unscoped counts status calls that listed every torrent.
	Unscoped int
}

func (s *Server) Counts() Counts {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Counts{Logins: s.logins, Adds: s.adds, Removes: s.removes, DataRemoves: s.dataRemoves, Unscoped: s.unscoped}
}

// RotateSession expires the current Web session, as a Web UI restart does.
// It also ends an outage that LoseAddResponse started.
func (s *Server) RotateSession() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.session++
	s.loseAdd, s.outage = false, false
}

// LoseAddResponse makes the daemon accept an add, drop the connection before
// it answers, and fail every listing until RotateSession.
func (s *Server) LoseAddResponse() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loseAdd = true
}

// SetConnected sets what web.connected reports.
func (s *Server) SetConnected(connected bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.connected = connected
}

// Set adds or changes fields of one torrent.
func (s *Server) Set(hash string, fields Torrent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.torrents[hash] == nil {
		s.torrents[hash] = Torrent{}
	}
	for name, value := range fields {
		s.torrents[hash][name] = value
	}
}

// Get returns one field of a torrent, or nil.
func (s *Server) Get(hash, field string) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.torrents[hash][field]
}

func (s *Server) Present(hash string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.torrents[hash] != nil
}

func (s *Server) cookie() string { return fmt.Sprintf("synthetic-session-%d", s.session) }

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.URL.Path != "/json" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	var req struct {
		ID     uint64            `json:"id"`
		Method string            `json:"method"`
		Params []json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	result := func(value any) {
		json.NewEncoder(w).Encode(map[string]any{"id": req.ID, "error": nil, "result": value})
	}
	failure := func(code int) {
		json.NewEncoder(w).Encode(map[string]any{"id": req.ID, "result": nil, "error": map[string]any{"message": "failure", "code": code}})
	}
	param := func(i int, into any) bool { return i < len(req.Params) && json.Unmarshal(req.Params[i], into) == nil }
	if req.Method == "auth.login" {
		var password string
		if !param(0, &password) || password != Secret {
			result(false)
			return
		}
		s.logins++
		http.SetCookie(w, &http.Cookie{Name: "_session_id", Value: s.cookie(), Path: "/json"})
		result(true)
		return
	}
	if c, err := r.Cookie("_session_id"); err != nil || c.Value != s.cookie() {
		failure(1)
		return
	}
	switch req.Method {
	case "web.connected":
		result(s.connected)
	case "daemon.info":
		result(Version)
	case "core.get_config_value":
		result(s.Root)
	case "core.get_free_space":
		result(987654321)
	case "core.get_torrents_status":
		if s.outage {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		var filter struct {
			ID []string `json:"id"`
		}
		var fields []string
		if !param(0, &filter) || !param(1, &fields) {
			failure(3)
			return
		}
		if filter.ID == nil {
			s.unscoped++
		}
		rows := map[string]Torrent{}
		for hash, torrent := range s.torrents {
			if filter.ID != nil && !contains(filter.ID, hash) {
				continue
			}
			row := Torrent{}
			for _, field := range fields {
				if value, ok := torrent[field]; ok {
					row[field] = value
				}
			}
			rows[hash] = row
		}
		result(rows)
	case "core.add_torrent_file", "core.add_torrent_magnet":
		s.adds++
		var options struct {
			Location string `json:"download_location"`
			Paused   bool   `json:"add_paused"`
		}
		var hash string
		pieceLength := 0
		if req.Method == "core.add_torrent_file" {
			var data []byte
			if !param(1, &data) || !param(2, &options) {
				failure(3)
				return
			}
			verified, err := metainfo.Identify(bytes.NewReader(data))
			if err != nil {
				failure(3)
				return
			}
			hash, pieceLength = verified.Hash, 16384
		} else {
			var uri string
			var ok bool
			if !param(0, &uri) || !param(1, &options) {
				failure(3)
				return
			}
			if hash, ok = metainfo.MagnetHash(uri); !ok {
				failure(3)
				return
			}
		}
		if s.torrents[hash] != nil {
			failure(3)
			return
		}
		state := "Downloading"
		if options.Paused {
			state = "Paused"
		}
		s.torrents[hash] = Torrent{
			"name": "movie.mp4", "state": state, "download_location": options.Location, "progress": 0.0,
			"is_finished": false, "private": false, "piece_length": pieceLength, "ratio": -1.0, "seeding_time": 0,
			"total_done": 0, "total_wanted": 1 << 30, "num_seeds": 0, "num_peers": 0,
			"download_payload_rate": 0, "upload_payload_rate": 0, "eta": 0,
			"time_since_transfer": -1, "tracker_status": "",
		}
		if s.loseAdd {
			s.outage = true
			panic(http.ErrAbortHandler)
		}
		result(hash)
	case "core.pause_torrent", "core.resume_torrent", "core.force_reannounce":
		var ids []string
		if !param(0, &ids) {
			failure(3)
			return
		}
		for _, id := range ids {
			torrent := s.torrents[id]
			if torrent == nil {
				failure(3)
				return
			}
			switch {
			case req.Method == "core.force_reannounce":
				torrent["reannounced"] = true
			case req.Method == "core.pause_torrent":
				torrent["state"] = "Paused"
			case torrent["is_finished"] == true:
				torrent["state"] = "Seeding"
			default:
				torrent["state"] = "Downloading"
			}
		}
		result(nil)
	case "core.get_torrent_status":
		var hash string
		var fields []string
		if !param(0, &hash) || !param(1, &fields) {
			failure(3)
			return
		}
		// An unknown torrent yields an empty status, as in Deluge 2.
		row := Torrent{}
		for _, field := range fields {
			if value, ok := s.torrents[hash][field]; ok {
				row[field] = value
			}
		}
		result(row)
	case "core.set_torrent_options":
		var ids []string
		var options Torrent
		if !param(0, &ids) || !param(1, &options) {
			failure(3)
			return
		}
		for _, id := range ids {
			if s.torrents[id] == nil {
				failure(3)
				return
			}
			for name, value := range options {
				s.torrents[id][name] = value
			}
		}
		result(nil)
	case "core.remove_torrent":
		var hash string
		var data bool
		if !param(0, &hash) || !param(1, &data) {
			failure(3)
			return
		}
		torrent := s.torrents[hash]
		if torrent == nil {
			failure(3)
			return
		}
		s.removes++
		if data {
			s.dataRemoves++
			os.RemoveAll(filepath.Join(torrent["download_location"].(string), torrent["name"].(string)))
		}
		delete(s.torrents, hash)
		result(true)
	default:
		failure(2)
	}
}

func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}
