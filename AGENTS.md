# foreman

One Go module, `main.go` over the packages in `internal/`, and the Lua in `rex/`, which runs inside
Rex. `README.md` is the spec: a change in behaviour updates its section in the same commit.

- Checks: `gofmt -l .`, `go vet ./...` and `go test -race ./...`, all clean, on macOS and on
  Linux. `.githooks/pre-push` runs them before every push, on the machine it runs on; README's
  Development section has the container run for Linux from a Mac.
- Tests stay off the machine. `rextest.Use(t, …)` puts a fake in `rex.Client` and
  `testkit.TempState(t)` moves `paths.StateFile` and the evidence to a temp dir; a test that loads
  or updates the state calls one of them first. A new test package's `TestMain` calls
  `testkit.Main`, or its tests write the real `~/.local/state/foreman/state.json`.
- `~/.config/rex/init.lua` loads `rex/foreman.lua`, which declares `rex/needs_you.lua` and
  `rex/foreman_queue.lua`, from the main checkout: an edit to any of them is live at the next
  `rex config reload`, with no install; for one to a file those two
  require (`rex/foreman_*.lua`), `touch` `rex/foreman_queue.lua` and `rex/needs_you.lua` first. `internal/cli/lua_test.go`, `needs_you_test.go` and
  `foreman_queue_test.go` run them in Rex's Lua (gopher-lua) against a stand-in `rex` table.
- `go build -o /dev/null .` checks a build. Installing to `~/.local/bin` replaces the foreman in
  use, so it waits for the user to ask.
- README's Development section says which package may import which, how Rex is reached
  (`rex.Client`), where what differs by the machine an agent runs on (`place`) and by operating
  system (`internal/platform`) goes, and what to restart after an install: read it before adding a
  package or an import between two, a call to Rex, a branch on a dispatch's host or on the system,
  or going live.
- History is `main` alone, on the Forgejo `origin`: in the main checkout, commit there, with no
  branch or PR.
