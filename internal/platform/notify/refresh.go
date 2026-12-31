package notify

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationdelivery"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
)

// Media-server library refresh (06-import.md IMP-078). A refresh target
// subscribes to file.* events like any notification target, but its
// deliveries carry the changed files instead of a message. Each delivery job
// waits RefreshDebounce after its event; the first to run sends every pending
// delivery of its target in one batch, with Bonnyread paths rewritten by the
// target's path mappings and deduplicated, and closes them all.

// RefreshDrivers are the media-server refresh drivers.
var RefreshDrivers = []notificationtarget.Impl{
	notificationtarget.ImplPlex, notificationtarget.ImplJellyfin, notificationtarget.ImplEmby, notificationtarget.ImplKodi,
}

// IsRefreshDriver reports whether impl is one of RefreshDrivers.
func IsRefreshDriver(impl notificationtarget.Impl) bool { return slices.Contains(RefreshDrivers, impl) }

// RefreshDebounce is how long a refresh delivery waits for more changes.
const RefreshDebounce = 10 * time.Second

const maxPathMappings = 20

func (s *Service) refreshDebounce() time.Duration {
	if s.debounce > 0 {
		return s.debounce
	}
	return RefreshDebounce
}

// ValidatePathMappings checks a refresh target's path mappings.
func ValidatePathMappings(impl notificationtarget.Impl, mappings []contract.PathMapping) error {
	if len(mappings) == 0 {
		return nil
	}
	if !IsRefreshDriver(impl) {
		return errors.New("Only media-server connections use path mappings.")
	}
	if len(mappings) > maxPathMappings {
		return errors.New("Enter at most 20 path mappings.")
	}
	for _, m := range mappings {
		if !absolute(m.From) || !absolute(m.To) || strings.ContainsAny(m.From+m.To, "\x00\r\n") || len(m.From) > 1024 || len(m.To) > 1024 {
			return errors.New("Enter path mappings between absolute paths.")
		}
	}
	return nil
}

