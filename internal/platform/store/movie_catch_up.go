package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
)

// legacyMovie is one row of the legacy movies table, read by the catch-up
// projection before dropLegacyMoviesVersion drops it.
type legacyMovie struct {
	id       int64
	metadata string
	title    string
	year     int
	slot     string
	slotPath string
	external []string
	runtime  sql.NullInt64
	itemID   int64
}

// legacyMovieFile is one legacy media_files row without a catalog file.
type legacyMovieFile struct {
	id, size, mtime          int64
	root, path, state        string
	source, quality          string
	candidate, key, transfer sql.NullString
	missingSince             sql.NullInt64
}

// unprojectedMovie names a legacy movie that the catch-up projection could
// not place in the unified catalog, and why.
type unprojectedMovie struct {
	movie  legacyMovie
	reason string
}

// catchUpLegacyMovies projects every legacy movie onto the unified catalog
// (Item, Title, TitleSlot, ItemSlot, CatalogFile, RDM-005) with plain SQL
// against the schema just before dropLegacyMoviesVersion, in the migration
// transaction. The start-up projection of earlier builds did the same, so on
// a database that ran one it changes nothing. It returns the movies that
// cannot be projected; the caller refuses the drop while any remain.
func catchUpLegacyMovies(ctx context.Context, tx *sql.Tx, postgres bool) ([]unprojectedMovie, error) {
	c := catchUp{tx: tx, postgres: postgres, now: time.Now().UTC()}
	movies, err := c.movies(ctx)
	if err != nil {
		return nil, err
	}
	var out []unprojectedMovie
	for _, m := range movies {
		reason, err := c.project(ctx, m)
		if err != nil {
			return nil, fmt.Errorf("project legacy movie %d %q: %w", m.id, m.title, err)
		}
		if reason != "" {
			out = append(out, unprojectedMovie{m, reason})
		}
	}
	return out, nil
}

// unprojectedMoviesError names the movies that block the drop and the fix.
func unprojectedMoviesError(movies []unprojectedMovie) error {
	var b strings.Builder
	fmt.Fprintf(&b, "%d legacy movies cannot be moved to the unified catalog, and migration %s drops the legacy movie tables; nothing was changed:", len(movies), dropLegacyMoviesVersion)
	for i, u := range movies {
		if i == 20 {
			fmt.Fprintf(&b, "\n  ... and %d more", len(movies)-i)
			break
		}
		fmt.Fprintf(&b, "\n  movie %d %q (%d): %s", u.movie.id, u.movie.title, u.movie.year, u.reason)
	}
	b.WriteString("\nFix: start the previous Bonnyread release once so it creates the library root folder, add a movie quality profile, then upgrade again")
	return errors.New(b.String())
}

type catchUp struct {
	tx       *sql.Tx
	postgres bool
	now      time.Time
}

func (c catchUp) exec(ctx context.Context, query string, args ...any) error {
	_, err := c.tx.ExecContext(ctx, Bind(c.postgres, query), args...)
	return err
}

func (c catchUp) row(ctx context.Context, query string, args ...any) *sql.Row {
	return c.tx.QueryRowContext(ctx, Bind(c.postgres, query), args...)
}

