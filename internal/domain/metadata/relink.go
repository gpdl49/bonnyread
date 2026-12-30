package metadata

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
)

var (
	ErrInvalidRelink = errors.New("choose two different positive provider IDs")
	ErrRelinkSource  = errors.New("the source title is not eligible for re-linking")
	ErrRelinkTarget  = errors.New("the replacement title could not be confirmed")
	ErrRelinkPreview = errors.New("the re-link preview changed")
)

type EpisodePair struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type RelinkEpisode struct {
	EpisodePair
	Season  int    `json:"season"`
	Number  int    `json:"number"`
	Title   string `json:"title"`
	Verdict string `json:"verdict"`
}

type RelinkRequest struct {
	Kind      string
	From      string
	To        string
	Preview   string
	Confirmed []EpisodePair
}

type RelinkImpact struct {
	From      string          `json:"from"`
	To        string          `json:"to"`
	FromTitle string          `json:"fromTitle"`
	ToTitle   string          `json:"toTitle"`
	Fold      bool            `json:"fold"`
	Blocked   bool            `json:"blocked"`
	Applied   bool            `json:"applied"`
	Preview   string          `json:"preview"`
	Episodes  []RelinkEpisode `json:"episodes"`
}

func (request RelinkRequest) Validate() error {
	valid := func(value string) bool {
		id, err := strconv.ParseInt(value, 10, 64)
		return err == nil && id > 0 && strconv.FormatInt(id, 10) == value
	}
	if request.From == request.To || !valid(request.From) || !valid(request.To) ||
		len(request.Confirmed) > 0 && (request.Kind != "tv" || request.Preview == "") {
		return ErrInvalidRelink
	}
	return nil
}

// Seal represents the preview the administrator actually saw. The write
// transaction separately checks the local snapshot used to build it.
func (impact *RelinkImpact) Seal() {
	payload, _ := json.Marshal(impact)
	hash := sha256.Sum256(payload)
	impact.Preview = hex.EncodeToString(hash[:])
}
