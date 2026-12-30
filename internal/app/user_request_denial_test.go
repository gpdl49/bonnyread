package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"strconv"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/roleassignment"
)

// Every permission denial leaves exactly one audit entry and nothing else.
// Not-found and unauthenticated answers are not denials.
func TestStagedRequestDenials(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		f := newTVImportFixture(t, config)
		app, c := f.app, f.app.store.Catalog
		for _, id := range []string{"alice", "bob"} {
			c.User.Create().SetID(id).SetKind("human").SetUsername(id).SetUsernameFolded(id).SetRole("member").SaveX(ctx)
		}
		c.SlotDefinition.Create().SetID("tv-uhd").SetName("UHD").SetMediaKind("tv").SetQualityFamily("video").SetScoreDomain("tv").SetDiscriminator("UHD").SaveX(ctx)
		pending := c.Intent.Create().SetOrigin(intent.OriginUserRequest).SetRequestedBy("bob").SetEntityID(f.info.SeasonID).SetTargetKey(model.EntityTargetKey(f.info.SeasonID)).SetSlotDefinitionID(tv.MonitoringSlotID).
			SetIncludeSpecials(false).SetQuotaUnits(1).SetStatus("pending").SaveX(ctx)
		id, tag := strconv.FormatInt(pending.ID, 10), requestapi.RequestTag(c.Intent.GetX(ctx, pending.ID), nil)

		as := func(role roleassignment.Role, limit ...string) access.Principal {
			p := draftRequestPrincipal(&ent.RoleAssignment{Role: role})
			p.CredentialKind, p.CredentialID = access.CredentialSession, "test"
			if limit != nil {
				p.CredentialKind, p.Cap = access.CredentialAPIKey, limit
			}
			return p
		}
		create := func(slot string, bypass bool) func(access.Principal) error {
			return func(p access.Principal) error {
				no, all := false, gen.RequestPresetAll
				body := gen.CreateUserRequest{SlotId: slot, Preset: &all, SearchOnFulfil: &no, BypassQuota: &bypass}
				if err := body.Target.FromRequestEntityTarget(gen.RequestEntityTarget{EntityId: strconv.FormatInt(f.info.SeasonID, 10)}); err != nil {
					t.Fatal(err)
				}
				// An empty key stops an authorized submission before any effect.
				return errorOf(app.CreateUserRequest(httpapi.WithPrincipal(ctx, p), gen.CreateUserRequestParams{}, body))
			}
		}
		approve := func(p access.Principal) error {
			return errorOf(app.ApproveUserRequest(httpapi.WithPrincipal(ctx, p), id, gen.ApproveUserRequestParams{IfMatch: tag}, nil))
		}
		decline := func(p access.Principal) error {
			return errorOf(app.DeclineUserRequest(httpapi.WithPrincipal(ctx, p), id, gen.DeclineUserRequestParams{IfMatch: tag}, nil))
		}
		withdraw := func(p access.Principal) error {
			return errorOf(app.WithdrawUserRequest(httpapi.WithPrincipal(ctx, p), id, gen.WithdrawUserRequestParams{IfMatch: tag}))
		}
		get := func(p access.Principal) error {
			return errorOf(app.GetUserRequest(httpapi.WithPrincipal(ctx, p), id, gen.GetUserRequestParams{}))
		}
		list := func(p access.Principal) error {
			_, err := app.ListUserRequests(httpapi.WithPrincipal(ctx, p), gen.ListUserRequestsParams{})
			return err
		}
		unenrolled := as("owner")
		unenrolled.TOTPEnrolmentRequired = true
		const passed = "validation_failed" // Authorized, then stopped by the missing key.
		for _, tc := range []struct {
			name                 string
			p                    access.Principal
			call                 func(access.Principal) error
			code, op, permission string
		}{
			{"viewer creates", as("viewer"), create(tv.MonitoringSlotID, false), "forbidden", "createUserRequest", "request:create"},
			{"requester uses another slot", as("requester"), create("tv-uhd", false), "slot_not_requestable", "createUserRequest", "request:create"},
			{"member uses another slot", as("member"), create("tv-uhd", false), "slot_not_requestable", "createUserRequest", "request:create"},
			{"requester bypasses", as("requester"), create(tv.MonitoringSlotID, true), "forbidden", "createUserRequest", "request:approve"},
			{"member approves", as("member"), approve, "forbidden", "approveUserRequest", "request:approve"},
			{"member declines", as("member"), decline, "forbidden", "declineUserRequest", "request:approve"},
			{"member withdraws another's", as("member"), withdraw, "forbidden", "withdrawUserRequest", "request:update"},
			{"service reads", as("service"), get, "forbidden", "getUserRequest", "request:read"},
			{"service lists", as("service"), list, "forbidden", "listUserRequests", "request:read"},

			// A credential mask narrows the role and never widens it.
			{"owner masked to create", as("owner", "request:create"), create(tv.MonitoringSlotID, false), passed, "", ""},
			{"owner masked to create and read bypasses", as("owner", "request:create", "request:read"), create(tv.MonitoringSlotID, true), "forbidden", "createUserRequest", "request:approve"},
			// Without request:read the target is not visible, so the answer is 404.
			{"owner masked to create bypasses", as("owner", "request:create"), create(tv.MonitoringSlotID, true), "not_found", "", ""},
			{"owner masked to create and approve", as("owner", "request:create", "request:approve"), create(tv.MonitoringSlotID, true), passed, "", ""},
			{"owner masked to all request actions", as("owner", "request:*"), create(tv.MonitoringSlotID, true), passed, "", ""},
			{"owner masked to everything", as("owner", "*"), approve, passed, "", ""},
			{"owner masked to a facet", as("owner", "request:approve:other"), approve, "forbidden", "approveUserRequest", "request:approve"},
			{"owner masked to another resource", as("owner", "library:*"), list, "forbidden", "listUserRequests", "request:read"},
			{"owner masked to nothing", as("owner", []string{}...), list, "forbidden", "listUserRequests", "request:read"},
			{"requester with a full mask", as("requester", "*"), approve, "forbidden", "approveUserRequest", "request:approve"},

			{"signed out", access.Principal{}, list, "unauthenticated", "", ""},
			{"not enrolled", unenrolled, list, "totp_enrolment_required", "", ""},
			{"requester reads another's", as("requester"), get, "not_found", "", ""},
		} {
			before := c.AuditEvent.Query().CountX(ctx)
			if got := requestProblemCode(t, tc.call(tc.p)); got != tc.code {
				t.Fatalf("%s: %q, want %q", tc.name, got, tc.code)
			}
			rows := c.AuditEvent.Query().Order(auditevent.ByID()).Offset(before).AllX(ctx)
			if tc.op == "" {
				if len(rows) != 0 {
					t.Fatalf("%s: unexpected audit %+v", tc.name, rows)
				}
				continue
			}
			if len(rows) != 1 || rows[0].Outcome != auditevent.OutcomeDenied || rows[0].OperationID != tc.op || rows[0].Action != tc.permission || rows[0].ActorUserID != "alice" {
				t.Fatalf("%s: audit %+v", tc.name, rows)
			}
		}
		if row := c.Intent.Query().Where(intent.OriginEQ(intent.OriginUserRequest)).OnlyX(ctx); row.Status != "pending" || requestapi.RequestTag(row, nil) != tag || c.Operation.Query().CountX(ctx) != 0 {
			t.Fatalf("denials changed requests: %+v", row)
		}
	})
}
