package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	oldFile, oldSite, oldPrefix, oldProject := File, Site, BranchPrefix, DefaultProject
	t.Cleanup(func() { File, Site, BranchPrefix, DefaultProject = oldFile, oldSite, oldPrefix, oldProject })
	oldCheck, oldIgnore := ReviewCheck, IgnoreChecks
	t.Cleanup(func() { ReviewCheck, IgnoreChecks = oldCheck, oldIgnore })
	File = filepath.Join(t.TempDir(), "config.json")
	if err := LoadConfig(); err != nil || Site != oldSite {
		t.Fatalf("no file: err %v, site %q", err, Site)
	}
	if err := os.WriteFile(File, []byte(`{"site": "https://x.atlassian.net/", "branchPrefix": "me/", "reviewCheck": "", "ignoreChecks": ["bot"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := LoadConfig(); err != nil {
		t.Fatal(err)
	}
	if Site != "https://x.atlassian.net" || BranchPrefix != "me/" || DefaultProject != oldProject {
		t.Errorf("site %q, prefix %q, project %q", Site, BranchPrefix, DefaultProject)
	}
	if ReviewCheck != "" || !slices.Equal(IgnoreChecks, []string{"bot"}) {
		t.Errorf("reviewCheck %q, ignoreChecks %v", ReviewCheck, IgnoreChecks)
	}
	if err := os.WriteFile(File, []byte(`{"sit": "typo"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := LoadConfig(); err == nil {
		t.Error("an unknown key should be an error")
	}
}