// id returns the first column as an id, or zero when there is no row.
func (c catchUp) id(ctx context.Context, query string, args ...any) (int64, error) {
	var id int64
	err := c.row(ctx, query, args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func (c catchUp) exists(ctx context.Context, query string, args ...any) (bool, error) {
	var found int
	err := c.row(ctx, "SELECT count(*) FROM ("+query+") AS found", args...).Scan(&found)
	return found > 0, err
}

func (c catchUp) movies(ctx context.Context) ([]legacyMovie, error) {
	rows, err := c.tx.QueryContext(ctx, `SELECT id, metadata_id, title, year, slot, COALESCE(slot_path, ''), external_ids, runtime_minutes, item_id
		FROM movies ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []legacyMovie
	for rows.Next() {
		var m legacyMovie
		var external []byte
		var item sql.NullInt64
		if err := rows.Scan(&m.id, &m.metadata, &m.title, &m.year, &m.slot, &m.slotPath, &external, &m.runtime, &item); err != nil {
			return nil, err
		}
		if len(external) > 0 {
			if err := json.Unmarshal(external, &m.external); err != nil {
				return nil, fmt.Errorf("movie %d external ids: %w", m.id, err)
			}
		}
		m.itemID = item.Int64
		out = append(out, m)
	}
	return out, rows.Err()
}

func (c catchUp) legacyFiles(ctx context.Context, movieID int64) ([]legacyMovieFile, error) {
	rows, err := c.tx.QueryContext(ctx, Bind(c.postgres, `SELECT id, size_bytes, mtime_ns, root_id, path, state, source, quality,
		candidate_id, file_key, transfer, missing_since_ms FROM media_files WHERE movie_id = ? AND catalog_file_id IS NULL ORDER BY id`), movieID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []legacyMovieFile
	for rows.Next() {
		var f legacyMovieFile
		if err := rows.Scan(&f.id, &f.size, &f.mtime, &f.root, &f.path, &f.state, &f.source, &f.quality,
			&f.candidate, &f.key, &f.transfer, &f.missingSince); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// project mirrors the start-up projection of the build before the drop. It
// returns why the movie cannot be projected, or "".
func (c catchUp) project(ctx context.Context, m legacyMovie) (string, error) {
	if m.itemID == 0 {
		// Migration movieItemIDsVersion gave every movie an item.
		return "it has no catalog item", nil
	}
	if err := c.projectItem(ctx, m); err != nil {
		return "", err
	}
	titleID, err := c.id(ctx, "SELECT id FROM titles WHERE item_id = ?", m.itemID)
	if err == nil && titleID == 0 {
		titleID, err = c.id(ctx, `INSERT INTO titles (created_at, updated_at, kind, media_kind, include_specials, item_id)
			VALUES (?, ?, 'movie', 'movie', ?, ?) RETURNING id`, c.now, c.now, false, m.itemID)
	}
	if err != nil {
		return "", err
	}
	slotID, err := c.slotDefinition(ctx, m.slot)
	if err != nil {
		return "", err
	}
	legacy, err := c.legacyFiles(ctx, m.id)
	if err != nil {
		return "", err
	}
	root, folder, err := c.location(ctx, m, legacy)
	if err != nil {
		return "", err
	}
	profile, err := c.profile(ctx, m.slot)
	if err != nil {
		return "", err
	}
	slotted, err := c.exists(ctx, "SELECT 1 FROM item_slots WHERE item_id = ?", m.itemID)
	if err != nil {
		return "", err
	}
	switch {
	case slotted && len(legacy) == 0:
		// Projected by an earlier build. Nothing to copy.
		return "", c.linkDownloads(ctx, m.itemID)
	case root == "" && m.slotPath != "":
		return "it was adopted, but none of its files is in a library root folder", nil
	case root == "":
		return "no movie root folder is the default import root", nil
	case profile == 0:
		return "there is no movie quality profile", nil
	}
	monitored := m.slotPath == ""
	var titleSlot int64
	var current struct {
		root, path string
		profile    int64
	}
	err = c.row(ctx, "SELECT id, root_folder_id, path, quality_profile_id FROM title_slots WHERE title_id = ? AND slot_definition_id = ?",
		titleID, slotID).Scan(&titleSlot, &current.root, &current.path, &current.profile)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		titleSlot, err = c.id(ctx, `INSERT INTO title_slots (created_at, updated_at, path, quality_profile_id, monitored, title_id, slot_definition_id, root_folder_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`, c.now, c.now, folder, profile, true, titleID, slotID, root)
	case err == nil && !monitored && current.profile != profile:
		// An adopted placement moves only by a fenced rescan (IMP-079).
		err = c.exec(ctx, "UPDATE title_slots SET quality_profile_id = ?, updated_at = ? WHERE id = ?", profile, c.now, titleSlot)
	case err == nil && monitored && (current.root != root || current.path != folder || current.profile != profile):
		err = c.exec(ctx, "UPDATE title_slots SET root_folder_id = ?, path = ?, quality_profile_id = ?, updated_at = ? WHERE id = ?",
			root, folder, profile, c.now, titleSlot)
	}
	if err != nil {
		return "", err
	}
	var itemSlot, slotTitleSlot int64
	err = c.row(ctx, "SELECT id, title_slot_id FROM item_slots WHERE item_id = ? AND slot_definition_id = ?", m.itemID, slotID).
		Scan(&itemSlot, &slotTitleSlot)
	if err == nil && slotTitleSlot != titleSlot {
		// title_slot_id is immutable. Only a hand-edited catalog gets here.
		if err = c.exec(ctx, "DELETE FROM item_slots WHERE id = ?", itemSlot); err == nil {
			err = sql.ErrNoRows
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		itemSlot, err = c.id(ctx, `INSERT INTO item_slots (created_at, updated_at, monitored, coverage, version, item_id, title_slot_id, slot_definition_id, edition_locked)
			VALUES (?, ?, ?, 'none', 1, ?, ?, ?, ?) RETURNING id`, c.now, c.now, monitored, m.itemID, titleSlot, slotID, false)
	}
	if err != nil {
		return "", err
	}
	blocked, err := c.copyFiles(ctx, titleSlot, itemSlot, legacy)
	if err != nil {
		return "", err
	}
	covered, err := c.exists(ctx, `SELECT 1 FROM catalog_files JOIN catalog_file_links ON catalog_file_links.file_id = catalog_files.id
		WHERE catalog_files.state = 'present' AND catalog_file_links.item_slot_id = ?`, itemSlot)
	if err != nil {
		return "", err
	}
	coverage := "none"
	if covered {
		coverage = "complete"
	}
	// DOM-047: incumbents and monitoring changes bump the version.
	if err := c.exec(ctx, "UPDATE item_slots SET monitored = ?, coverage = ?, version = version + 1, updated_at = ? WHERE id = ?",
		monitored, coverage, c.now, itemSlot); err != nil {
		return "", err
	}
	if err := c.linkDownloads(ctx, m.itemID); err != nil {
		return "", err
	}
	return blocked, nil
}

// projectItem refreshes the movie item and adds the TMDb and IMDb ids that
// no other row claims.
func (c catchUp) projectItem(ctx context.Context, m legacyMovie) error {
	var release sql.NullTime
	if err := c.row(ctx, "SELECT release_at FROM items WHERE id = ?", m.itemID).Scan(&release); err != nil {
		return err
	}
	if err := c.exec(ctx, "UPDATE items SET title = ?, clean_title = ?, runtime_min = COALESCE(?, runtime_min), updated_at = ? WHERE id = ?",
		m.title, catalogrow.CleanTitle(m.title), m.runtime, c.now, m.itemID); err != nil {
		return err
	}
	if !release.Valid || release.Time.UTC().Year() != m.year {
		// The view reads the year from the item.
		if err := c.exec(ctx, "UPDATE items SET release_at = ?, release_precision = 'year' WHERE id = ?",
			time.Date(m.year, time.January, 1, 0, 0, 0, 0, time.UTC), m.itemID); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for _, raw := range append([]string{strings.TrimPrefix(m.metadata, "library:")}, m.external...) {
		provider, value, ok := strings.Cut(raw, ":")
		if !ok || value == "" || seen[raw] {
			continue
		}
		seen[raw] = true
		var namespace string
		switch provider {
		case "tmdb":
			namespace = "movie"
		case "imdb":
			namespace = "title"
		case "fixture":
			namespace = "movie"
		default:
			continue
		}
		taken, err := c.exists(ctx, `SELECT 1 FROM external_ids WHERE (provider = ? AND namespace = ? AND value = ?)
			OR (item_id = ? AND provider = ? AND namespace = ? AND state = 'active')`, provider, namespace, value, m.itemID, provider, namespace)
		if err != nil {
			return err
		}
		if taken {
			continue
		}
		if err := c.exec(ctx, `INSERT INTO external_ids (created_at, updated_at, provider, namespace, value, state, item_id)
			VALUES (?, ?, ?, ?, ?, 'active', ?)`, c.now, c.now, provider, namespace, value, m.itemID); err != nil {
			return err
		}
	}
	return nil
}

func (c catchUp) slotDefinition(ctx context.Context, slot string) (string, error) {
	id := catalogrow.MovieSlotDefinitionID(slot)
	found, err := c.exists(ctx, "SELECT 1 FROM slot_definitions WHERE id = ?", id)
	if err != nil || found {
		return id, err
	}
	// A user may already have a movie slot with this name under another id.
	var named string
	err = c.row(ctx, "SELECT id FROM slot_definitions WHERE media_kind = 'movie' AND name = ?", slot).Scan(&named)
	if err == nil {
		return named, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return id, c.exec(ctx, `INSERT INTO slot_definitions (id, created_at, updated_at, media_kind, name, position, quality_family, score_domain, discriminator, default_for_requests, prefer_indexer_flags)
		VALUES (?, ?, ?, 'movie', ?, 0, 'video', 'movie', ?, ?, ?)`, id, c.now, c.now, slot, slot, false, false)
}

// location returns the root folder and root-relative folder of the movie's
// slot: the folder of its first file, else, for the monitored movie, a
// "Title (Year)" folder in the default movie root.
func (c catchUp) location(ctx context.Context, m legacyMovie, legacy []legacyMovieFile) (string, string, error) {
	var root, file string
	err := c.row(ctx, `SELECT catalog_files.root_folder_id, catalog_files.path FROM catalog_files
		JOIN catalog_file_links ON catalog_file_links.file_id = catalog_files.id
		JOIN item_slots ON item_slots.id = catalog_file_links.item_slot_id
		WHERE item_slots.item_id = ? ORDER BY catalog_files.id LIMIT 1`, m.itemID).Scan(&root, &file)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", err
	}
	if root == "" {
		for _, f := range legacy {
			ok, err := c.rootExists(ctx, f.root)
			if err != nil {
				return "", "", err
			}
			if ok {
				root, file = f.root, f.path
				break
			}
		}
	}
	if root != "" {
		// TitleSlot.path is relative to the root (DOM-043).
		folder := path.Dir(file)
		if folder == "." {
			folder = strings.TrimSuffix(file, path.Ext(file))
		}
		return root, folder, nil
	}
	if m.slotPath != "" {
		return "", "", nil
	}
	err = c.row(ctx, "SELECT id FROM root_folders WHERE media_kind = 'movie' AND default_import = ? ORDER BY id LIMIT 1", true).Scan(&root)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	folder := strings.NewReplacer("/", " ", "\\", " ").Replace(fmt.Sprintf("%s (%d)", m.title, m.year))
	return root, strings.TrimSpace(folder), nil
}

// profile returns the slot's linked quality profile (PRF-084), else the
// oldest movie profile, else zero.
func (c catchUp) profile(ctx context.Context, slot string) (int64, error) {
	id, err := c.id(ctx, "SELECT quality_profile_id FROM slot_profiles WHERE media_kind = 'movie' AND slot = ?", slot)
	if err != nil || id != 0 {
		return id, err
	}
	return c.id(ctx, "SELECT id FROM quality_profiles WHERE media_kind = 'movie' ORDER BY id LIMIT 1")
}

// copyFiles copies legacy media files and their extras into catalog files of
// the title slot and links them to the item slot. It returns why a file could
// not be copied, or "".
func (c catchUp) copyFiles(ctx context.Context, titleSlot, itemSlot int64, files []legacyMovieFile) (string, error) {
	var blocked []string
	for _, f := range files {
		ok, err := c.rootExists(ctx, f.root)
		if err != nil {
			return "", err
		}
		if !ok {
			blocked = append(blocked, fmt.Sprintf("file %q is in no library root folder", f.path))
			continue
		}
		var fileID int64
		var owner sql.NullInt64
		err = c.row(ctx, "SELECT id, title_slot_id FROM catalog_files WHERE root_folder_id = ? AND path = ?", f.root, f.path).Scan(&fileID, &owner)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			var missing any
			if f.state == "missing" {
				missing = time.UnixMilli(f.missingSince.Int64).UTC()
			}
			fileID, err = c.id(ctx, `INSERT INTO catalog_files (created_at, updated_at, path, size_bytes, state, missing_since, root_folder_id, title_slot_id,
				file_key, mtime_ns, quality, source, candidate_id, transfer) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
				c.now, c.now, f.path, f.size, f.state, missing, f.root, titleSlot, emptyNull(f.key), f.mtime, f.quality, f.source,
				emptyNull(f.candidate), emptyNull(f.transfer))
			if err == nil {
				err = c.exec(ctx, `INSERT INTO catalog_file_extras (path, kind, managed, language, forced, hearing_impaired, created_at, file_id)
					SELECT path, kind, managed, language, forced, hearing_impaired, ?, ? FROM extra_files WHERE media_file_id = ? ORDER BY id`,
					c.now, fileID, f.id)
			}
		case err == nil && (!owner.Valid || owner.Int64 != titleSlot):
			blocked = append(blocked, fmt.Sprintf("file %q belongs to another title", f.path))
			continue
		}
		if err != nil {
			return "", err
		}
		linked, err := c.exists(ctx, "SELECT 1 FROM catalog_file_links WHERE file_id = ? AND item_slot_id = ?", fileID, itemSlot)
		if err == nil && !linked {
			err = c.exec(ctx, "INSERT INTO catalog_file_links (created_at, file_id, item_slot_id) VALUES (?, ?, ?)", c.now, fileID, itemSlot)
		}
		if err == nil {
			err = c.exec(ctx, "UPDATE media_files SET catalog_file_id = ? WHERE id = ?", fileID, f.id)
		}
		if err != nil {
			return "", err
		}
	}
	return strings.Join(blocked, "; "), nil
}

// rootExists reports whether root names a root folder.
func (c catchUp) rootExists(ctx context.Context, root string) (bool, error) {
	if root == "" {
		return false, nil
	}
	return c.exists(ctx, "SELECT 1 FROM root_folders WHERE id = ?", root)
}

// linkDownloads points the movie's downloads at its item slot.
func (c catchUp) linkDownloads(ctx context.Context, itemID int64) error {
	slot, err := c.id(ctx, "SELECT id FROM item_slots WHERE item_id = ? ORDER BY id LIMIT 1", itemID)
	if err != nil || slot == 0 {
		return err
	}
	return c.exec(ctx, "UPDATE downloads SET item_slot_id = ? WHERE item_id = ? AND (item_slot_id IS NULL OR item_slot_id <> ?)", slot, itemID, slot)
}

func emptyNull(value sql.NullString) any {
	if !value.Valid || value.String == "" {
		return nil
	}
	return value.String
}
