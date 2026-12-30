package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingscheme"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

// A TV import is planned in two steps. inspectTVImport hashes the payload
// outside a transaction. planTVImport then derives the destination inside the
// Tx that records the journal, so numbering and root are current. Neither step
// writes to the library or the catalog.

var (
	errTVImportMismatch    = errors.New("the payload does not match the selected TV episode")
	errTVImportUnavailable = errors.New("the selected TV episode is no longer in the catalog")
	errTVImportRoot        = errors.New("the TV root folder is not a verified writable library")
	errTVImportName        = errors.New("TV naming produced no usable library path")
)

// inspectTVImport finds and fingerprints the one video of a finished download.
// It reads only the TV download category. The effect has no destination yet.
func (app *App) inspectTVImport(ctx context.Context, row *ent.Download, storage string) (placement.Effect, error) {
	if err := checkTVImportPlannable(row); err != nil {
		return placement.Effect{}, err
	}
	if app.staged(storage) {
		return app.inspectStaged(ctx, row.ID, storage)
	}
	if row.TorrentTarget != "" {
		return app.inspectTorrentPayload(ctx, row.ID, storage)
	}
	return app.inspectPayload(ctx, nzbfast.TVCategory, row.ID, storage)
}

// inspectTorrentPayload fingerprints the one video of a finished torrent,
// which must be inside the Download's own save path (EVL-090: one library
// file per target).
func (app *App) inspectTorrentPayload(ctx context.Context, id, storage string) (placement.Effect, error) {
	roots, ok := app.files.(interface {
		TorrentFile(string, string, string) (string, error)
	})
	if !ok {
		return placement.Effect{}, errors.New("torrent payload inspection is unavailable")
	}
	source, err := roots.TorrentFile(storage, qbittorrent.Category, id)
	if err != nil {
		return placement.Effect{}, err
	}
	fingerprint, err := app.files.Inspect(ctx, source)
	return placement.Effect{ID: id, Source: source, Fingerprint: fingerprint}, err
}

// planTVImport returns the journal for an inspected payload. Call it in the Tx
// that passes the journal to RecordTVObservation.
//
// An episode without a title is stored as "TBA" and is planned under that name.
// The wait for a real title (IMP-034) is not implemented yet.
func planTVImport(ctx context.Context, tx *store.Tx, payload placement.Effect) (store.TVImportJournal, error) {
	var none store.TVImportJournal
	row, err := tx.Catalog.Download.Query().Where(download.IDEQ(payload.ID)).Only(ctx)
	if err != nil {
		return none, err
	}
	if err := checkTVImportPlannable(row); err != nil {
		return none, err
	}
	slotID, err := downloadrow.DownloadItemSlot(ctx, tx.Catalog, row.ID)
	if err != nil {
		return none, err
	}
	return planTVSlot(ctx, tx.Catalog, row, slotID, payload)
}

