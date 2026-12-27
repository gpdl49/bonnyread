package importpipeline

import (
	"slices"
	"testing"
	"time"
)

func TestDefaultClassesFollowDLD084(t *testing.T) {
	want := map[ReasonClass][]Code{
		ClassContentBlocked: {DangerousFile, ExecutableFile, UserRejectedExtension, NoMediaFiles},
		ClassPermanent:      {NoAudioTrack, WrongMedium, NoSlotAccepts, ExtractCorrupt, ExtractLimitExceeded},
		ClassOverridable:    {SampleIndeterminate, GrabMismatch, FolderMismatch, UnverifiedSceneNumbering},
		ClassTransient:      {FileLocked, MinimumFreeSpace, RootFolderMissing, Unpacking, TitleRequired},
		ClassNeedsUser: {Unparseable, UnknownItem, AmbiguousMatch, SlotAmbiguous, DestinationOccupied, SourceNotAccessible,
			SourceMissing, ProbeFailed, ExtractPasswordRequired, ExtractUnsupported, ProcessingFailed, ProcessingTimeout},
		ClassNotWanted: {AlreadyImported, NotQualityUpgrade, NotRevisionUpgrade, NotCustomFormatUpgrade, ExistingFileCoversMoreItems},
	}
	for class, codes := range want {
		for _, code := range codes {
			if got := DefaultClass(code); got != class {
				t.Errorf("DefaultClass(%s) = %s, want %s", code, got, class)
			}
		}
	}
	// Codes outside the exception table keep the importer's class.
	if got := DefaultClass(ArchiveFile); got != ClassPermanent {
		t.Errorf("ArchiveFile = %s", got)
	}
	if got := DefaultClass(MissingTracks); got != ClassNeedsUser {
		t.Errorf("MissingTracks = %s", got)
	}
	// OPN-109: Unparseable needs the user by default.
	if got := DefaultClass(Unparseable); got != ClassNeedsUser {
		t.Errorf("Unparseable = %s", got)
	}
}

func TestRejectionCodesCarryIMP030Classes(t *testing.T) {
	cases := []struct {
		code   Code
		class  Class
		scope  Scope
		benign bool
	}{
		{FileLocked, Transient, ScopeFile, false},
		{SourceNotAccessible, NeedsUser, ScopeRequest, false},
		{NoMediaFiles, Permanent, ScopeRequest, false},
		{Sample, Permanent, ScopeFile, true},
		{SampleIndeterminate, NeedsUser, ScopeFile, false},
		{TitleRequired, Transient, ScopeUnit, false},
		{NoSlotAccepts, Permanent, ScopePlacement, false},
		{AlreadyImported, Permanent, ScopePlacement, true},
		{NotQualityUpgrade, Permanent, ScopePlacement, false},
		{MinimumFreeSpace, Transient, ScopePlacement, false},
		{DestinationOccupied, NeedsUser, ScopePlacement, false},
	}
	for _, c := range cases {
		r := Reject(c.code, nil)
		if r.Class != c.class || r.Scope != c.scope || r.Benign != c.benign {
			t.Errorf("%s = %+v", c.code, r)
		}
	}
	if r := Reject("NotACode", nil); r.Class != NeedsUser {
		t.Errorf("unknown code = %+v", r)
	}
	if len(Codes()) != len(codes) || !slices.IsSorted(Codes()) {
		t.Error("Codes is not the sorted code table")
	}
}

func TestPolicyRowsOverrideClassAndAction(t *testing.T) {
	p := Policy{Rows: []ReasonPolicy{{Code: Unparseable, Class: ClassPermanent}, {Code: DestinationOccupied, Action: ActionFail}}}
	if p.Class(Unparseable) != ClassPermanent || p.Action(Unparseable) != ActionFail {
		t.Errorf("Unparseable = %s/%s", p.Class(Unparseable), p.Action(Unparseable))
	}
	if p.Class(DestinationOccupied) != ClassNeedsUser || p.Action(DestinationOccupied) != ActionFail {
		t.Errorf("DestinationOccupied = %s/%s", p.Class(DestinationOccupied), p.Action(DestinationOccupied))
	}
	// An importer that cannot honour an override sees needs_user.
	if p.Class(GrabMismatch) != ClassNeedsUser || p.Action(GrabMismatch) != ActionBlock {
		t.Errorf("unhonoured GrabMismatch = %s/%s", p.Class(GrabMismatch), p.Action(GrabMismatch))
	}
	p.Honours = func(c Code) bool { return c == GrabMismatch }
	if p.Class(GrabMismatch) != ClassOverridable || p.Action(GrabMismatch) != ActionAccept {
		t.Errorf("honoured GrabMismatch = %s/%s", p.Class(GrabMismatch), p.Action(GrabMismatch))
	}
	for _, row := range []ReasonPolicy{{Code: "Nope", Class: ClassPermanent}, {Code: Unparseable}, {Code: Unparseable, Action: "explode"}} {
		if row.Valid() {
			t.Errorf("%+v is valid", row)
		}
	}
	if !(ReasonPolicy{Code: Unparseable, Class: ClassContentBlocked}).Valid() {
		t.Error("a class override is invalid")
	}
}

