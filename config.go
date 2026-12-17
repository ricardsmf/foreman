package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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
	// Watchers replaces the default list; an empty one turns them off.
	Watchers *[]Watcher `json:"watchers"`
	// Board is the key that turned on a sync of my tickets to Plannotator's Board, which is gone:
	// a config that still has it loads, and the key does nothing.
	Board json.RawMessage `json:"plannotatorBoard"`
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
	if c.Watchers != nil {
		watchers = nil
		for _, w := range *c.Watchers {
			if w.Name == "" || w.Dir == "" || w.Prompt == "" {
				return fmt.Errorf("%s: a watcher needs a name, a dir and a prompt", tilde(configFile))
			}
			if w.At != "" {
				if _, err := parseAt(w.At); err != nil {
					return fmt.Errorf("%s: watcher %s: at %w", tilde(configFile), w.Name, err)
				}
			}
			// foreman watch types the prompt on every wake: a loop would start another schedule each time.
			if (len(w.PRs) > 0 || w.At != "") && strings.HasPrefix(strings.TrimSpace(w.Prompt), "/loop ") {
				return fmt.Errorf("%s: foreman watch wakes watcher %s (it has prs or at), so its prompt runs once per wake and can't be a /loop", tilde(configFile), w.Name)
			}
			if (len(w.On) > 0 || w.Batch != 0) && len(w.PRs) == 0 {
				return fmt.Errorf("%s: watcher %s: on and batch say how its prs wake it, and it has none", tilde(configFile), w.Name)
			}
			for _, part := range w.On {
				if !slices.Contains(wakeParts, part) {
					return fmt.Errorf("%s: watcher %s: on has %q, which isn't one of %s", tilde(configFile), w.Name, part, strings.Join(wakeParts, ", "))
				}
			}
			if w.Batch < 0 {
				return fmt.Errorf("%s: watcher %s: batch is how many PRs a pass takes, so not %d", tilde(configFile), w.Name, w.Batch)
			}
			w.Dir = expandHome(w.Dir)
			watchers = append(watchers, w)
		}
	}
	site = strings.TrimRight(site, "/")
	return nil
}

// expandHome turns a leading ~/ into the home directory.
func expandHome(dir string) string {
	if rest, ok := strings.CutPrefix(dir, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return dir
}
