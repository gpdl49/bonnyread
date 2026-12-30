package profiles

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformat"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettingspreset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingpreset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualitysizepreset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
)

func (app *Service) ListQualityProfiles(ctx context.Context, kind qualityprofile.MediaKind) ([]*ent.QualityProfile, error) {
	return app.store.Catalog.QualityProfile.Query().Where(qualityprofile.MediaKindEQ(kind)).
		Order(ent.Asc(qualityprofile.FieldName)).All(ctx)
}

func (app *Service) ListCustomFormats(ctx context.Context) ([]*ent.CustomFormat, error) {
	return app.store.Catalog.CustomFormat.Query().Order(ent.Asc(customformat.FieldName)).All(ctx)
}

func (app *Service) ListSlotProfiles(ctx context.Context) ([]*ent.SlotProfile, error) {
	return app.store.Catalog.SlotProfile.Query().Where(slotprofile.MediaKindEQ(slotprofile.MediaKindMovie)).
		WithQualityProfile().Order(ent.Asc(slotprofile.FieldSlot)).All(ctx)
}

func (app *Service) ListDelayProfiles(ctx context.Context) ([]*ent.DelayProfile, error) {
	return app.store.Catalog.DelayProfile.Query().Order(ent.Asc(delayprofile.FieldName)).All(ctx)
}

func (app *Service) ListDelaySlots(ctx context.Context) ([]*ent.DelaySlot, error) {
	return app.store.Catalog.DelaySlot.Query().Where(delayslot.MediaKindEQ(delayslot.MediaKindMovie)).
		WithDelayProfile().Order(ent.Asc(delayslot.FieldSlot)).All(ctx)
}

func (app *Service) ListMediaSettings(ctx context.Context) ([]*ent.MediaSettings, error) {
	return app.store.Catalog.MediaSettings.Query().All(ctx)
}

func (app *Service) ListTVSlotProfiles(ctx context.Context) ([]*ent.SlotDefinition, map[string]*ent.QualityProfile, error) {
	definitions, err := app.store.Catalog.SlotDefinition.Query().Where(slotdefinition.MediaKindEQ(slotdefinition.MediaKindTv)).
		Order(ent.Asc(slotdefinition.FieldPosition), ent.Asc(slotdefinition.FieldID)).All(ctx)
	if err != nil {
		return nil, nil, err
	}
	links, err := app.store.Catalog.SlotProfile.Query().Where(slotprofile.MediaKindEQ(slotprofile.MediaKindTv)).WithQualityProfile().All(ctx)
	if err != nil {
		return nil, nil, err
	}
	linked := make(map[string]*ent.QualityProfile, len(links))
	for _, link := range links {
		linked[link.Slot] = link.Edges.QualityProfile
	}
	return definitions, linked, nil
}

func (app *Service) ListTVDelaySlots(ctx context.Context) ([]*ent.SlotDefinition, map[string]*ent.DelayProfile, error) {
	definitions, err := app.store.Catalog.SlotDefinition.Query().Where(slotdefinition.MediaKindEQ(slotdefinition.MediaKindTv)).
		Order(ent.Asc(slotdefinition.FieldPosition), ent.Asc(slotdefinition.FieldID)).All(ctx)
	if err != nil {
		return nil, nil, err
	}
	links, err := app.store.Catalog.DelaySlot.Query().Where(delayslot.MediaKindEQ(delayslot.MediaKindTv)).WithDelayProfile().All(ctx)
	if err != nil {
		return nil, nil, err
	}
	linked := make(map[string]*ent.DelayProfile, len(links))
	for _, link := range links {
		linked[link.Slot] = link.Edges.DelayProfile
	}
	return definitions, linked, nil
}

func (app *Service) ListNamingPresets(ctx context.Context, mediaKind *string) ([]*ent.NamingPreset, error) {

	query := app.store.Catalog.NamingPreset.Query()
	if mediaKind != nil {
		query.Where(namingpreset.KindEQ(namingpreset.Kind(*mediaKind)))
	}
	return query.Order(ent.Asc(namingpreset.FieldKind, namingpreset.FieldName)).All(ctx)
}

func (app *Service) ListMediaSettingsPresets(ctx context.Context, mediaKind *string) ([]*ent.MediaSettingsPreset, error) {

	query := app.store.Catalog.MediaSettingsPreset.Query()
	if mediaKind != nil {
		query.Where(mediasettingspreset.KindEQ(mediasettingspreset.Kind(*mediaKind)))
	}
	return query.Order(ent.Asc(mediasettingspreset.FieldKind, mediasettingspreset.FieldName)).All(ctx)
}

func (app *Service) ListQualitySizePresets(ctx context.Context, mediaKind *string) ([]*ent.QualitySizePreset, error) {

	query := app.store.Catalog.QualitySizePreset.Query()
	if mediaKind != nil {
		query.Where(qualitysizepreset.KindEQ(qualitysizepreset.Kind(*mediaKind)))
	}
	return query.Order(ent.Asc(qualitysizepreset.FieldKind, qualitysizepreset.FieldName)).All(ctx)
}
