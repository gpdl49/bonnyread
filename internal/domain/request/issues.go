package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/issue"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/issuecomment"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// Issues are user-reported problems with library Titles (DOM-112 to
// DOM-116). Their scope is the Title's media kind and the reporter
// (10-identity-and-access.md, resource issue).

var issueMediaKinds = []title.MediaKind{title.MediaKindTv, title.MediaKindMovie, title.MediaKindMusic,
	title.MediaKindBook, title.MediaKindComic}

func issueTarget(kind title.MediaKind, reporter *string) access.Target {
	t := access.Target{Kind: string(kind)}
	if reporter != nil {
		t.OwnerID = *reporter
	}
	return t
}

func issueMessage(message string) error {
	if n := utf8.RuneCountInString(strings.TrimSpace(message)); n < 1 || n > 4000 || !utf8.ValidString(message) {
		return problem(422, "validation_failed", "Write a message of 1–4000 characters.")
	}
	return nil
}

func parseIssueID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 1 {
		return 0, problem(404, "not_found", "Not found.")
	}
	return id, nil
}

// issueKey checks an optional Idempotency-Key and returns the stored response
// of an earlier call with it.
func issueReceipt(ctx context.Context, tx *store.Tx, user string, key *string, op, id string, body any) (*requestReceipt, json.RawMessage, error) {
	if key == nil {
		return nil, nil, nil
	}
	if err := requestKeyHeader(*key); err != nil {
		return nil, nil, err
	}
	receipt, prior, err := lookupRequestReceipt(ctx, tx, user, *key, op, id, body)
	if err != nil || prior == nil {
		return &receipt, nil, err
	}
	return &receipt, prior.Response, nil
}

// loadIssue reads an issue the principal holds perm on. Out of scope is 404;
// readable without perm is 403.
func loadIssue(ctx context.Context, client *ent.Client, id int64, perm string) (*ent.Issue, error) {
	row, err := client.Issue.Query().Where(issue.IDEQ(id)).WithTitle().Only(ctx)
	if ent.IsNotFound(err) {
		return nil, problem(404, "not_found", "Not found.")
	}
	if err != nil {
		return nil, err
	}
	if err := access.Authorize(requestPrincipal(ctx), perm, new(issueTarget(row.Edges.Title.MediaKind, row.ReportedBy))); err != nil {
		return nil, httpapi.AccessProblem(err)
	}
	return row, nil
}

// issueScope is the predicate of issues the principal may read, so lists and
// their cursors only hold rows in scope (IAM-060).
func issueScope(p access.Principal) predicate.Issue {
	scope := access.ScopeFilter(p, "issue:read")
	var any, own []title.MediaKind
	for _, kind := range issueMediaKinds {
		switch {
		case scope.Contains(access.Target{Kind: string(kind), OwnerID: "\x00another user"}):
			any = append(any, kind)
		case p.UserID != "" && scope.Contains(access.Target{Kind: string(kind), OwnerID: p.UserID}):
			own = append(own, kind)
		}
	}
	ors := []predicate.Issue{issue.IDLT(0)}
	if len(any) > 0 {
		ors = append(ors, issue.HasTitleWith(title.MediaKindIn(any...)))
	}
	if len(own) > 0 {
		ors = append(ors, issue.And(issue.ReportedByEQ(p.UserID), issue.HasTitleWith(title.MediaKindIn(own...))))
	}
	return issue.Or(ors...)
}

