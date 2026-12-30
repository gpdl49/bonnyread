package identity

import (
	"context"
	"slices"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/librarygroupmember"
)

// RootLibraryGroups returns the library groups containing any of the roots,
// the library-group dimension of rows placed in them (IAM-064).
func RootLibraryGroups(ctx context.Context, client *ent.Client, roots []string) ([]string, error) {
	if len(roots) == 0 {
		return nil, nil
	}
	groups, err := client.LibraryGroupMember.Query().Where(librarygroupmember.RootFolderIDIn(roots...)).
		Select(librarygroupmember.FieldLibraryGroupID).Strings(ctx)
	if err != nil {
		return nil, err
	}
	slices.Sort(groups)
	return slices.Compact(groups), nil
}

// GroupRootFolders returns the root folders of the library groups.
func GroupRootFolders(ctx context.Context, client *ent.Client, groups []string) ([]string, error) {
	if len(groups) == 0 {
		return nil, nil
	}
	roots, err := client.LibraryGroupMember.Query().Where(librarygroupmember.LibraryGroupIDIn(groups...)).
		Select(librarygroupmember.FieldRootFolderID).Strings(ctx)
	if err != nil {
		return nil, err
	}
	slices.Sort(roots)
	return slices.Compact(roots), nil
}
