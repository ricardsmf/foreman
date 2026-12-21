// Package cleanup removes the dispatches whose work is over, each with its worktree, its session,
// its report and its evidence: the ones ^x lists and foreman cleanup removes, and the worktrees the
// queue removes by itself once a PR ends.
package cleanup