func (app *App) CreateIssue(ctx context.Context, params gen.CreateIssueParams, body gen.CreateIssue) (gen.Issue, error) {
	const op = "createIssue"
	p := requestPrincipal(ctx)
	if err := issueMessage(body.Message); err != nil {
		return gen.Issue{}, err
	}
	if !body.Kind.Valid() {
		return gen.Issue{}, problem(422, "validation_failed", "Choose video, audio, subtitles or other.")
	}
	var result gen.Issue
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		titleID, err := parseIssueID(body.TitleId)
		if err != nil {
			return err
		}
		owner, err := tx.Catalog.Title.Get(ctx, titleID)
		if ent.IsNotFound(err) {
			return problem(404, "not_found", "Not found.")
		}
		if err != nil {
			return err
		}
		if err := access.Authorize(p, "issue:create", new(issueTarget(owner.MediaKind, &p.UserID))); err != nil {
			return httpapi.AccessProblem(err)
		}
		receipt, prior, err := issueReceipt(ctx, tx, p.UserID, params.IdempotencyKey, op, "", body)
		if err != nil {
			return err
		}
		if prior != nil {
			return json.Unmarshal(prior, &result)
		}
		create := tx.Catalog.Issue.Create().SetTitleID(owner.ID).SetKind(issue.Kind(body.Kind)).
			SetMessage(body.Message).SetReportedBy(p.UserID).SetCreatedAt(app.clock()).SetUpdatedAt(app.clock())
		if body.EntityId != nil {
			id, err := issueEntityOf(ctx, tx.Catalog, owner, *body.EntityId)
			if err != nil {
				return err
			}
			create.SetEntityID(id)
		}
		if body.ItemId != nil {
			id, err := issueItemOf(ctx, tx.Catalog, owner, *body.ItemId)
			if err != nil {
				return err
			}
			create.SetItemID(id)
		}
		if body.SlotId != nil {
			exists, err := tx.Catalog.TitleSlot.Query().Where(titleslot.TitleIDEQ(owner.ID), titleslot.SlotDefinitionIDEQ(*body.SlotId)).Exist(ctx)
			if err != nil {
				return err
			}
			if !exists {
				return problem(422, "validation_failed", "The slot is not one of this title's slots.")
			}
			create.SetSlotDefinitionID(*body.SlotId)
		}
		row, err := create.Save(ctx)
		if err != nil {
			return err
		}
		if result, err = app.issueView(ctx, tx.Catalog, row.ID); err != nil {
			return err
		}
		if err := publishIssue(ctx, tx, contract.IssueCreated, row, owner, p.UserID, nil); err != nil {
			return err
		}
		if err := audit.Record(identity.AuditRecord{Action: "issue:create", OperationID: op, TargetType: "issue", TargetID: result.Id,
			Outcome: auditevent.OutcomeOk, Diff: map[string]any{"titleId": result.TitleId, "kind": result.Kind}}); err != nil {
			return err
		}
		return saveIssueReceipt(ctx, tx, receipt, http.StatusCreated, result)
	})
	return result, err
}

func saveIssueReceipt(ctx context.Context, tx *store.Tx, receipt *requestReceipt, status int, body any) error {
	if receipt == nil {
		return nil
	}
	snapshot, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return receipt.save(ctx, tx, status, snapshot)
}

func issueEntityOf(ctx context.Context, client *ent.Client, owner *ent.Title, raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	invalid := problem(422, "validation_failed", "The season is not part of this title.")
	if err != nil || owner.EntityID == nil {
		return 0, invalid
	}
	ok, err := client.Entity.Query().Where(entity.IDEQ(id), entity.ParentIDEQ(*owner.EntityID)).Exist(ctx)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, invalid
	}
	return id, nil
}

func issueItemOf(ctx context.Context, client *ent.Client, owner *ent.Title, raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	invalid := problem(422, "validation_failed", "The item is not part of this title.")
	if err != nil {
		return 0, invalid
	}
	var ok bool
	switch {
	case owner.ItemID != nil:
		ok = *owner.ItemID == id
	case owner.EntityID != nil:
		ok, err = client.Item.Query().Where(item.IDEQ(id), item.HasContainerWith(entity.ParentIDEQ(*owner.EntityID))).Exist(ctx)
	}
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, invalid
	}
	return id, nil
}

func (app *App) ListIssues(ctx context.Context, params gen.ListIssuesParams) (gen.IssuePage, error) {
	page := gen.IssuePage{Items: []gen.Issue{}, NextCursor: nullable.NewNullNullable[string]()}
	limit := 50
	if params.Limit != nil && *params.Limit >= 1 && *params.Limit <= 500 {
		limit = int(*params.Limit)
	}
	query := app.store.Catalog.Issue.Query().Where(issueScope(requestPrincipal(ctx))).Order(ent.Desc(issue.FieldID)).Limit(limit + 1)
	// The cursor names the filter it was issued for (API-024–027).
	filter := "issues\x00"
	if params.Status != nil {
		query.Where(issue.StatusEQ(issue.Status(*params.Status)))
		filter += string(*params.Status)
	}
	filter += "\x00"
	if params.TitleId != nil {
		id, err := strconv.ParseInt(*params.TitleId, 10, 64)
		if err != nil {
			return page, problem(422, "validation_failed", "titleId is not a catalog ID.")
		}
		query.Where(issue.TitleIDEQ(id))
		filter += *params.TitleId
	}
	filter += "\x00"
	if params.Cursor != nil && *params.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(*params.Cursor)
		after, found := strings.CutPrefix(string(raw), filter)
		id, perr := strconv.ParseInt(after, 10, 64)
		if err != nil || !found || perr != nil {
			return page, problem(400, "cursor_mismatch", "The cursor does not belong to this issue list.")
		}
		query.Where(issue.IDLT(id))
	}
	ids, err := query.IDs(ctx)
	if err != nil {
		return page, err
	}
	if len(ids) > limit {
		ids = ids[:limit]
		page.NextCursor = nullable.NewNullableWithValue(base64.RawURLEncoding.EncodeToString([]byte(filter + strconv.FormatInt(ids[limit-1], 10))))
	}
	for _, id := range ids {
		view, err := app.issueView(ctx, app.store.Catalog, id)
		if err != nil {
			return page, err
		}
		page.Items = append(page.Items, view)
	}
	return page, nil
}