// planTVSlot plans the library file of one target slot of a TV Download:
// the payload must name the slot's episode, and the destination comes from
// the slot's root and naming scheme. The Download's first target and each
// attached target are planned the same way (EVL-090).
func planTVSlot(ctx context.Context, catalog *ent.Client, row *ent.Download, slotID int64, payload placement.Effect) (store.TVImportJournal, error) {
	var none store.TVImportJournal
	slot, err := catalog.ItemSlot.Query().Where(itemslot.IDEQ(slotID)).
		WithItem(func(query *ent.ItemQuery) {
			query.WithEpisodeInfo(func(info *ent.EpisodeInfoQuery) {
				info.WithSeason(func(season *ent.EntityQuery) { season.WithParent() })
			})
		}).
		WithTitleSlot(func(query *ent.TitleSlotQuery) { query.WithTitle().WithRootFolder().WithSlotDefinition() }).Only(ctx)
	if err != nil {
		return none, err
	}
	episode, titleSlot := slot.Edges.Item, slot.Edges.TitleSlot
	info, library := episode.Edges.EpisodeInfo, titleSlot.Edges.Title
	if episode.Kind != item.KindEpisode || episode.CatalogState != item.CatalogStateComplete || info == nil ||
		library.MediaKind != title.MediaKindTv || library.SeriesType == nil || library.EntityID == nil ||
		info.Edges.Season == nil || info.Edges.Season.Edges.Parent == nil || info.Edges.Season.Edges.Parent.ID != *library.EntityID {
		return none, errTVImportUnavailable
	}
	series := info.Edges.Season.Edges.Parent

	identity, err := loadTVPayloadIdentity(ctx, catalog, series, info)
	if err != nil {
		return none, err
	}
	if *library.SeriesType == title.SeriesTypeDaily {
		// The air date must still name exactly this episode (IMP-098).
		if err := tv.CheckAirDateUnique(ctx, catalog, series.ID, info); errors.Is(err, tv.ErrDailyAmbiguous) {
			return none, fmt.Errorf("%w: %w", errTVImportMismatch, err)
		} else if err != nil {
			return none, err
		}
		identity.daily = true
	}
	filename := filepath.Base(payload.Source)
	extension := filepath.Ext(filename)
	if err := identity.check(strings.TrimSuffix(filename, extension), row.ReleaseTitle); err != nil {
		return none, err
	}

	root := titleSlot.Edges.RootFolder
	if root.MediaKind != rootfolder.MediaKindTv || root.ReadOnly ||
		root.SlotDefinitionID != nil && *root.SlotDefinitionID != slot.SlotDefinitionID {
		return none, errTVImportRoot
	}
	if issue, _ := inspectRoot(root); issue != "" {
		return none, fmt.Errorf("%w: %s", errTVImportRoot, issue)
	}
	// The TitleSlot's scheme, else the root's, else the built-in (DOM-044).
	scheme, err := namingsvc.ResolveTVScheme(ctx, catalog, titleSlot)
	if err != nil {
		return none, fmt.Errorf("%w: %w", errTVImportName, err)
	}

	tv := naming.TV{
		Series: naming.Series{Type: naming.SeriesType(*library.SeriesType), Title: series.Title},
		Episodes: []naming.Episode{{Season: info.SeasonNumber, Number: info.EpisodeNumber,
			Absolute: info.AbsoluteNumber, Title: episode.Title}},
	}
	if series.Year != nil {
		tv.Series.Year = *series.Year
	}
	if info.AirDate != nil {
		tv.Episodes[0].AirDate = *info.AirDate
	}
	destination, err := renderTVDestination(titleSlot, scheme, tv, filename)
	if err != nil {
		return none, err
	}
	source := filepath.ToSlash(payload.Source)
	if !fs.ValidPath(source) {
		return none, errTVImportName
	}
	return store.TVImportJournal{RootFolderID: root.ID, SourcePath: source, LibraryPath: destination,
		SHA256: payload.Fingerprint.SHA256, SizeBytes: payload.Fingerprint.Size}, nil
}

// checkTVImportPlannable refuses restored, finished and already journaled
// rows. It must run before any file or root is opened.
func checkTVImportPlannable(row *ent.Download) error {
	if err := store.CheckTVDownloadResumable(row); err != nil {
		return err
	}
	if downloadrow.DownloadTerminal(row.Phase) {
		return store.ErrTVTransitionForbidden
	}
	if row.RootFolderID != nil {
		return store.ErrTVJournalImmutable
	}
	return nil
}

// renderTVDestination renders the library path of an episode file with the
// resolved scheme. An invalid stored scheme or an empty component fails
// planning rather than being rewritten.
func renderTVDestination(titleSlot *ent.TitleSlot, scheme namingsvc.NamingScheme, tv naming.TV, originalName string) (string, error) {
	if namingsvc.HasNamingErrors(namingsvc.NamingIssues(namingscheme.KindTv, scheme.Templates, scheme.Options)) {
		return "", errTVImportName
	}
	// The same preference as Store.TVSeasonFolders, read in this Tx.
	seasonFolder := titleSlot.SeasonFolder
	if seasonFolder == nil {
		seasonFolder = titleSlot.Edges.SlotDefinition.SeasonFolder
	}
	rest, _ := namingsvc.RenderTVScheme(scheme, tv, seasonFolder == nil || *seasonFolder, originalName)
	if rest == "" {
		return "", errTVImportName
	}
	parts := append([]string{titleSlot.Path}, strings.Split(rest, "/")...)
	for _, part := range parts {
		if part == "." || strings.ContainsAny(part, "\\\x00") || !fs.ValidPath(part) {
			return "", errTVImportName
		}
	}
	return path.Join(parts...), nil
}