// absolute accepts POSIX and Windows absolute paths, since the media server
// may run on another system.
func absolute(p string) bool {
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\\`) {
		return true
	}
	return len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') &&
		((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z'))
}

// RefreshPaths lists the files an event changed on disk, as absolute
// Bonnyread paths. An in-place import changed nothing, so it has none.
func RefreshPaths(ctx context.Context, catalog *ent.Client, event contract.Envelope) ([]contract.RefreshPath, error) {
	type file struct {
		RootID    string `json:"rootId"`
		Path      string `json:"path"`
		NewRootID string `json:"newRootId"`
		NewPath   string `json:"newPath"`
	}
	var data struct {
		File           file            `json:"file"`
		SeriesFolder   file            `json:"seriesFolder"`
		Pack           json.RawMessage `json:"pack"`
		Retired        []file          `json:"retired"`
		TransferMethod string          `json:"transferMethod"`
		FromScan       bool            `json:"fromScan"`
		From           string          `json:"from"`
	}
	if err := json.Unmarshal(event.Data, &data); err != nil {
		return nil, nil
	}
	var changed []contract.RefreshPath
	add := func(f file, deleted, folder bool) error {
		if f.RootID == "" || f.Path == "" {
			return nil
		}
		root, err := catalog.RootFolder.Get(ctx, f.RootID)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		changed = append(changed, contract.RefreshPath{Path: path.Join(strings.ReplaceAll(root.Path, `\`, "/"), f.Path), Deleted: deleted, Folder: folder})
		return nil
	}
	switch event.Type {
	case contract.FileImported:
		if data.FromScan || data.TransferMethod == "in_place" {
			return nil, nil
		}
		if data.SeriesFolder.RootID != "" {
			if err := add(data.SeriesFolder, false, true); err != nil {
				return nil, err
			}
			for _, old := range data.Retired {
				if old.RootID == old.NewRootID && old.Path == old.NewPath {
					continue
				}
				if err := add(old, true, false); err != nil {
					return nil, err
				}
			}
			return changed, nil
		}
		if len(data.Pack) > 0 {
			return nil, nil // the pack's recorded files were already queued for refresh
		}
		err := add(data.File, false, false)
		return changed, err
	case contract.FileUpgraded:
		if err := add(data.File, false, false); err != nil {
			return nil, err
		}
		for _, retired := range data.Retired {
			if err := add(retired, true, false); err != nil {
				return nil, err
			}
		}
		return changed, nil
	case contract.FileRenamed:
		if err := add(file{RootID: data.File.RootID, Path: data.From}, true, false); err != nil {
			return nil, err
		}
		err := add(data.File, false, false)
		return changed, err
	case contract.FileDeleted:
		err := add(data.File, true, false)
		return changed, err
	}
	return nil, nil
}

// mapPath rewrites p with the longest matching mapping. Separators follow
// the mapping's target.
func mapPath(mappings []contract.PathMapping, p string) string {
	best := -1
	for i, m := range mappings {
		from := strings.TrimRight(strings.ReplaceAll(m.From, `\`, "/"), "/")
		if (p == from || strings.HasPrefix(p, from+"/")) && (best < 0 || len(from) > len(strings.TrimRight(strings.ReplaceAll(mappings[best].From, `\`, "/"), "/"))) {
			best = i
		}
	}
	if best < 0 {
		return p
	}
	m := mappings[best]
	from := strings.TrimRight(strings.ReplaceAll(m.From, `\`, "/"), "/")
	rest := strings.TrimPrefix(p, from)
	to := strings.TrimRight(m.To, `/\`)
	if strings.Contains(m.To, `\`) && !strings.Contains(m.To, "/") {
		return to + strings.ReplaceAll(rest, "/", `\`)
	}
	return to + rest
}

// parentDir is the folder of a mapped path, in its own separator style.
func parentDir(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i > 0 {
		return p[:i]
	}
	return p
}

type refreshItem struct {
	path    string
	deleted bool
	folder  bool
}

// mapped rewrites and deduplicates changed files; a file both deleted and
// changed counts as changed.
func mapped(mappings []contract.PathMapping, changes []contract.RefreshPath) []refreshItem {
	index := map[string]int{}
	var out []refreshItem
	for _, c := range changes {
		p := mapPath(mappings, c.Path)
		if i, ok := index[p]; ok {
			out[i].deleted = out[i].deleted && c.Deleted
			continue
		}
		index[p] = len(out)
		out = append(out, refreshItem{path: p, deleted: c.Deleted, folder: c.Folder})
	}
	return out
}

func folders(items []refreshItem) []string {
	var out []string
	for _, item := range items {
		dir := item.path
		if !item.folder {
			dir = parentDir(dir)
		}
		if !slices.Contains(out, dir) {
			out = append(out, dir)
		}
	}
	return out
}

// sendRefresh asks the media server to rescan the changed paths, or, for a
// test, checks the connection and credentials.
func (s *Service) sendRefresh(ctx context.Context, target *ent.NotificationTarget, changes []contract.RefreshPath, test bool) (outcome, error) {
	if ValidateMessage(target.Impl, target.Urls, target.AccessToken, target.Recipient, target.Message) != nil || len(target.Urls) != 1 {
		return outcome{status: notificationdelivery.StatusFailed, failure: "message_settings_invalid"}, nil
	}
	base := target.Urls[0]
	items := mapped(target.Message.PathMappings, changes)
	if !test && len(items) == 0 {
		return outcome{status: notificationdelivery.StatusSkipped, failure: "nothing_changed"}, nil
	}
	switch target.Impl {
	case notificationtarget.ImplPlex:
		return s.refreshPlex(ctx, target, base, items, test)
	case notificationtarget.ImplJellyfin, notificationtarget.ImplEmby:
		return s.refreshJellyfin(ctx, target, base, items, test)
	case notificationtarget.ImplKodi:
		return s.refreshKodi(ctx, target, base, items, test)
	}
	return outcome{status: notificationdelivery.StatusFailed, failure: "message_settings_invalid"}, nil
}

// refreshPlex runs a partial scan of each changed folder in the library
// section whose location contains it.
func (s *Service) refreshPlex(ctx context.Context, target *ent.NotificationTarget, base string, items []refreshItem, test bool) (outcome, error) {
	headers := http.Header{}
	headers.Set("X-Plex-Token", target.AccessToken)
	headers.Set("Accept", "application/json")
	endpoint, err := url.JoinPath(base, "library", "sections")
	if err != nil {
		return outcome{status: notificationdelivery.StatusFailed, failure: "target_url_invalid"}, nil
	}
	result, data, err := s.call(ctx, target.ProxyID, httpCall{method: http.MethodGet, endpoint: endpoint, headers: headers, read: true})
	if err != nil || result.status != notificationdelivery.StatusSent || test {
		return result, err
	}
	var listing struct {
		MediaContainer struct {
			Directory []struct {
				Key      string `json:"key"`
				Location []struct {
					Path string `json:"path"`
				} `json:"Location"`
			} `json:"Directory"`
		} `json:"MediaContainer"`
	}
	if json.Unmarshal(data, &listing) != nil {
		return outcome{status: notificationdelivery.StatusRetrying, failure: "receiver_rejected", httpStatus: result.httpStatus, attempted: true}, nil
	}
	matched := false
	for _, folder := range folders(items) {
		section, best := "", -1
		for _, dir := range listing.MediaContainer.Directory {
			for _, location := range dir.Location {
				root := strings.TrimRight(location.Path, `/\`)
				if (folder == root || strings.HasPrefix(folder, root+"/") || strings.HasPrefix(folder, root+`\`)) && len(root) > best {
					section, best = dir.Key, len(root)
				}
			}
		}
		if section == "" || strings.ContainsAny(section, "/?#") {
			continue
		}
		matched = true
		refresh, err := url.Parse(endpoint)
		if err != nil {
			return outcome{status: notificationdelivery.StatusFailed, failure: "target_url_invalid"}, nil
		}
		refresh = refresh.JoinPath(section, "refresh")
		refresh.RawQuery = url.Values{"path": {folder}}.Encode()
		if result, _, err = s.call(ctx, target.ProxyID, httpCall{method: http.MethodGet, endpoint: refresh.String(), headers: headers}); err != nil ||
			result.status != notificationdelivery.StatusSent {
			return result, err
		}
	}
	if !matched {
		return outcome{status: notificationdelivery.StatusFailed, failure: "no_matching_library", attempted: true}, nil
	}
	return result, nil
}

// refreshJellyfin reports the changed files to Library/Media/Updated, which
// Jellyfin and Emby both serve.
func (s *Service) refreshJellyfin(ctx context.Context, target *ent.NotificationTarget, base string, items []refreshItem, test bool) (outcome, error) {
	headers := http.Header{}
	if target.Impl == notificationtarget.ImplJellyfin {
		headers.Set("Authorization", `MediaBrowser Token="`+target.AccessToken+`"`)
	} else {
		headers.Set("X-Emby-Token", target.AccessToken)
	}
	if test {
		endpoint, err := url.JoinPath(base, "System", "Info")
		if err != nil {
			return outcome{status: notificationdelivery.StatusFailed, failure: "target_url_invalid"}, nil
		}
		result, _, err := s.call(ctx, target.ProxyID, httpCall{method: http.MethodGet, endpoint: endpoint, headers: headers})
		return result, err
	}
	type update struct {
		Path       string `json:"Path"`
		UpdateType string `json:"UpdateType"`
	}
	updates := make([]update, 0, len(items))
	for _, item := range items {
		kind := "Modified"
		if item.deleted {
			kind = "Deleted"
		}
		updates = append(updates, update{Path: item.path, UpdateType: kind})
	}
	endpoint, err := url.JoinPath(base, "Library", "Media", "Updated")
	if err != nil {
		return outcome{status: notificationdelivery.StatusFailed, failure: "target_url_invalid"}, nil
	}
	payload, err := json.Marshal(map[string]any{"Updates": updates})
	if err != nil {
		return outcome{}, err
	}
	result, _, err := s.call(ctx, target.ProxyID, httpCall{method: http.MethodPost, endpoint: endpoint, body: payload, headers: headers})
	return result, err
}

// refreshKodi scans each changed folder with VideoLibrary.Scan and, when
// files were removed, cleans the library. The access token, when set, is
// "user:password" for HTTP basic authentication.
func (s *Service) refreshKodi(ctx context.Context, target *ent.NotificationTarget, base string, items []refreshItem, test bool) (outcome, error) {
	endpoint, err := url.JoinPath(base, "jsonrpc")
	if err != nil {
		return outcome{status: notificationdelivery.StatusFailed, failure: "target_url_invalid"}, nil
	}
	headers := http.Header{}
	if target.AccessToken != "" {
		headers.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(target.AccessToken)))
	}
	rpc := func(method string, params map[string]any) (outcome, error) {
		payload, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		if err != nil {
			return outcome{}, err
		}
		result, data, err := s.call(ctx, target.ProxyID, httpCall{method: http.MethodPost, endpoint: endpoint, body: payload, headers: headers, read: true})
		if err != nil || result.status != notificationdelivery.StatusSent {
			return result, err
		}
		var reply struct {
			Error *json.RawMessage `json:"error"`
		}
		if json.Unmarshal(data, &reply) != nil || reply.Error != nil {
			return outcome{status: notificationdelivery.StatusRetrying, failure: "receiver_rejected", httpStatus: result.httpStatus, attempted: true}, nil
		}
		return result, nil
	}
	if test {
		return rpc("JSONRPC.Ping", map[string]any{})
	}
	var result outcome
	for _, folder := range folders(items) {
		separator := "/"
		if strings.Contains(folder, `\`) && !strings.Contains(folder, "/") {
			separator = `\`
		}
		if result, err = rpc("VideoLibrary.Scan", map[string]any{"directory": folder + separator, "showdialogs": false}); err != nil ||
			result.status != notificationdelivery.StatusSent {
			return result, err
		}
	}
	if slices.ContainsFunc(items, func(item refreshItem) bool { return item.deleted }) {
		return rpc("VideoLibrary.Clean", map[string]any{"showdialogs": false})
	}
	return result, nil
}
