package main

// config.json: the settings that are mine by default and another machine's or person's by this file.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Settings that depend on whose Jira and whose branches these are. The defaults are mine;
// ~/.config/foreman/config.json overrides any of them.
var (
	configFile     = filepath.Join(home, ".config", "foreman", "config.json")
	site           = "https://bloqit.atlassian.net"
	cloudID        = "1eb9eb54-74a9-4d94-8eb1-a1a7696be552" // bloqit.atlassian.net
	defaultProject = "FLD"
	branchPrefix   = "rf/"
	// reviewCheck is the commit status that fails until a PR has the reviews its repo asks for, and
	// ignoreChecks the checks that say nothing about the code, such as the job that posts it.
	reviewCheck  = "review-tier"
	ignoreChecks = []string{"post review-tier status"}
)

type config struct {
	Site           *string `json:"site"`
	CloudID        *string `json:"cloudId"`
	DefaultProject *string `json:"defaultProject"`
	BranchPrefix   *string `json:"branchPrefix"`
	// ReviewCheck names the commit status that says whether a PR's reviews are in; "" for none.
	ReviewCheck *string `json:"reviewCheck"`
	// IgnoreChecks replaces the checks left out of a PR's CI state.
	IgnoreChecks *[]string `json:"ignoreChecks"`
	// Hosts are the machines a dispatch's agent can run on instead of this one: none unless named.
	Hosts []agentHost `json:"hosts"`
	// Roots replaces the directories whose checkouts are the repos; ~/ is the home directory.
	Roots *[]string `json:"roots"`
	// PrRoots replaces those of them whose checkouts' PRs the board lists.
	PrRoots *[]string `json:"prRoots"`
}

// loadConfig applies the config file, if there is one, over the defaults.
func loadConfig() error {
	b, err := os.ReadFile(configFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var c config
	dec := json.NewDecoder(strings.NewReader(string(b)))
	// A misspelt key would otherwise be ignored without a word.
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return fmt.Errorf("%s: %w", tilde(configFile), err)
	}
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	set(&site, c.Site)
	set(&cloudID, c.CloudID)
	set(&defaultProject, c.DefaultProject)
	set(&branchPrefix, c.BranchPrefix)
	set(&reviewCheck, c.ReviewCheck)
	if c.IgnoreChecks != nil {
		ignoreChecks = *c.IgnoreChecks
	}
	agentHosts = c.Hosts
	roots := func(dst *[]string, v *[]string) {
		if v == nil {
			return
		}
		*dst = nil
		for _, r := range *v {
			*dst = append(*dst, expandHome(r))
		}
	}
	roots(&repoRoots, c.Roots)
	roots(&prRoots, c.PrRoots)
	site = strings.TrimRight(site, "/")
	return nil
}
