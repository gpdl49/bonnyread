package libraryadoption

type TVAdoptionInput struct {
	Folder     string
	MetadataID string
	RootID     string
}

type TVAdoptionProposal struct {
	ExternalIDs *[]string
	Folder      string
	Issues      *[]string
	Match       string
	MetadataID  *string
	RootID      string
	SeriesID    *string
	Title       string
	VideoFiles  int
	Year        *int
}

type TVAdoptionProposals struct{ Proposals []TVAdoptionProposal }

type TVAdoptedFile struct {
	Episodes    string
	MediaFileID *string
	Path        string
	Reason      *string
}

type TVAdoptionResult struct {
	Adopted     []TVAdoptedFile
	ExtrasAdded int
	Folder      string
	RootID      string
	SeriesID    string
	Unmatched   []TVAdoptedFile
}
