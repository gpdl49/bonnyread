package requestadapter

import (
	"bytes"
	"encoding/json"
	"strconv"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/domain/request/model"
)

// requestScope reads the target strictly, since the generated union accepts
// either shape for any object. The media kind comes from the catalog later. A
// provider target is returned separately; its scope is filled in later.
func requestScope(body request.CreateUserRequest) (model.Scope, *request.ExternalTarget, error) {
	invalid := &httpapi.Problem{Status: 422, Code: "validation_failed", Detail: "Choose one catalog entity or item, or one provider id, and a slot."}
	scope := model.Scope{SlotID: body.SlotId, IncludeSpecials: body.IncludeSpecials != nil && *body.IncludeSpecials}
	raw := body.Target
	var target struct {
		EntityID       *string  `json:"entityId"`
		ItemID         *string  `json:"itemId"`
		ChildEntityIDs []string `json:"childEntityIds"`
		Provider       *string  `json:"provider"`
		ID             *string  `json:"id"`
		MediaKind      *string  `json:"mediaKind"`
		SeasonNumbers  []int    `json:"seasonNumbers"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&target) != nil || body.SlotId == "" {
		return scope, nil, invalid
	}
	parse := func(value string, id *int64) bool {
		n, err := strconv.ParseInt(value, 10, 64)
		*id = n
		return err == nil && n > 0 && strconv.FormatInt(n, 10) == value
	}
	if target.Provider != nil || target.ID != nil || target.MediaKind != nil || target.SeasonNumbers != nil {
		var id int64
		if target.Provider == nil || target.ID == nil || target.MediaKind == nil || target.EntityID != nil || target.ItemID != nil ||
			target.ChildEntityIDs != nil || !parse(*target.ID, &id) ||
			(*target.Provider != "tmdb" && *target.Provider != "tvdb") || (*target.MediaKind != access.KindMovie && *target.MediaKind != access.KindTV) {
			return scope, nil, invalid
		}
		seen := map[int]bool{}
		for _, number := range target.SeasonNumbers {
			if number < 0 || seen[number] {
				return scope, nil, invalid
			}
			seen[number] = true
		}
		return scope, &request.ExternalTarget{Provider: *target.Provider, ID: *target.ID, MediaKind: *target.MediaKind, SeasonNumbers: target.SeasonNumbers}, nil
	}
	if (target.EntityID == nil) == (target.ItemID == nil) || (target.ItemID != nil && target.ChildEntityIDs != nil) {
		return scope, nil, invalid
	}
	if (target.EntityID != nil && !parse(*target.EntityID, &scope.EntityID)) || (target.ItemID != nil && !parse(*target.ItemID, &scope.ItemID)) {
		return scope, nil, invalid
	}
	for _, value := range target.ChildEntityIDs {
		var id int64
		if !parse(value, &id) {
			return scope, nil, invalid
		}
		scope.ChildEntityIDs = append(scope.ChildEntityIDs, id)
	}
	return scope, nil, nil
}
