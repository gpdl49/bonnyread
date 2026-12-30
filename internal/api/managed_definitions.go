package api

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

func DefinitionFeedResource(value managed.DefinitionFeed) gen.DefinitionFeed {
	row := value.Row
	if row == nil {
		return gen.DefinitionFeed{}
	}
	out := gen.DefinitionFeed{
		Id: row.ID, Kind: gen.DefinitionFeedKind(row.Kind), RepoUrl: row.RepoURL, Path: row.Path,
		SchemaVersion: row.SchemaVersion, Ref: row.Ref, Enabled: row.Enabled, PinnedCommit: row.PinnedCommit,
		PinnedTree: row.PinnedTree, Follow: row.Follow, LastChecked: row.LastChecked, LastError: row.LastError, Version: row.Version,
	}
	if set := value.ActiveSet; set != nil {
		out.ActiveCommit = &set.Commit
		out.Definitions, out.ValidDefinitions = set.Report.Definitions, set.Report.Valid
	}
	return out
}