func (app *App) GetIssue(ctx context.Context, raw string) (gen.Issue, error) {
	id, err := parseIssueID(raw)
	if err != nil {
		return gen.Issue{}, err
	}
	if _, err := loadIssue(ctx, app.store.Catalog, id, "issue:read"); err != nil {
		return gen.Issue{}, err
	}
	return app.issueView(ctx, app.store.Catalog, id)
}

func (app *App) ListIssueComments(ctx context.Context, raw string) (gen.IssueCommentList, error) {
	list := gen.IssueCommentList{Items: []gen.IssueComment{}}
	id, err := parseIssueID(raw)
	if err != nil {
		return list, err
	}
	if _, err := loadIssue(ctx, app.store.Catalog, id, "issue:read"); err != nil {
		return list, err
	}
	rows, err := app.store.Catalog.IssueComment.Query().Where(issuecomment.IssueIDEQ(id)).WithAuthor().
		Order(ent.Asc(issuecomment.FieldCreatedAt), ent.Asc(issuecomment.FieldID)).All(ctx)
	if err != nil {
		return list, err
	}
	for _, row := range rows {
		list.Items = append(list.Items, commentView(row))
	}
	return list, nil
}

func commentView(row *ent.IssueComment) gen.IssueComment {
	view := gen.IssueComment{Id: strconv.FormatInt(row.ID, 10), IssueId: strconv.FormatInt(row.IssueID, 10),
		Message: row.Message, CreatedAt: row.CreatedAt}
	if row.AuthorID != nil {
		view.AuthorId = *row.AuthorID
	}
	if row.Edges.Author != nil {
		view.AuthorName = &row.Edges.Author.Username
	}
	return view
}

func (app *App) CreateIssueComment(ctx context.Context, raw string, params gen.CreateIssueCommentParams, body gen.CreateIssueComment) (gen.IssueComment, error) {
	const op = "createIssueComment"
	p := requestPrincipal(ctx)
	var result gen.IssueComment
	id, err := parseIssueID(raw)
	if err != nil {
		return result, err
	}
	if err := issueMessage(body.Message); err != nil {
		return result, err
	}
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := loadIssue(ctx, tx.Catalog, id, "issue:read")
		if err != nil {
			return err
		}
		receipt, prior, err := issueReceipt(ctx, tx, p.UserID, params.IdempotencyKey, op, raw, body)
		if err != nil {
			return err
		}
		if prior != nil {
			return json.Unmarshal(prior, &result)
		}
		comment, err := tx.Catalog.IssueComment.Create().SetIssueID(id).SetAuthorID(p.UserID).SetMessage(body.Message).
			SetCreatedAt(app.clock()).Save(ctx)
		if err != nil {
			return err
		}
		if err := tx.Catalog.Issue.UpdateOneID(id).SetUpdatedAt(app.clock()).Exec(ctx); err != nil {
			return err
		}
		comment, err = tx.Catalog.IssueComment.Query().Where(issuecomment.IDEQ(comment.ID)).WithAuthor().Only(ctx)
		if err != nil {
			return err
		}
		result = commentView(comment)
		if err := publishIssue(ctx, tx, contract.IssueCommented, row, row.Edges.Title, p.UserID, &result.Id); err != nil {
			return err
		}
		if err := audit.Record(identity.AuditRecord{Action: "issue:comment", OperationID: op, TargetType: "issue", TargetID: raw,
			Outcome: auditevent.OutcomeOk, Diff: map[string]any{"commentId": result.Id}}); err != nil {
			return err
		}
		return saveIssueReceipt(ctx, tx, receipt, http.StatusCreated, result)
	})
	return result, err
}

