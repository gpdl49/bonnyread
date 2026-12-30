package downloads

import (
	"context"
	"errors"
	"fmt"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/pathmap"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadpathmapping"
)

type PathMapping struct {
	Client       downloadpathmapping.Client
	RemotePrefix string
	LocalPrefix  string
}

type PathMappingError string

func (err PathMappingError) Error() string { return string(err) }

func PathMappings(ctx context.Context, catalog *ent.Client) ([]*ent.DownloadPathMapping, error) {
	return catalog.DownloadPathMapping.Query().
		Order(ent.Asc(downloadpathmapping.FieldClient), ent.Asc(downloadpathmapping.FieldPosition)).All(ctx)
}

func ValidatePathMappings(input []PathMapping) (map[downloadpathmapping.Client]pathmap.Map, error) {
	byClient := map[downloadpathmapping.Client][]pathmap.Mapping{}
	for _, item := range input {
		client := item.Client
		if downloadpathmapping.ClientValidator(client) != nil {
			return nil, PathMappingError("Choose torrent or nzbfast for each mapping.")
		}
		byClient[client] = append(byClient[client], pathmap.Mapping{Remote: item.RemotePrefix, Local: item.LocalPrefix})
	}
	clean := map[downloadpathmapping.Client]pathmap.Map{}
	for _, client := range []downloadpathmapping.Client{torrenttransport.PathClientTorrent, torrenttransport.PathClientNZBFast} {
		mapped, err := pathmap.New(byClient[client])
		switch {
		case errors.Is(err, pathmap.ErrTooMany):
			return nil, PathMappingError(fmt.Sprintf("Enter at most %d mappings per client.", pathmap.MaxMappings))
		case errors.Is(err, pathmap.ErrDuplicate):
			return nil, PathMappingError("Each remote prefix and each local prefix may appear only once per client.")
		case err != nil:
			return nil, PathMappingError("Enter absolute paths without '.' or '..' segments. Remote prefixes use '/' separators.")
		}
		clean[client] = mapped
	}
	return clean, nil
}

func SavePathMappings(ctx context.Context, tx *store.Tx, clean map[downloadpathmapping.Client]pathmap.Map) error {

	if _, err := tx.Catalog.DownloadPathMapping.Delete().Exec(ctx); err != nil {
		return err
	}
	for _, client := range []downloadpathmapping.Client{torrenttransport.PathClientTorrent, torrenttransport.PathClientNZBFast} {
		for position, item := range clean[client].Mappings() {
			if err := tx.Catalog.DownloadPathMapping.Create().
				SetID(fmt.Sprintf("%s/%d", client, position)).SetClient(client).SetPosition(position).
				SetRemotePrefix(item.Remote).SetLocalPrefix(item.Local).Exec(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}
