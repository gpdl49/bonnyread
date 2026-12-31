package importing

import (
	"context"
	"path"
	"path/filepath"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/domain/library/probe"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
)

// FileHolders loads the same evidence as FileHolder in batches for list and
// season queries. Each file is parsed once, including files linked to several slots.
func FileHolders(ctx context.Context, engine releaseparser.Engine, client *ent.Client, files []*ent.CatalogFile, kind string, languages ...facts.Item) (map[int64]evaluate.Incumbent, error) {
	var language facts.Item
	if len(languages) > 0 {
		language = languages[0]
	}
	releases := make(map[int64]*ent.Download)
	if kind == "tv" && len(files) != 0 {
		ids := make([]int64, 0, len(files))
		for _, f := range files {
			ids = append(ids, f.ID)
		}
		targets, err := client.DownloadTarget.Query().Where(downloadtarget.MediaFileIDIn(ids...),
			downloadtarget.HasDownloadWith(download.PhaseEQ(download.PhaseImported), download.ReleaseTitleNEQ(""))).
			WithDownload().Order(downloadtarget.ByDownloadID()).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, target := range targets {
			releases[*target.MediaFileID] = target.Edges.Download
		}
	}
	probes, err := probe.CachedFiles(ctx, client, files)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]evaluate.Incumbent, len(files))
	for _, f := range files {
		out[f.ID] = makeFileHolder(engine, f, kind, releases[f.ID], probes[f.ID], language)
	}
	return out, nil
}

// CutoffFileHolders uses the same file evidence as FileHolders. A profile
// without a scored format only needs TV source, resolution and quality.
func CutoffFileHolders(ctx context.Context, engine releaseparser.Engine, client *ent.Client, files []*ent.CatalogFile, kind string, scores bool) (map[int64]evaluate.Incumbent, error) {
	if kind == "tv" && !scores {
		if parser, ok := engine.(interface {
			ParseTVCutoffFacts(string) (releaseparser.TVReleaseFacts, error)
		}); ok {
			engine = cutoffEngine{Engine: engine, parse: parser.ParseTVCutoffFacts}
		}
	}
	return FileHolders(ctx, engine, client, files, kind)
}

type cutoffEngine struct {
	releaseparser.Engine
	parse func(string) (releaseparser.TVReleaseFacts, error)
}

func (e cutoffEngine) ParseTVRelease(name string) (releaseparser.TVReleaseFacts, error) {
	return e.parse(name)
}

func makeFileHolder(engine releaseparser.Engine, file *ent.CatalogFile, kind string, release *ent.Download, info *libraryscan.MediaInfo, language facts.Item) evaluate.Incumbent {
	var name string
	if release != nil {
		name = release.ReleaseTitle
	} else {
		name = path.Base(filepath.ToSlash(file.Path))
		name = name[:len(name)-len(path.Ext(name))]
	}
	var created time.Time
	if kind == "tv" {
		created = file.CreatedAt
	}
	holder := evaluate.NewIncumbent(engine, kind, evaluate.File, strconv.FormatInt(file.ID, 10), name, created, language)
	if release != nil && release.ReleaseMetadata != nil {
		ApplyDownloadEvidence(&holder, release, time.Now())
	}
	if kind != "tv" && file.Quality != "" {
		holder.Quality.Quality = file.Quality
		holder.Facts.Quality = cond.Is(file.Quality)
	}
	evaluation.ApplyFileProbe(&holder, info)
	if kind == "tv" {
		ApplyTVFileQuality(&holder, file.Quality, info)
	}
	return holder
}
