package importpipeline

import "strings"

// Workflow details are the download `detail` values the movie and TV import
// workers write when an import stops. They stay stable because the API and
// the web client show them; each one stands for exactly one rejection code,
// so the lifecycle classifies a stopped import by its code rather than by
// parsing text (DLD-084).
var detailCodes = map[string]Code{
	"MinimumFreeSpace":          MinimumFreeSpace,
	"library_path_conflict":     DestinationOccupied,
	"library_path_unusable":     DestinationInvalid,
	"library_root_unavailable":  RootFolderMissing,
	"unsafe_or_missing_payload": UnmatchedFiles,
	"payload_mismatch":          GrabMismatch,
	"payload_missing":           SourceMissing,
	"payload_changed":           SourceMissing,
	"episode_unavailable":       UnknownItem,
	"episode_already_imported":  AlreadyImported,
	"import_retries_exhausted":  TransientExhausted,
	"extract_failed":            ExtractCorrupt,
	"probe_tool_missing":        ProbeFailed,
	"sample_only":               NoMediaFiles,
}

// DetailCode returns the rejection code a workflow detail stands for. A
// detail that is itself a code (for example an extraction or processing
// code written by the download lifecycle) maps to that code. Unknown
// details return false.
func DetailCode(detail string) (Code, bool) {
	if code, ok := detailCodes[detail]; ok {
		return code, true
	}
	if Known(Code(detail)) {
		return Code(detail), true
	}
	// Extraction details may carry a suffix; the prefix names the class.
	if strings.HasPrefix(detail, "extract") {
		return ExtractCorrupt, true
	}
	return "", false
}

// DetailClass returns the reason class of an import_blocked detail under
// the policy. An unknown detail needs the user.
func (p Policy) DetailClass(detail string) ReasonClass {
	code, ok := DetailCode(detail)
	if !ok {
		return ClassNeedsUser
	}
	return p.Class(code)
}
