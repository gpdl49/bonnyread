package downloads

const (
	RetentionKeptFailure    = "kept_private_failure"
	RetentionFailureRemoval = "failure_disposition"

	RetentionKeptOutside = "data_kept_outside_download_root"
	RetentionSeeding     = "seeding_obligation"
	RetentionRemovedData = "removed_with_data"
	RetentionRemoved     = "removed"
	RetentionKeptLinked  = "data_kept_library_hardlink"
)

func RemovalDetail(deleteData bool) string {
	if deleteData {
		return RetentionRemovedData
	}
	return RetentionRemoved
}
