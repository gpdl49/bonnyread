package library

import "github.com/gpdl49/bonnyread/internal/platform/store/model"

// AppliesTo is the scope of an Exclusion (DOM-097).
type AppliesTo string

const (
	AppliesToAutoAdds     AppliesTo = "auto_adds"
	AppliesToUserRequests AppliesTo = "user_requests"
	AppliesToBoth         AppliesTo = "both"
)

// BlocksAuto reports whether an exclusion blocks follows, lists and
// collections. Manual adds are never blocked (DOM-097).
func (a AppliesTo) BlocksAuto() bool { return a == AppliesToAutoAdds || a == AppliesToBoth }

// BlocksRequests reports whether an exclusion blocks user requests.
func (a AppliesTo) BlocksRequests() bool { return a == AppliesToUserRequests || a == AppliesToBoth }

// Retraction is an import list's policy for Titles whose entries left every
// list (DOM-094).
type Retraction string

const (
	RetractionNone              Retraction = "none"
	RetractionLog               Retraction = "log"
	RetractionUnmonitor         Retraction = "unmonitor"
	RetractionRemoveKeepFiles   Retraction = "remove_keep_files"
	RetractionRemoveDeleteFiles Retraction = "remove_delete_files"
)

var retractionSeverity = map[Retraction]int{
	RetractionNone: 0, RetractionLog: 1, RetractionUnmonitor: 2, RetractionRemoveKeepFiles: 3, RetractionRemoveDeleteFiles: 4,
}

// IntentState is what retraction needs to know about one Intent on a Title.
type IntentState struct {
	Origin model.Origin
	Status model.Status
	// ImportListID is set for import_list and watchlist intents whose list
	// still exists.
	ImportListID int64
}

// RetractionFor decides the effect on one Title after a sync withdrew list
// intents on it. policies maps each list whose intent on the Title was
// withdrawn in this sync to its retraction policy.
//
// Nothing happens unless every intent on the Title is withdrawn or declined
// and none has origin manual (DOM-094); a manually added Title is never
// affected. With several lists the least destructive policy wins. File
// deletion is allowed only when every intent on the Title came from the
// lists retracting it now; otherwise it is capped at unmonitor (OPN-040).
func RetractionFor(intents []IntentState, policies map[int64]Retraction) Retraction {
	if len(policies) == 0 {
		return RetractionNone
	}
	onlyRetractingLists := true
	for _, in := range intents {
		if in.Origin == model.OriginManual || in.Status.Active() {
			return RetractionNone
		}
		if _, retracting := policies[in.ImportListID]; in.ImportListID == 0 || !retracting {
			onlyRetractingLists = false
		}
	}
	effect := RetractionRemoveDeleteFiles
	for _, p := range policies {
		if _, ok := retractionSeverity[p]; !ok {
			return RetractionNone
		}
		if retractionSeverity[p] < retractionSeverity[effect] {
			effect = p
		}
	}
	if !onlyRetractingLists && retractionSeverity[effect] > retractionSeverity[RetractionUnmonitor] {
		effect = RetractionUnmonitor
	}
	return effect
}