var (
	t1 = Target{TargetID: 1, ItemID: 10, SlotID: "hd"}
	t2 = Target{TargetID: 2, ItemID: 11, SlotID: "hd"}
)

func TestOutcomeStatusFollowsIMP058(t *testing.T) {
	imported := Imported(t1, Transfer{Method: "hardlink"}, 5)
	cases := []struct {
		name    string
		targets []TargetResult
		request []Rejection
		want    Status
	}{
		{"all imported", []TargetResult{imported}, nil, StatusComplete},
		{"benign only", []TargetResult{imported, Rejected(t2, Reject(AlreadyImported, nil))}, nil, StatusComplete},
		{"partial", []TargetResult{imported, Rejected(t2, Reject(DestinationOccupied, nil))}, nil, StatusPartial},
		{"blocked", []TargetResult{Rejected(t1, Reject(NotQualityUpgrade, nil)), Rejected(t2, Reject(UnknownItem, nil))}, nil, StatusBlocked},
		{"failed", []TargetResult{Rejected(t1, Reject(NoSlotAccepts, nil))}, nil, StatusFailed},
		{"request rejection", []TargetResult{{Target: t1, Result: ResultRejected}}, []Rejection{Reject(NoMediaFiles, nil)}, StatusFailed},
		{"transient left over", []TargetResult{Rejected(t1, Reject(MinimumFreeSpace, nil))}, nil, StatusBlocked},
	}
	for _, c := range cases {
		if got := NewOutcome("r", "d", c.targets, c.request...).Status; got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestDecideFollowsDLD086(t *testing.T) {
	honours := Policy{Honours: func(Code) bool { return true }}
	imported := Imported(t1, Transfer{Method: "copy"}, 5)

	// Step 1: an overridable rejection reruns once with the code added.
	o := NewOutcome("r", "d", []TargetResult{Rejected(t1, Reject(GrabMismatch, nil))})
	l := Decide(o, []Code{FolderMismatch}, honours)
	if l.Next != NextRerun || !slices.Equal(l.Overrides, []Code{FolderMismatch, GrabMismatch}) {
		t.Fatalf("overridable = %+v", l)
	}
	// Already overridden and still rejected: the user decides.
	if l := Decide(o, []Code{GrabMismatch}, honours); l.Next != NextBlocked || l.Code != GrabMismatch {
		t.Fatalf("overridden again = %+v", l)
	}

	// Step 2: a content-blocked request fails with blocklist and search.
	o = NewOutcome("r", "d", []TargetResult{{Target: t1, Result: ResultRejected}}, Reject(NoMediaFiles, map[string]string{"samples": "1"}))
	if l := Decide(o, nil, Policy{}); l.Next != NextFail || !l.Blocklist || !l.Search || l.Targets[0].Reason != NoMediaFiles {
		t.Fatalf("content blocked = %+v", l)
	}

	// Step 4: imported, and not_an_upgrade when nothing imported.
	o = NewOutcome("r", "d", []TargetResult{imported, Rejected(t2, Reject(NotQualityUpgrade, nil))})
	l = Decide(o, nil, Policy{})
	if l.Next != NextImported || l.NotAnUpgrade || l.Targets[1].Result != ResultNotWanted || l.Targets[1].Reason != NotQualityUpgrade {
		t.Fatalf("imported with not_wanted = %+v", l)
	}
	o = NewOutcome("r", "d", []TargetResult{Rejected(t1, Reject(AlreadyImported, nil))})
	if l := Decide(o, nil, Policy{}); l.Next != NextImported || !l.NotAnUpgrade {
		t.Fatalf("not an upgrade = %+v", l)
	}

	// Step 5: partial.
	o = NewOutcome("r", "d", []TargetResult{imported, Rejected(t2, Reject(DestinationOccupied, nil))})
	if l := Decide(o, nil, Policy{}); l.Next != NextPartial || l.Class != ClassPartial || l.Code != DestinationOccupied {
		t.Fatalf("partial = %+v", l)
	}

	// Step 6: precedence content_blocked, permanent, needs_user, transient.
	o = NewOutcome("r", "d", []TargetResult{Rejected(t1, Reject(MinimumFreeSpace, nil)), Rejected(t2, Reject(UnknownItem, nil))})
	if l := Decide(o, nil, Policy{}); l.Next != NextBlocked || l.Code != UnknownItem {
		t.Fatalf("needs_user over transient = %+v", l)
	}
	o = NewOutcome("r", "d", []TargetResult{Rejected(t1, Reject(MinimumFreeSpace, nil))})
	if l := Decide(o, nil, Policy{}); l.Next != NextRetry || l.Class != ClassTransient {
		t.Fatalf("transient = %+v", l)
	}
	o = NewOutcome("r", "d", []TargetResult{Rejected(t1, Reject(UnknownItem, nil)), Rejected(t2, Reject(WrongMedium, nil))})
	if l := Decide(o, nil, Policy{}); l.Next != NextFail || l.Code != WrongMedium {
		t.Fatalf("permanent over needs_user = %+v", l)
	}
	// A policy row can turn a block into a failure.
	p := Policy{Rows: []ReasonPolicy{{Code: UnknownItem, Action: ActionFail}}}
	o = NewOutcome("r", "d", []TargetResult{Rejected(t1, Reject(UnknownItem, nil))})
	if l := Decide(o, nil, p); l.Next != NextFail {
		t.Fatalf("policy fail = %+v", l)
	}
}

func TestTransientDelaySchedule(t *testing.T) {
	cases := []struct {
		elapsed time.Duration
		want    time.Duration
	}{
		{0, time.Minute},
		{time.Minute, 5 * time.Minute},
		{6 * time.Minute, 15 * time.Minute},
		{21 * time.Minute, time.Hour},
		{81 * time.Minute, 2 * time.Hour},
		{201 * time.Minute, 4 * time.Hour},
		{441 * time.Minute, 6 * time.Hour},
		{801 * time.Minute, 6 * time.Hour},
		{23 * time.Hour, time.Hour},
	}
	for _, c := range cases {
		got, ok := TransientDelay(c.elapsed)
		if !ok || got != c.want {
			t.Errorf("TransientDelay(%s) = %s, %v; want %s", c.elapsed, got, ok, c.want)
		}
	}
	if _, ok := TransientDelay(TransientBudget); ok {
		t.Error("the budget did not run out at 24 h")
	}
}

// The cases port Sonarr's DetectSampleFixture (IMP-031).
func TestDetectSamplePortsSonarr(t *testing.T) {
	seconds := func(n int) *time.Duration { d := time.Duration(n) * time.Second; return &d }
	cases := []struct {
		name string
		in   SampleInput
		want SampleResult
	}{
		{"season zero special", SampleInput{Path: "30.rock.s00e01.avi", Special: true, Runtime: seconds(60), ExpectedMinutes: 30}, NotSample},
		{"flv", SampleInput{Path: "some.show.s01e01.flv", ExpectedMinutes: 30}, NotSample},
		{"strm", SampleInput{Path: "some.show.s01e01.STRM", ExpectedMinutes: 30}, NotSample},
		{"less than minimum", SampleInput{Path: "a.avi", Runtime: seconds(60), ExpectedMinutes: 30}, IsSample},
		{"greater than minimum", SampleInput{Path: "a.avi", Runtime: seconds(600), ExpectedMinutes: 30}, NotSample},
		{"webisode", SampleInput{Path: "a.avi", Runtime: seconds(299), ExpectedMinutes: 6}, NotSample},
		{"anime short above", SampleInput{Path: "a.avi", Runtime: seconds(60), ExpectedMinutes: 2}, NotSample},
		{"anime short below", SampleInput{Path: "a.avi", Runtime: seconds(10), ExpectedMinutes: 2}, IsSample},
		{"no runtime", SampleInput{Path: "a.avi", ExpectedMinutes: 30}, SampleUnknown},
		{"episode runtime over series", SampleInput{Path: "a.avi", Runtime: seconds(120), ExpectedMinutes: 30}, IsSample},
		{"zero runtime defaults to 45", SampleInput{Path: "a.avi", Runtime: seconds(120), ExpectedMinutes: 0}, IsSample},
		{"zero-length file", SampleInput{Path: "a.avi", Runtime: seconds(0), ExpectedMinutes: 2}, IsSample},
		{"movie", SampleInput{Path: "m.mkv", Runtime: seconds(599), ExpectedMinutes: 120}, IsSample},
	}
	for _, c := range cases {
		if got := DetectSample(c.in); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	r, ok := SampleRejection(IsSample, SampleInput{Runtime: seconds(10), ExpectedMinutes: 30})
	if !ok || r.Code != Sample || !r.Benign || r.Params["runtimeSeconds"] != "10" {
		t.Errorf("sample rejection = %+v", r)
	}
	if r, ok := SampleRejection(SampleUnknown, SampleInput{}); !ok || r.Code != SampleIndeterminate {
		t.Errorf("indeterminate rejection = %+v", r)
	}
	if _, ok := SampleRejection(NotSample, SampleInput{}); ok {
		t.Error("a non-sample was rejected")
	}
}

func TestUpgradeRejectionComparesQualityRevisionScore(t *testing.T) {
	base := FileQuality{Quality: "WEBDL-1080p", QualityRank: 5, RevisionVersion: 1, Score: 10}
	cases := []struct {
		name string
		edit func(*FileQuality)
		want Code
	}{
		{"better quality despite score", func(q *FileQuality) { q.QualityRank, q.Score = 6, -100 }, ""},
		{"worse quality", func(q *FileQuality) { q.QualityRank, q.RevisionVersion = 4, 3 }, NotQualityUpgrade},
		{"proper", func(q *FileQuality) { q.RevisionVersion, q.Score = 2, 0 }, ""},
		{"lower real", func(q *FileQuality) { q.RevisionReal, q.RevisionVersion = -1, 3 }, NotRevisionUpgrade},
		{"better score", func(q *FileQuality) { q.Score = 11 }, ""},
		{"same score", func(*FileQuality) {}, NotCustomFormatUpgrade},
	}
	for _, c := range cases {
		candidate := base
		c.edit(&candidate)
		r, rejected := UpgradeRejection(base, candidate)
		if rejected != (c.want != "") || r.Code != c.want {
			t.Errorf("%s: %+v %v", c.name, r, rejected)
		}
	}
}

func TestDetailCodes(t *testing.T) {
	cases := map[string]Code{
		"MinimumFreeSpace":          MinimumFreeSpace,
		"library_path_conflict":     DestinationOccupied,
		"episode_already_imported":  AlreadyImported,
		"extract_failed":            ExtractCorrupt,
		"extract_password_required": ExtractPasswordRequired,
		"processing_timeout":        ProcessingTimeout,
		"Unparseable":               Unparseable,
	}
	for detail, want := range cases {
		if got, ok := DetailCode(detail); !ok || got != want {
			t.Errorf("DetailCode(%q) = %s, %v", detail, got, ok)
		}
	}
	if _, ok := DetailCode("queued"); ok {
		t.Error("a workflow progress detail mapped to a code")
	}
	p := Policy{}
	for detail, want := range map[string]ReasonClass{
		"MinimumFreeSpace": ClassTransient, "extract_failed": ClassPermanent, "library_path_conflict": ClassNeedsUser,
		"payload_mismatch": ClassNeedsUser, "something_new": ClassNeedsUser,
	} {
		if got := p.DetailClass(detail); got != want {
			t.Errorf("DetailClass(%q) = %s, want %s", detail, got, want)
		}
	}
}

func TestRequestHelpers(t *testing.T) {
	r := Request{Source: SourceDownload, Payload: PayloadClientSeeding, Overrides: []Code{GrabMismatch},
		Grab: &GrabContext{Targets: []Target{t1, t2}}}
	if !r.Overridden(GrabMismatch) || r.Overridden(FolderMismatch) || len(r.Targets()) != 2 || !r.Payload.RetainsSource() {
		t.Errorf("request helpers = %+v", r)
	}
	if (Request{}).Targets() != nil || PayloadClientDone.RetainsSource() {
		t.Error("empty request has targets or client_done retains")
	}
}
