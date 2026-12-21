package tui

import (
	"slices"
	"testing"
)

// A row's title leaves out the tags its row has no use for, and what is left starts with a capital.
func TestDisplayTitle(t *testing.T) {
	for in, want := range map[string]string{
		"[Reports App][Tests] the parts save is accepted":       "The parts save is accepted",
		"fix: [FLD-1885] The coordinator PATCH trusts the type": "The coordinator PATCH trusts the type",
		"feat(queue)!: cards for what waits":                    "Cards for what waits",
		"Keep a log of every dispatch":                          "Keep a log of every dispatch",
		"a [bracket] inside stays":                              "a [bracket] inside stays",
		"[Only a tag]":                                          "[Only a tag]",
	} {
		if got := DisplayTitle(in); got != want {
			t.Errorf("displayTitle(%q) = %q; want %q", in, got, want)
		}
	}
	if got := TitleTags("fix: [Reports App][Tests] x"); !slices.Equal(got, []string{"Reports App", "Tests"}) {
		t.Errorf("titleTags = %q", got)
	}
}