// tvPayloadIdentity decides whether a payload can be the selected episode.
//
// The filename is evidence only where it makes a readable claim:
//
//   - A claim is a season and episode (S01E02, 1x02), a whole season (S01), a
//     lone episode (E02, Episode 2), an air date, or a number directly after
//     the series title. Every claim must agree with the canonical numbers, and
//     a file that also names another episode is rejected.
//   - Text before a season and episode is a series title. It must be the
//     catalog title, with or without the year, or a known alias. Case, accents
//     and punctuation are ignored. An unknown alias or a scene abbreviation is
//     therefore rejected rather than guessed.
//   - A name ending in "sample" or "trailer" is rejected.
//
// Anything else, such as a hash, random letters or only an episode title, is
// unparseable. It neither confirms nor contradicts the selection. Such a file
// is accepted only if the release title that was grabbed names exactly this
// series and episode by the current numbers. This is safe enough for the first
// slice because a download has one selected episode and exactly one video. The
// content is not probed, so a mislabelled obfuscated release is not detected.
// If the episode was renumbered after the grab, both names carry the old
// numbers and the import is refused instead of filed under a guess.
//
// For a daily series an air date is a full claim: the date must be the
// episode's local air date, every date in the name must agree, a part number
// contradicts, and the text before the date must be a known series title.
type tvPayloadIdentity struct {
	titles                    map[string]bool
	season, episode, absolute int
	airDate                   string
	daily                     bool
}

type tvNameClaim int

const (
	tvNameUnparseable tvNameClaim = iota
	tvNameConfirms
	tvNameContradicts
)

func loadTVPayloadIdentity(ctx context.Context, catalog *ent.Client, series *ent.Entity, info *ent.EpisodeInfo) (tvPayloadIdentity, error) {
	identity := tvPayloadIdentity{titles: map[string]bool{}, season: info.SeasonNumber, episode: info.EpisodeNumber}
	if info.AbsoluteNumber != nil {
		identity.absolute = *info.AbsoluteNumber
	}
	if info.AirDate != nil {
		identity.airDate = *info.AirDate
	}
	aliases, err := catalog.AltTitle.Query().Where(alttitle.EntityIDEQ(series.ID),
		alttitle.Or(alttitle.SeasonScopeIsNil(), alttitle.SeasonScopeEQ(info.SeasonNumber))).All(ctx)
	if err != nil {
		return identity, err
	}
	names := []string{series.Title}
	for _, alias := range aliases {
		names = append(names, alias.Title)
	}
	for _, name := range names {
		if key := tvTitleKey(name); key != "" {
			identity.titles[key] = true
			if series.Year != nil {
				identity.titles[key+strconv.Itoa(*series.Year)] = true
			}
		}
	}
	return identity, nil
}

func (identity tvPayloadIdentity) check(filename, releaseTitle string) error {
	switch identity.claim(filename) {
	case tvNameConfirms:
		return nil
	case tvNameContradicts:
		return fmt.Errorf("%w: the filename names something else", errTVImportMismatch)
	}
	if identity.claim(releaseTitle) != tvNameConfirms {
		return fmt.Errorf("%w: neither the filename nor the release title identifies it", errTVImportMismatch)
	}
	return nil
}

const (
	tvNameStart = `(?i)(?:^|[^\p{L}\p{N}])`
	tvNameEnd   = `(?:v[0-9])?(?:$|[^\p{L}\p{N}])`
)

