package app

import (
	"context"
	"encoding/json"
	"net/url"
	"path/filepath"
	"strconv"

	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/metrics"
	"github.com/gpdl49/bonnyread/internal/notify"
	"github.com/gpdl49/bonnyread/internal/notify/contract"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfile"
)

func (app *App) setupNotifications(config Config, newService func(*store.Store, notify.Options) *notify.Service) {
	publicURL := config.PublicOrigin
	if publicURL == "" {
		publicURL = "http://127.0.0.1:7979"
	}
	if config.MountPath != "" {
		if origin, err := url.Parse(publicURL); err == nil {
			publicURL = origin.JoinPath(config.MountPath).String()
		}
	}
	node := config.NodeID
	if node == "" {
		node = app.server.InstanceID
	}
	app.notifications = newService(app.store, notify.Options{
		Instance: contract.Instance{Name: "Bonnyread", URL: publicURL},
		NodeID:   node, AllowScripts: !config.DisableScripts,
		Scrub: metrics.Secrets.String, CanReceive: app.notificationAudience,
		OnDiscard: map[string]func(context.Context, *store.Tx, *rivertype.JobRow) error{requestFulfilArgs{}.Kind(): app.notifyDiscardedFulfilment},
	})
}

func (app *App) notificationAudience(ctx context.Context, catalog *ent.Client, owner string, kind contract.EventType, source contract.Source) (bool, error) {
	u, err := catalog.User.Get(ctx, owner)
	if ent.IsNotFound(err) || (err == nil && u.Disabled) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	rows, err := loadAssignments(ctx, catalog, owner)
	if err != nil {
		return false, err
	}
	assignments, grants := scopedAssignments(u, rows)
	principal := httpapi.Principal{UserID: owner, Assignments: assignments, Grants: grants}
	if kind.Admin {
		return principal.Can(kind.Permission) && principal.Can("notification:manage"), nil
	}
	if source.Subject.Kind == httpapi.KindTV {
		return tvNotificationAudience(ctx, catalog, principal, kind, source)
	}
	if source.Subject.Kind == profileDatabaseSubject {
		// Profile permissions are not scoped to libraries or owners.
		return principal.Can(kind.Permission), nil
	}
	if source.Subject.Kind == "request" {
		return app.requestAudience(ctx, catalog, principal, kind.ID, source.Subject.ID)
	}
	if source.Subject.Kind == "issue" {
		return issueAudience(ctx, catalog, principal, source.Subject.ID)
	}
	if source.Subject.Kind != "movie" {
		return false, nil
	}
	id, err := strconv.ParseInt(source.Subject.ID, 10, 64)
	if err != nil {
		return false, err
	}
	movie, err := store.MovieByID(ctx, catalog, id)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	target, err := movieTarget(ctx, catalog, movie)
	if err != nil {
		return false, err
	}
	target.OwnerID = source.OwnerID
	return httpapi.Authorize(principal, kind.Permission, &target) == nil, nil
}

func notifyDownload(ctx context.Context, tx *store.Tx, kind string, row *ent.Download, owner, reason string, file *ent.CatalogFile) error {
	movieID, err := store.DownloadItemID(ctx, tx.Catalog, row.ID)
	if err != nil {
		return err
	}
	item := strconv.FormatInt(movieID, 10)
	data := map[string]any{
		"downloadId": row.ID, "releaseTitle": row.ReleaseTitle,
		"targets": []map[string]string{{"itemId": item, "slot": Slot}},
	}
	severity := ""
	if reason != "" {
		data["reason"] = reason
		severity = "error"
	}
	if kind == contract.ManualInteraction {
		severity = "warning"
		// This slice surfaces the reason but has no manual resolution action.
		data["actions"] = []string{}
	}
	if file != nil {
		data["file"] = map[string]any{"id": strconv.FormatInt(file.ID, 10), "rootId": file.RootFolderID, "path": filepath.ToSlash(file.Path), "sizeBytes": file.SizeBytes}
		data["source"], data["sourcePath"], data["transferMethod"] = "download", filepath.ToSlash(row.SourcePath), transferMethod(file)
		if file.TransferSourceKey != nil {
			data["inode"] = *file.TransferSourceKey
		}
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	actor := contract.Actor{Type: "system", ID: "download"}
	if owner != "" {
		actor = contract.Actor{Type: "user", ID: owner}
	}
	return tx.Publish(ctx, "notifications", kind, contract.Source{
		Actor: actor, Subject: contract.Subject{Kind: "movie", ID: item, Slot: Slot},
		OwnerID: owner, Severity: severity, Data: payload,
	})
}

func notifyObservation(ctx context.Context, tx *store.Tx, row *ent.Download, owner, phase, detail string) error {
	if string(row.Phase) == phase {
		// A blackhole download past max_age keeps its phase; the first
		// observation of the condition notifies once (DLD-057 notify).
		if detail == "max_age" && row.Detail != detail {
			return notifyDownload(ctx, tx, contract.ManualInteraction, row, owner, detail, nil)
		}
		return nil
	}
	switch phase {
	case "failed":
		return notifyDownload(ctx, tx, contract.DownloadFailed, row, owner, detail, nil)
	case "import_blocked":
		return notifyDownload(ctx, tx, contract.ManualInteraction, row, owner, detail, nil)
	default:
		return nil
	}
}

func notifyImport(ctx context.Context, tx *store.Tx, row *ent.Download, owner, rootID string) error {
	file, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(rootID), catalogfile.PathEQ(row.LibraryPath)).Only(ctx)
	if err != nil {
		return err
	}
	if err := notifyDownload(ctx, tx, contract.FileImported, row, owner, "", file); err != nil {
		return err
	}
	return notifyDownload(ctx, tx, contract.DownloadImported, row, owner, "", nil)
}
