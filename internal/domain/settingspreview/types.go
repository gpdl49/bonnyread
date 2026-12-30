package settingspreview

type Source string

const (
	Radarr Source = "radarr"
	Sonarr Source = "sonarr"
)

type FieldStatus string

const (
	Manual      FieldStatus = "manual"
	Mapped      FieldStatus = "mapped"
	Unsupported FieldStatus = "unsupported"
)

type Issue struct {
	Code     string `json:"code"`
	Endpoint string `json:"endpoint"`
}

type Field struct {
	Endpoint           string      `json:"endpoint"`
	Field              string      `json:"field"`
	RequiresCredential *bool       `json:"requiresCredential,omitempty"`
	Status             FieldStatus `json:"status"`
	Target             *string     `json:"target,omitempty"`
	Value              *string     `json:"value,omitempty"`
}

type Preview struct {
	Fields  []Field `json:"fields"`
	Issues  []Issue `json:"issues"`
	Source  Source  `json:"source"`
	Version string  `json:"version"`
}

type Sources map[Source]*Client
