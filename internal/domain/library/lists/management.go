package lists

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	libraryrepo "github.com/gpdl49/bonnyread/internal/domain/library/repo"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"

	"github.com/gpdl49/bonnyread/internal/domain/library"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/exclusion"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importlist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type Management struct {
	store    *store.Store
	transact identity.AuditTransaction
}

func NewManagement(db *store.Store, transact identity.AuditTransaction) *Management {
	return &Management{store: db, transact: transact}
}

type IntentFilter struct {
	ImportListId *int64
	Limit        *int
	Status       *intent.Status
}

type OperationError struct {
	Cause          error
	NotFoundDetail string
}

func (err *OperationError) Error() string { return err.Cause.Error() }
func (err *OperationError) Unwrap() error { return err.Cause }

func operationError(err error, detail string) error {
	if err == nil {
		return nil
	}
	return &OperationError{Cause: err, NotFoundDetail: detail}
}

type Problem struct {
	Status int
	Code   string
	Detail string
}

func (err *Problem) Error() string { return err.Code }

func problem(status int, code, detail string) error {
	return &Problem{Status: status, Code: code, Detail: detail}
}

func (service *Management) ListImportLists(ctx context.Context) ([]*ent.ImportList, error) {
	return service.store.Catalog.ImportList.Query().Order(ent.Asc(importlist.FieldName)).All(ctx)
}

func (service *Management) GetImportList(ctx context.Context, id int64) (*ent.ImportList, error) {
	row, err := service.store.Catalog.ImportList.Get(ctx, id)
	return row, operationError(err, "Import list not found.")
}

func (service *Management) CreateImportList(ctx context.Context, in libraryrepo.ImportListInput) (out *ent.ImportList, err error) {
	err = service.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := libraryrepo.CreateImportList(ctx, tx, in)
		if err != nil {
			return operationError(err, "")
		}
		out = row
		return audit.Record(identity.AuditRecord{Action: "import_list.created", Outcome: auditevent.OutcomeOk,
			TargetType: "import_list", TargetID: strconv.FormatInt(row.ID, 10), TargetName: row.Name})
	})
	return out, err
}

func (service *Management) ReplaceImportList(ctx context.Context, id int64, in libraryrepo.ImportListInput) (out *ent.ImportList, err error) {
	err = service.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := libraryrepo.UpdateImportList(ctx, tx, id, in)
		if err != nil {
			return operationError(err, "Import list not found.")
		}
		out = row
		return audit.Record(identity.AuditRecord{Action: "import_list.updated", Outcome: auditevent.OutcomeOk,
			TargetType: "import_list", TargetID: strconv.FormatInt(row.ID, 10), TargetName: row.Name})
	})
	return out, err
}

func (service *Management) DeleteImportList(ctx context.Context, id int64) error {
	return service.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.ImportList.Get(ctx, id)
		if err != nil {
			return operationError(err, "Import list not found.")
		}
		if err := libraryrepo.DeleteImportList(ctx, tx, id, time.Now()); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: "import_list.deleted", Outcome: auditevent.OutcomeOk,
			TargetType: "import_list", TargetID: strconv.FormatInt(id, 10), TargetName: row.Name})
	})
}

func (service *Management) QueueImportListSync(ctx context.Context) (jobID int64, err error) {
	err = service.store.Transact(ctx, func(tx *store.Tx) error {
		res, err := service.store.Queue.InsertTx(ctx, tx.SQL, SyncArgs{Force: true}, nil)
		if err != nil {
			return err
		}
		jobID = res.Job.ID
		return nil
	})
	return jobID, err
}

var listIntentOrigins = []intent.Origin{intent.OriginImportList, intent.OriginWatchlist}

func (service *Management) ListImportListIntents(ctx context.Context, params IntentFilter) ([]*ent.Intent, error) {
	limit := 100
	if params.Limit != nil {
		limit = *params.Limit
	}
	q := service.store.Catalog.Intent.Query().Where(intent.OriginIn(listIntentOrigins...)).
		Order(ent.Desc(intent.FieldCreatedAt), ent.Desc(intent.FieldID)).Limit(limit)
	if params.Status != nil {
		q.Where(intent.StatusEQ(*params.Status))
	}
	if params.ImportListId != nil {
		q.Where(intent.ImportListIDEQ(*params.ImportListId))
	}
	return q.All(ctx)
}

// DecideImportListIntent approves or declines a pending list intent
// (OPN-041). An approved intent is fulfilled by the next sync; an excluded
// target cannot be approved.
func (service *Management) DecideImportListIntent(ctx context.Context, id int64, approve bool, reason, actor string) (out *ent.Intent, err error) {
	err = service.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.Intent.Query().Where(intent.IDEQ(id), intent.OriginIn(listIntentOrigins...)).Only(ctx)
		if err != nil {
			return operationError(err, "Import-list intent not found.")
		}
		to, action := model.StatusDeclined, "import_list.intent_declined"
		if approve {
			to, action, reason = model.StatusApproved, "import_list.intent_approved", ""
			var refs []library.ExternalRef
			if row.ListEntryRef != nil {
				if ref, err := library.ParseExternalRef(*row.ListEntryRef); err == nil {
					refs = append(refs, ref)
				}
			}
			excluded, err := libraryrepo.Excluded(ctx, tx, derefID(row.EntityID), derefID(row.ItemID), refs, library.AppliesToAutoAdds)
			if err != nil {
				return err
			}
			if excluded {
				return problem(http.StatusConflict, "intent_excluded", "An exclusion blocks automatic adds of this target.")
			}
		}
		if err := libraryrepo.TransitionIntent(ctx, tx, id, model.Status(row.Status), to, actor, strings.TrimSpace(reason), time.Now()); err != nil {
			return operationError(err, "")
		}
		if row, err = tx.Catalog.Intent.Get(ctx, id); err != nil {
			return err
		}
		out = row
		return audit.Record(identity.AuditRecord{Action: action, Outcome: auditevent.OutcomeOk, TargetType: "intent", TargetID: strconv.FormatInt(id, 10)})
	})
	return out, err
}

