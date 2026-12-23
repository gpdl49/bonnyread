package main

import (
	"go/build"
	"slices"
	"testing"
)

const requestAPI = "github.com/gpdl49/bonnyread/internal/requestapi"

// The draft request routes stay unpublished: only the stagedrequests build
// of the command imports the staged adapter.
func TestDefaultBuildOmitsStagedRequestRoutes(t *testing.T) {
	ctx := build.Default
	pkg, err := ctx.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(pkg.Imports, requestAPI) {
		t.Fatalf("the default build imports %s", requestAPI)
	}
	ctx.BuildTags = append(slices.Clone(ctx.BuildTags), "stagedrequests")
	staged, err := ctx.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(staged.Imports, requestAPI) {
		t.Fatalf("the stagedrequests build does not import %s", requestAPI)
	}
}
