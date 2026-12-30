package model

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type ExternalTarget struct {
	Provider      string
	ID            string
	MediaKind     string
	SeasonNumbers []int
}

// ConfirmTarget applies the result of slow external lookup in the admission
// transaction and fills the local scope before policy and quota checks.
type ConfirmTarget func(context.Context, *store.Tx, *Scope) error

type FulfilmentScope struct {
	Intent   *ent.Intent
	Root     string
	SeriesID int64
}

type AdmissionChoices struct {
	Preset          *RequestPreset
	SearchOnFulfil  *bool
	IncludeSpecials *bool
}

type CheckExternalReference func(context.Context, string, string, string) error

type MetadataCandidate struct{ MetadataId, Title string }

type MetadataSelection struct {
	Detail     string
	Candidates []MetadataCandidate
}

func (*MetadataSelection) Error() string { return "metadata_selection_required" }