func (service *Management) ListExclusions(ctx context.Context) ([]*ent.Exclusion, error) {
	return service.store.Catalog.Exclusion.Query().Order(ent.Desc(exclusion.FieldCreatedAt), ent.Desc(exclusion.FieldID)).All(ctx)
}

func (service *Management) CreateExclusion(ctx context.Context, input libraryrepo.ExclusionInput) (out *ent.Exclusion, err error) {
	err = service.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := libraryrepo.CreateExclusion(ctx, tx, input)
		if ent.IsNotFound(err) {
			return problem(http.StatusUnprocessableEntity, "exclusion_invalid", "The catalog node does not exist.")
		}
		if err != nil {
			return operationError(err, "")
		}
		out = row
		return audit.Record(identity.AuditRecord{Action: "exclusion.created", Outcome: auditevent.OutcomeOk,
			TargetType: "exclusion", TargetID: strconv.FormatInt(row.ID, 10)})
	})
	return out, err
}

func (service *Management) DeleteExclusion(ctx context.Context, id int64) error {
	return service.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := tx.Catalog.Exclusion.DeleteOneID(id).Exec(ctx); err != nil {
			return operationError(err, "Exclusion not found.")
		}
		return audit.Record(identity.AuditRecord{Action: "exclusion.deleted", Outcome: auditevent.OutcomeOk,
			TargetType: "exclusion", TargetID: strconv.FormatInt(id, 10)})
	})
}

func (service *Management) ListTitlesWithoutIntent(ctx context.Context, visibility func(context.Context) func(context.Context, *ent.Client, *ent.Title) (bool, error)) ([]*ent.Title, error) {
	ids, err := libraryrepo.TitlesWithoutActiveIntent(ctx, service.store)
	if err != nil || len(ids) == 0 {
		return []*ent.Title{}, err
	}
	rows, err := service.store.Catalog.Title.Query().Where(title.IDIn(ids...)).Order(ent.Asc(title.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	visible := visibility(ctx)
	out := make([]*ent.Title, 0, len(rows))
	for _, row := range rows {
		allowed, err := visible(ctx, service.store.Catalog, row)
		if err != nil {
			return nil, err
		}
		if allowed {
			out = append(out, row)
		}
	}
	return out, nil
}

// RemoveLibraryTitle retires the requested files before removing the
// catalogue title and writing any exclusion together.
func (service *Management) RemoveLibraryTitle(ctx context.Context, id int64, opts libraryrepo.RemoveTitleOptions,
	suppress func(string, string), authorize func(context.Context, *ent.Client, *ent.Title) error,
) error {
	if !opts.KeepFiles {
		row, err := service.store.Catalog.Title.Get(ctx, id)
		if err != nil {
			return operationError(err, "Title not found.")
		}
		if err := authorize(ctx, service.store.Catalog, row); err != nil {
			return err
		}
		if err := libraryrepo.CheckTitleImports(ctx, service.store.Catalog, id); err != nil {
			return operationError(err, "Title not found.")
		}
		files, err := service.store.Catalog.CatalogFile.Query().Where(catalogfile.StateEQ(catalogfile.StatePresent),
			catalogfile.HasTitleSlotWith(titleslot.TitleIDEQ(id))).Order(catalogfile.ByID()).IDs(ctx)
		if err != nil {
			return err
		}
		for _, fileID := range files {
			err := importing.DeleteLibraryFile(ctx, service.store, fileID, false, opts.Now, suppress,
				func(ctx context.Context, catalog *ent.Client, file *ent.CatalogFile) error {
					belongs, err := catalog.CatalogFile.Query().Where(catalogfile.IDEQ(file.ID),
						catalogfile.HasTitleSlotWith(titleslot.TitleIDEQ(id))).Exist(ctx)
					if err != nil {
						return err
					}
					if !belongs {
						return importing.ErrMutationRejected
					}
					return authorize(ctx, catalog, row)
				})
			if err != nil {
				return err
			}
		}
		opts.FilesRetired = true
	}
	opts.CancelJobs = func(ctx context.Context, tx *store.Tx, searches []string, movieID *int64, placements []int64) error {
		return workflow.CancelTitleJobs(ctx, service.store, tx, searches, movieID, placements)
	}
	return service.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.Title.Get(ctx, id)
		if err != nil {
			return operationError(err, "Title not found.")
		}
		if err := authorize(ctx, tx.Catalog, row); err != nil {
			return err
		}
		if err := libraryrepo.RemoveTitle(ctx, tx, id, opts); err != nil {
			return operationError(err, "Title not found.")
		}
		return audit.Record(identity.AuditRecord{Action: "library.title_removed", Outcome: auditevent.OutcomeOk,
			TargetType: "title", TargetID: strconv.FormatInt(id, 10), Diff: map[string]any{"exclude": opts.Exclude, "deleteFiles": !opts.KeepFiles}})
	})
}

func derefID(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}
