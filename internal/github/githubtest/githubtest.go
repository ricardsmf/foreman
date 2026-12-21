// Package githubtest has a PR's discussion as gh returns it, for tests.
package githubtest

import (
	"encoding/json"
	"testing"

	"foreman/internal/github"
)

func Discussion(t *testing.T) github.PrDiscussion {
	var d github.PrDiscussion
	err := json.Unmarshal([]byte(`{
	  "reviews": {"totalCount": 3, "nodes": [
	    {"author": {"login": "ana"}, "state": "CHANGES_REQUESTED", "body": "Needs tests.\n\n## Also\nrename it", "submittedAt": "2026-11-10"},
	    {"author": {"login": "ana"}, "state": "COMMENTED", "body": "", "submittedAt": "2026-11-10"},
	    {"author": {"login": "bo"}, "state": "APPROVED", "body": "", "submittedAt": "2026-11-11"}
	  ]},
	  "comments": {"totalCount": 1, "nodes": [{"author": null, "body": "ping", "createdAt": "2026-11-11"}]},
	  "reviewThreads": {"totalCount": 3, "nodes": [
	    {"isResolved": false, "isOutdated": false, "path": "src/a.ts", "line": 12,
	     "comments": {"totalCount": 2, "nodes": [{"author": {"login": "ana"}, "body": "Off by one", "createdAt": "d1"}, {"author": {"login": "li"}, "body": "Why?", "createdAt": "d2"}]}},
	    {"isResolved": false, "isOutdated": true, "path": "src/b.ts", "line": 0, "originalLine": 4,
	     "comments": {"totalCount": 1, "nodes": [{"author": {"login": "ana"}, "body": "Drop this", "createdAt": "d3"}]}},
	    {"isResolved": true, "path": "src/c.ts", "line": 1,
	     "comments": {"totalCount": 1, "nodes": [{"author": {"login": "ana"}, "body": "Done already", "createdAt": "d4"}]}}
	  ]}
	}`), &d)
	if err != nil {
		t.Fatal(err)
	}
	return d
}
