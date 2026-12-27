package importpipeline

// Status is the outcome status of one import request (IMP-058).
type Status string

const (
	StatusComplete Status = "complete"
	StatusPartial  Status = "partial"
	StatusBlocked  Status = "blocked"
	StatusFailed   Status = "failed"
)

// Result is what became of one target (IMP-002).
type Result string

const (
	ResultImported  Result = "imported"
	ResultNotWanted Result = "not_wanted"
	ResultRejected  Result = "rejected"
	ResultSkipped   Result = "skipped"
)

// Transfer is the method one placement used and where it came from
// (IMP-055).
type Transfer struct {
	Method    string `json:"method"`
	SourceKey string `json:"sourceKey,omitempty"`
}

// TargetResult is one target's result (IMP-002).
type TargetResult struct {
	Target       Target      `json:"target"`
	Result       Result      `json:"result"`
	MediaFileIDs []int64     `json:"mediaFileIds,omitempty"`
	Transfers    []Transfer  `json:"transfers,omitempty"`
	Rejections   []Rejection `json:"rejections,omitempty"`
}

// FileRejection is a rejection of one discovered file.
type FileRejection struct {
	Path      string    `json:"path"`
	Rejection Rejection `json:"rejection"`
}

// Outcome is the ImportOutcome (IMP-002, IMP-057). Request-scope rejections
// (NoMediaFiles, extraction) are in Rejections.
type Outcome struct {
	RequestID  string          `json:"requestId,omitempty"`
	DownloadID string          `json:"downloadId,omitempty"`
	Status     Status          `json:"status"`
	Targets    []TargetResult  `json:"targets"`
	Files      []FileRejection `json:"files,omitempty"`
	Rejections []Rejection     `json:"rejections,omitempty"`
}

// Imported returns a target's imported result.
func Imported(target Target, transfer Transfer, fileIDs ...int64) TargetResult {
	return TargetResult{Target: target, Result: ResultImported, MediaFileIDs: fileIDs, Transfers: []Transfer{transfer}}
}

// Rejected returns a target's rejected result. The reason policy decides
// whether the download treats it as not_wanted (DLD-084).
func Rejected(target Target, rejections ...Rejection) TargetResult {
	return TargetResult{Target: target, Result: ResultRejected, Rejections: rejections}
}

// NewOutcome builds an outcome with its status computed (IMP-058).
func NewOutcome(requestID, downloadID string, targets []TargetResult, request ...Rejection) Outcome {
	o := Outcome{RequestID: requestID, DownloadID: downloadID, Targets: targets, Rejections: request}
	o.Status = OutcomeStatus(o)
	return o
}

// OutcomeStatus computes the status (IMP-058):
//   - complete: every target imported, skipped, or rejected only for benign
//     reasons;
//   - partial: some targets imported and others rejected;
//   - blocked: nothing imported and a needs-user rejection exists (a
//     transient rejection still standing when the outcome is reported has
//     used its retry budget and needs the user too);
//   - failed: nothing imported and only permanent rejections.
//
// A request-scope rejection rejects every target.
func OutcomeStatus(o Outcome) Status {
	imported, rejected, needsUser := false, false, false
	note := func(rs []Rejection) {
		for _, r := range rs {
			if r.Benign {
				continue
			}
			rejected = true
			if r.Class != Permanent {
				needsUser = true
			}
		}
	}
	note(o.Rejections)
	for _, t := range o.Targets {
		switch t.Result {
		case ResultImported:
			imported = true
		case ResultRejected, ResultNotWanted:
			note(t.Rejections)
		}
	}
	switch {
	case !rejected:
		return StatusComplete
	case imported:
		return StatusPartial
	case needsUser:
		return StatusBlocked
	default:
		return StatusFailed
	}
}