// SetIssueStatus resolves or reopens an issue (DOM-113).
func (app *App) SetIssueStatus(ctx context.Context, raw string, key *string, resolve bool) (gen.Issue, error) {
	op, to, event := "reopenIssue", issue.StatusOpen, contract.IssueReopened
	if resolve {
		op, to, event = "resolveIssue", issue.StatusResolved, contract.IssueResolved
	}
	p := requestPrincipal(ctx)
	var result gen.Issue
	id, err := parseIssueID(raw)
	if err != nil {
		return result, err
	}
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := loadIssue(ctx, tx.Catalog, id, "issue:update")
		if err != nil {
			return err
		}
		receipt, prior, err := issueReceipt(ctx, tx, p.UserID, key, op, raw, nil)
		if err != nil {
			return err
		}
		if prior != nil {
			return json.Unmarshal(prior, &result)
		}
		if row.Status == to {
			return problem(409, "conflict", "The issue is already "+string(to)+".")
		}
		update := tx.Catalog.Issue.UpdateOneID(id).SetStatus(to).SetUpdatedAt(app.clock())
		if resolve {
			update.SetResolvedBy(p.UserID).SetResolvedAt(app.clock())
		} else {
			update.ClearResolvedBy().ClearResolvedAt()
		}
		saved, err := update.Save(ctx)
		if err != nil {
			return err
		}
		if result, err = app.issueView(ctx, tx.Catalog, id); err != nil {
			return err
		}
		if err := publishIssue(ctx, tx, event, saved, row.Edges.Title, p.UserID, nil); err != nil {
			return err
		}
		if err := audit.Record(identity.AuditRecord{Action: "issue:update", OperationID: op, TargetType: "issue", TargetID: raw,
			Outcome: auditevent.OutcomeOk, Diff: map[string]any{"from": row.Status, "to": to}}); err != nil {
			return err
		}
		return saveIssueReceipt(ctx, tx, receipt, http.StatusOK, result)
	})
	return result, err
}

func (app *App) issueView(ctx context.Context, client *ent.Client, id int64) (gen.Issue, error) {
	row, err := client.Issue.Query().Where(issue.IDEQ(id)).WithTitle(func(q *ent.TitleQuery) { q.WithEntity().WithItem() }).
		WithReporter().WithEntity().Only(ctx)
	if err != nil {
		return gen.Issue{}, err
	}
	owner := row.Edges.Title
	view := gen.Issue{Id: strconv.FormatInt(row.ID, 10), TitleId: strconv.FormatInt(owner.ID, 10), MediaKind: gen.IssueMediaKind(owner.MediaKind),
		Kind: gen.IssueKind(row.Kind), Message: row.Message, Status: gen.IssueStatus(row.Status), SlotId: row.SlotDefinitionID,
		ResolvedBy: row.ResolvedBy, ResolvedAt: row.ResolvedAt, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
	switch {
	case owner.Edges.Entity != nil:
		view.TitleName = owner.Edges.Entity.Title
	case owner.Edges.Item != nil:
		view.TitleName = owner.Edges.Item.Title
	}
	if row.ReportedBy != nil {
		view.ReportedBy = *row.ReportedBy
	}
	if row.Edges.Reporter != nil {
		view.ReporterName = &row.Edges.Reporter.Username
	}
	if row.EntityID != nil {
		view.EntityId = new(strconv.FormatInt(*row.EntityID, 10))
		if row.Edges.Entity != nil {
			view.SeasonNumber = row.Edges.Entity.Number
		}
	}
	if row.ItemID != nil {
		view.ItemId = new(strconv.FormatInt(*row.ItemID, 10))
		if info, err := client.EpisodeInfo.Get(ctx, *row.ItemID); err == nil {
			view.SeasonNumber, view.EpisodeNumber = &info.SeasonNumber, &info.EpisodeNumber
		} else if !ent.IsNotFound(err) {
			return gen.Issue{}, err
		}
	}
	n, err := client.IssueComment.Query().Where(issuecomment.IssueIDEQ(row.ID)).Count(ctx)
	view.CommentCount = n
	return view, err
}

// publishIssue publishes an issue event in tx (DOM-115). The payload holds
// ids, kind and status, never message text.
func publishIssue(ctx context.Context, tx *store.Tx, kind string, row *ent.Issue, owner *ent.Title, actor string, commentID *string) error {
	id := strconv.FormatInt(row.ID, 10)
	data, err := json.Marshal(gen.NotificationIssueData{IssueId: id, TitleId: strconv.FormatInt(owner.ID, 10),
		Kind: gen.IssueKind(row.Kind), Status: gen.IssueStatus(row.Status), CommentId: commentID})
	if err != nil {
		return err
	}
	source := contract.Source{Actor: contract.Actor{Type: "user", ID: actor}, Subject: contract.Subject{Kind: "issue", ID: id},
		Data: data}
	if row.ReportedBy != nil {
		source.OwnerID = *row.ReportedBy
	}
	if row.SlotDefinitionID != nil {
		source.Subject.Slot = *row.SlotDefinitionID
	}
	return tx.Publish(ctx, "notifications", kind, source)
}

// issueAudience lets a connection's owner receive an issue event while they
// may read the issue. It is checked again at delivery.
func issueAudience(ctx context.Context, catalog *ent.Client, principal access.Principal, subject string) (bool, error) {
	id, err := strconv.ParseInt(subject, 10, 64)
	if err != nil {
		return false, err
	}
	row, err := catalog.Issue.Query().Where(issue.IDEQ(id)).WithTitle().Only(ctx)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return access.Authorize(principal, "issue:read", new(issueTarget(row.Edges.Title.MediaKind, row.ReportedBy))) == nil, nil
}