var (
	// The tail holds adjacent episodes, as in S01E02E03, S01E02.S01E03 and
	// S01E02-03. A spaced number, as in "S01E02 - 24 Hours", is title text.
	tvCoordinate = regexp.MustCompile(tvNameStart + `(?:s([0-9]{1,4})[-._ ]*e([0-9]{1,4})|([0-9]{1,2})x([0-9]{2,3}))` +
		`((?:[-+&._ ]*(?:(?:s[0-9]{1,4}[-._ ]*)?e[0-9]{1,4}|[0-9]{1,2}x[0-9]{2,3})|[-+&][0-9]{1,3})*)` + tvNameEnd)
	tvTailEpisode  = regexp.MustCompile(`(?i)(?:s([0-9]{1,4})[-._ ]*e|([0-9]{1,2})x|[e+&-])([0-9]{1,4})`)
	tvSeasonOnly   = regexp.MustCompile(tvNameStart + `(?:s|season[-._ ]*)([0-9]{1,4})` + tvNameEnd)
	tvEpisodeOnly  = regexp.MustCompile(tvNameStart + `(?:e|ep[-._ ]*|episode[-._ ]*)([0-9]{1,4})` + tvNameEnd)
	tvNameDate     = regexp.MustCompile(`(?:^|[^0-9])((?:19|20)[0-9]{2})[-._ ]([0-9]{2})[-._ ]([0-9]{2})(?:$|[^0-9])`)
	tvBareNumber   = regexp.MustCompile(`[-._ ]([0-9]{1,4})` + tvNameEnd)
	tvNameYear     = regexp.MustCompile(`^(?:19|20)[0-9]{2}$`)
	tvNameHash     = regexp.MustCompile(`(?i)^[0-9a-f-]{16,}$`)
	tvLeadingGroup = regexp.MustCompile(`^\s*\[[^\]]*\]`)
	tvNotEpisode   = regexp.MustCompile(tvNameStart + `(?:sample|trailer)$`)
)

func (identity tvPayloadIdentity) claim(name string) tvNameClaim {
	name = tvLeadingGroup.ReplaceAllString(name, "")
	if tvNameHash.MatchString(name) {
		return tvNameUnparseable // A UUID can contain "-e123-".
	}
	if tvNotEpisode.MatchString(name) {
		return tvNameContradicts
	}
	if date := tvNameDate.FindStringSubmatch(name); date != nil && identity.airDate != "" &&
		strings.Join(date[1:], "-") != identity.airDate {
		return tvNameContradicts
	}
	if tvEpisodeRange.MatchString(name) {
		return tvNameContradicts
	}
	if identity.daily {
		if claim, decided := identity.dailyClaim(name); decided {
			return claim
		}
	}
	if first := tvCoordinate.FindStringSubmatchIndex(name); first != nil {
		return identity.coordinateClaim(name, first[0])
	}

	season := tvSeasonOnly.FindStringSubmatchIndex(name)
	episode := tvEpisodeOnly.FindStringSubmatchIndex(name)
	switch {
	case season != nil && (episode == nil || !tvNumberIs(name[season[2]:season[3]], identity.season)):
		return tvNameContradicts
	case episode != nil && !tvNumberIs(name[episode[2]:episode[3]], identity.episode):
		return tvNameContradicts
	case season != nil && season[0] < episode[0]:
		return identity.titleClaim(name[:season[0]])
	case episode != nil:
		return tvNameUnparseable // An episode number alone names no season.
	}
	// "Series - 07" may use the episode, absolute or compact (107) number.
	for _, number := range tvBareNumber.FindAllStringSubmatchIndex(name, -1) {
		if !identity.titles[tvTitleKey(name[:number[0]])] {
			continue
		}
		text := name[number[2]:number[3]]
		if !tvNumberIs(text, identity.episode) && !tvNumberIs(text, identity.season*100+identity.episode) &&
			!(identity.absolute > 0 && tvNumberIs(text, identity.absolute)) &&
			!tvNameYear.MatchString(text) {
			return tvNameContradicts
		}
		break
	}
	return tvNameUnparseable
}

