package requestadapter

import (
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func WireFormat() request.WireFormat {
	return request.WireFormat{
		Tag:          RequestTag,
		EncodeCursor: base64.RawURLEncoding.EncodeToString,
		DecodeCursor: base64.RawURLEncoding.DecodeString,
	}
}

func RequestTag(row *ent.Intent, reason *model.RequestFulfilmentReason) string {
	tag := fmt.Sprintf(`"%d-%s-%d"`, row.ID, row.Status, row.UpdatedAt.UnixNano())
	if reason != nil {
		return strings.TrimSuffix(tag, `"`) + "-" + string(*reason) + `"`
	}
	return tag
}

func requestTagMatches(header, tag string, weak bool) bool {
	for part := range strings.SplitSeq(header, ",") {
		part = strings.TrimSpace(part)
		if weak {
			if part == "*" {
				return true
			}
			part = strings.TrimPrefix(part, "W/")
		}
		if part == tag {
			return true
		}
	}
	return false
}

func versionMatch(header string, weak bool) func(string) bool {
	if header == "" {
		return nil
	}
	return func(tag string) bool { return requestTagMatches(header, tag, weak) }
}

func optionalVersionMatch(header *string) func(string) bool {
	if header == nil {
		return nil
	}
	return versionMatch(*header, true)
}
