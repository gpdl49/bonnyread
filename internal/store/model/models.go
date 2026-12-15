// Package model contains values stored in the first-live catalog.
package model

type ReleaseProtocol string

const (
	ProtocolUsenet  ReleaseProtocol = "usenet"
	ProtocolTorrent ReleaseProtocol = "torrent"
)

type Release struct {
	Protocol ReleaseProtocol `json:"protocol,omitempty"`
	ID       string          `json:"id"`
	Title    string          `json:"title"`
	NZBURL   string          `json:"nzbUrl"`
	Accepted bool            `json:"accepted"`
	Reasons  []string        `json:"reasons"`
}

// NamingTemplates holds a movie naming scheme's templates (IMP-064).
type NamingTemplates struct {
	ContainerFolder string `json:"containerFolder"`
	File            string `json:"file"`
}

// NamingOptions holds a naming scheme's options (IMP-062, IMP-067).
type NamingOptions struct {
	Rename      bool   `json:"rename"`
	ColonMode   string `json:"colonMode"`
	ColonCustom string `json:"colonCustom,omitempty"`
	IllegalMode string `json:"illegalMode"`
}

// NamingPresetSource records where an imported scheme came from. It never
// carries credentials.
type NamingPresetSource struct {
	Source     string `json:"source"`
	PreviewID  string `json:"previewId,omitempty"`
	OriginHost string `json:"originHost,omitempty"`
	AppVersion string `json:"appVersion,omitempty"`
	CapturedAt string `json:"capturedAt,omitempty"`
}