var (
	tvNamePart = regexp.MustCompile(tvNameStart + `(?:part|pt)[-._ ]*[0-9ivx]+` + tvNameEnd)
	// A day range after a date, as in 2026.12.20-21 or 2026.12.20.to.21. A
	// spaced number, as in "2026-12-20 - 12 Angry Men", is title text.
	tvNameDayRange = regexp.MustCompile(`(?i)^(?:[-+&]|[-._ ]+(?:to|and|thru|through)[-._ ]+)[0-9]{1,2}(?:$|[^\p{L}\p{N}])`)
	// An episode range, as in E140-141, Ep.140&E141 or Episode 2+3.
	tvEpisodeRange = regexp.MustCompile(tvNameStart + `(?:e|ep[-._ ]*|episode[-._ ]*)[0-9]{1,4}[-+&]e?[0-9]{1,4}` + tvNameEnd)
)

// dailyClaim decides a name that carries an air date. The date names the
// episode on its own, so a series title before the date or before any season
// or episode marker must be known, and a day range or part contradicts. A name
// that also has a season or episode marker under a known title is left to the
// standard checks, which compare it with the canonical numbers.
func (identity tvPayloadIdentity) dailyClaim(name string) (tvNameClaim, bool) {
	first := -1
	for offset := 0; offset < len(name); {
		date := tvNameDate.FindStringSubmatchIndex(name[offset:])
		if date == nil {
			break
		}
		if strings.Join([]string{name[offset+date[2] : offset+date[3]], name[offset+date[4] : offset+date[5]],
			name[offset+date[6] : offset+date[7]]}, "-") != identity.airDate || tvNameDayRange.MatchString(name[offset+date[7]:]) {
			return tvNameContradicts, true
		}
		if first < 0 {
			first = offset + date[2]
		}
		offset += date[3] // Rescan from the month so adjacent dates are found.
	}
	if first < 0 {
		return tvNameUnparseable, false
	}
	if tvNamePart.MatchString(name[first:]) {
		return tvNameContradicts, true
	}
	prefix, marked := first, false
	for _, marker := range []*regexp.Regexp{tvCoordinate, tvSeasonOnly, tvEpisodeOnly} {
		if at := marker.FindStringIndex(name); at != nil {
			marked, prefix = true, min(prefix, at[0])
		}
	}
	claim := identity.titleClaim(name[:prefix])
	if marked && claim != tvNameContradicts {
		return tvNameUnparseable, false
	}
	return claim, true
}

// coordinateClaim checks each coordinate in the name and the title before the
// first one.
func (identity tvPayloadIdentity) coordinateClaim(name string, first int) tvNameClaim {
	for _, match := range tvCoordinate.FindAllStringSubmatch(name, -1) {
		if !tvNumberIs(match[1]+match[3], identity.season) || !tvNumberIs(match[2]+match[4], identity.episode) {
			return tvNameContradicts
		}
		for _, next := range tvTailEpisode.FindAllStringSubmatch(match[5], -1) {
			if season := next[1] + next[2]; season != "" && !tvNumberIs(season, identity.season) || !tvNumberIs(next[3], identity.episode) {
				return tvNameContradicts
			}
		}
	}
	return identity.titleClaim(name[:first])
}

func (identity tvPayloadIdentity) titleClaim(prefix string) tvNameClaim {
	key := tvTitleKey(prefix)
	switch {
	case key == "":
		return tvNameUnparseable // The numbers agree, but no series is named.
	case identity.titles[key]:
		return tvNameConfirms
	default:
		return tvNameContradicts
	}
}

func tvNumberIs(text string, want int) bool {
	number, err := strconv.Atoi(text)
	return err == nil && number == want
}

// tvTitleKey keeps only folded letters and digits, so that "Café & Harbor:
// Dawn" and "cafe.and.harbor.dawn" are equal.
func tvTitleKey(value string) string {
	folded := norm.NFKD.String(cases.Fold().String(strings.ReplaceAll(value, "&", " and ")))
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return r
		}
		return -1
	}, folded)
}
