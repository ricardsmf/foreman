# foreman

Jira tickets and open pull requests, and the agents at work on them, in one Rex block. Pick a ticket
and start Claude Code on it in its own git worktree, in a Rex session of its own; the same dispatch on
a pull request starts a review, or a fix on the PR's own branch. After @almonk's linear-dispatch.

```
go build -o ~/.local/bin/foreman .   # puts foreman on PATH
foreman                     # go to the foreman Rex session, starting it when it isn't running
foreman --logout            # forget the Atlassian sign-in
foreman dispatch --repo foreman 'Add a --verbose flag'   # a task, no ticket
foreman dispatch 'What does Rex do on cmd+k?'             # a task with no repo
foreman repos               # the repos a dispatch takes, each with the agent it starts on
foreman tickets OO          # another project's open tickets
foreman tickets 'assignee = currentUser() AND statusCategory != Done'
foreman today               # what is in progress, up next and done since yesterday
foreman stats --days 7      # what the agents used: cost, tokens and time worked
foreman stack sync 1634     # carry #1634's change up the PRs stacked on it, and push them
```

foreman's screen is [a block](#the-block) that Rex draws, over the commands of this program, which
[scripts and agents](#reading-and-steering-agents) run too. It needs a Rex server that runs block types
written in Lua and gives them every session's events, 1.1.0-preview.3 or later, and [`rex/foreman.lua`](#from-rexs-command-palette) loaded
from `~/.config/rex/init.lua`.

`foreman open`, or `foreman` alone in a terminal, goes to the `foreman` Rex session, starting it with
one pane of the block if it isn't running. In Rex, `cmd+alt+j` (the `foreman` action in
`~/.config/rex/init.lua`) runs `foreman open --print`, which prints the session's ID instead of showing
it, and selects that session in the app the key was pressed in.

## Where it runs

foreman runs on any machine that has Rex, git, `gh` and Claude Code, macOS or Linux. What it
starts runs on that machine: the worktrees, the agents and their Rex sessions. It can hand agents
to other machines too, its [agent hosts](#agent-hosts), which is off until the
[config](#config) names one. What differs from one machine to the next:

- **Pages** open with `$BROWSER` when it is set, the first command where it lists several. A Rex
  terminal sets it to `rex-open`, which opens the page on the computer you sit at and forwards a
  link to the `localhost` of the machine foreman runs on, so [the Jira sign-in](#jira-access)
  works from a machine with no screen. Without `$BROWSER`, or when its command doesn't start,
  they open with `open` on macOS, and elsewhere with `rex open` inside Rex, else `xdg-open`.
- **Files**, an agent's evidence, open the same way, less `$BROWSER`.
- **Notifications** (a dispatch's `--notify`) go through `terminal-notifier` on macOS (`brew
  install terminal-notifier`), found on `PATH`, whose notifications System Settings ›
  Notifications must allow. A click brings Rex forward on the session the notification is about,
  the agent's, or foreman's own for a dispatch that didn't start, by running
  `foreman open SESSION`; a session closed since shows foreman's. Without terminal-notifier they
  go through osascript, which macOS files under Script Editor, so a click opens Script Editor.
  Elsewhere they go through `notify-send`, on a desktop that has it, and a click does nothing.
- **The Atlassian sign-in** is kept in the keyring, or in a file where there is none
  ([Jira access](#jira-access)).
- **Claude Code** gets `--mcp-config ~/.config/mcp/mcp.json` where that file exists.

## Jira access

It talks to Atlassian's remote MCP (`mcp.atlassian.com/v2/mcp`) with its own OAuth client. The
first run opens the browser to sign in; tokens live in the macOS Keychain under `foreman`,
separate from Claude Code's, split across `atlassian-mcp.1`, `.2`… since one Keychain
write takes at most 4 KB. Where there is no keyring, as on a Linux machine with no Secret
Service, they live in `~/.local/state/foreman/atlassian.json`, which only its owner can read; a
keyring that comes back takes them over at the next save. The OAuth callback listens on
`localhost:3127`.

## The block

**Foreman** (`com.ricardsmf.foremanqueue.queue`) is foreman's screen. It has five views, which
`tab` goes through: [the queue](#queue), the agents and my open PRs by what they wait on and the reviews I owe; the board's tickets, under
their statuses; its PRs, my review requests, mine and others'; [today](#today); and the
[stats](#stats). What the selected row holds is beside the list from 100 columns; below that
`space` swaps the list for it.

```
rex block new com.ricardsmf.foremanqueue.queue
```

The tickets are the default project's open ones ([config](#config)) until `P` names another project
or a JQL, which the header then shows and the block keeps over a restart. A row is one line, its title
first, without the bracketed tags it starts with (`[Reports App][Tests]`) or a conventional commit's
type and tag (`fix: [FLD-1885]`). A load stops at 500 tickets or PRs, and the count then says so.

Agents are read within a second of a status, a port, a pane or a session changing on this Rex server, and
every 5 seconds besides, which is how those on [agent hosts](#agent-hosts) show; my PRs in the queue and the tickets every 5 minutes, as the PRs
are while their view shows, and today and the stats every minute while theirs does. The first
three do the [upkeep](#reading-and-steering-agents) too, so it goes on while a block is open, and the
last line says what it removed. `^r` reads everything again. A view of the board that failed to load
waits for `^r`, since Jira's failure may be a sign-in, which opens the browser.

In every view:

| Key | What it does |
| --- | --- |
| `tab` `shift+tab` | the next view, the one before |
| `↑` `↓` `j` `k`, `pageup` `pagedown` | select, or by ten |
| `space` `→`, `←` `esc` | read the selected row, and put that away |
| `^d` `^u` | scroll what you read |
| `o` | open its PR or ticket in a browser beside the block |
| `t` | a new [task](#tasks) |
| `^x` | the finished worktrees, to [clean up](#cleaning-up): `space` ticks, `a` all, `enter` removes the ticked |
| `^r`, `?` | read everything again; list the keys |

On tickets and PRs:

| Key | What it does |
| --- | --- |
| `enter` | the dispatch form |
| `s` | go to the session of the agent on it, which `◆` marks |
| `/` | filter by words, every one of which must match; `esc` clears it |
| `m` | mine; on PRs, my review requested, mine, all |
| `a` | one assignee's, or author's, then the next |
| `P` | on tickets, another project's (`OO`) or a JQL's; emptied, the default project's |
| `^w` `^y` | [change](#changing-a-ticket) a ticket's status or its assignee, in a menu; `/` there finds someone |

The form [dispatches](#dispatching): `↑``↓` pick one, `←``→` or `space` change it,
`/` finds a repo by name, `e` writes the context or the task in one line, `enter` dispatches and `esc` leaves. `E` writes
it in `$VISUAL`, else `$EDITOR`, else `vi`, in a pane beside the block: saving and quitting brings the
text back to the form, and one of several lines is edited there from then on. A
row whose agent session is still open takes `enter` twice. The dispatch goes on without the form or
the block: the header counts those under way, and a notification says how each ended.

On the queue:

| Key | What it does |
| --- | --- |
| `enter` | go to the agent's session, resuming a closed one; on a PR, to the agent on it, else its page |
| `y` `n` | answer the prompt the agent waits on, by the strip's rules: all of it in view, and still in the pane |
| `f` | reply, held to what the pane showed unless the agent is working; refused on a prompt |
| `x` | mark reviewed (`foreman reviewed`); on a review you owe, leave it out until it is asked for again |
| `>` | bring its change to the next [stage](#stages), as the last line says; on a review you owe, have an agent [draft it](#drafting-a-review), and with a draft there, open it to submit |
| `K` twice | close the session (`foreman close`), or drop a closed agent |
| `c` | list the closed agents, or fold them |
| `d` | its diff, in git's pager in a pane beside the block (`foreman diff`) |
| `r` | that diff in [codiff beside the agent](#reviewing-work-before-its-pr) |
| `v` | its [screenshots, videos and captures](#reports-and-evidence) |
| `p` | a [port](#ports) its session listens on; again, the next |
| `m` | have the agent on a PR that [conflicts](#a-pr-that-conflicts) merge its base in |
| `T` | have the agent on a PR with [review threads](#a-pr-with-review-threads) address them |

With no agent on the PR's branch, `m`, `T` and `>` open the form on a fix.

On today, `enter` goes to the agent of a dispatch in progress, opens the form on a ticket up next and
the page of what is done; `s` goes to the agent. On the stats, `←``→` turn to today, 7 days or 30
days, and `g` counts by repo or by ticket.

Scripts and other blocks can call it, as `rex block call -b BLOCK METHOD JSON`:

| Method | Arguments | |
| --- | --- | --- |
| `list` | `view` | what the queue shows, or with `tickets`, `prs`, `today` or `stats` that view's rows |
| `select` | `key`, `view` | put the cursor on a row of the view shown, or of `view` |
| `dispatch` | `task`, `ticket`, `pr`, `repo`, `agent` | start an agent; answers at once, and a notification says how it ended |
| `reply` | `key`, `text`, `seen` | reply to an agent; refused on a prompt it knows of |
| `refresh` | | read everything again |

None of them presses a key in a pane: answering a prompt takes `y` or `n`, typed in the block, or
[`foreman answer`](#answering-a-prompt).

## Changing a ticket

`^w` and `^y` change the selected ticket's status and assignee in Jira, in a menu in place of the
list: `↑↓` pick, `enter` sets, `esc` goes back.

- `^w` lists the transitions Jira allows the ticket now, by the status each leads to (`via …`
  names a transition called something else); the current status is marked `(now)`.
- `^y` starts with you and `unassigned`, then the users who can be assigned the ticket. `/`
  asks Jira for those a text matches, since it returns at most 50 at a time.
- After the change its row shows the new status or assignee as Jira has it, and the next load sorts
  it. A failure is shown on the last line and the menu stays open.
- These are the only Jira writes foreman makes. `foreman status KEY STATUS` and `foreman assign KEY WHO`
  make them, which the two keys run: an agent could run them too, and what it is dispatched with tells it to leave the ticket alone. They go through the MCP's `transitionJiraIssue` and `editJiraIssue`; the
  sign-in's `write:jira:agent-interface` scope covers them.

## Dispatching

- Repos are the git checkouts directly under `~/work/code` and `~/projects`, or the
  [config](#config)'s `roots`; the last one used per Jira project is preselected.
- The agent starts on the one last dispatched in that repo, else on Claude. It follows the repo as
  you change it, until you pick one yourself.
- Claude runs one of three ways: with its default permission prompts, in auto mode (`Claude
  (auto)`, `--permission-mode auto`: a classifier reviews what it runs and blocks what looks
  dangerous, by the `autoMode` rules in `~/.claude/settings.json`), or with every check skipped
  (`Claude (yolo)`). Auto mode is the one for an agent left alone that needs no prompts.
- Claude's prompt names the repo's skills it can invoke (those without
  `disable-model-invocation`) and tells it to use them for the steps they cover, minus any part
  that pushes or posts. A review gets the same; a [fix that publishes](#fixing-a-pr) keeps a
  skill's push and thread replies, and leaves out only opening a PR and posting to Jira or Slack. One that
  [ends in a draft PR](#from-a-ticket-to-a-draft-pr) leaves out only posting to Jira or Slack.
- The worktree is `<repo>-<key>`. The most recently committed `origin/` branch containing the
  ticket key is checked out; a local branch of the same name is used as is, unpushed commits and
  all. With none on origin, the most recently committed local branch containing the key that was
  never pushed (it has no upstream) is: the one an agent committed on, which outlives its
  worktree's cleanup. Otherwise `rf/<key>-<slug>` is created from `origin/develop`, else origin's
  default branch, with `-2`, `-3`… when that name is taken: a local branch whose origin branch is
  gone was merged or dropped there, and stays as it is.
  A failed fetch is reported and the last fetched refs are used.
- A ticket with several such branches, a stack or one for its docs, goes back to the one its
  worktree was last on, while that one is still among them: `^x` records it as it removes the
  worktree, and git still lists a worktree removed by hand with its branch. With neither, it
  takes the most recently committed.
- The repo's worktrees whose directory is gone, removed by hand rather than by `^x`, are forgotten
  first (`git worktree prune`): git still counts their branch as checked out there, so the
  dispatch would reuse a directory that isn't there. A review's and a fix's worktree get the same.
- Without a worktree the agent runs in the checkout itself, which must be on a ticket branch, not
  `develop`, `main`, `master` or a detached HEAD.
- Each agent starts in a new background Rex session named after the ticket, such as
  `fld-1671-my-van-always`; `s` on the row, or `cmd+s`, switches to it. It is tracked by its ID, so an agent renaming its session doesn't lose it.
- The new session goes right after the last open session of an agent in the same repo,
  so Rex's sidebar keeps a repo's sessions together. With none open, it goes where Rex puts it.
- Dispatching to a ticket or PR whose agent session is still open takes `enter` twice: the second
  agent would work in the first one's worktree, and foreman would track only the new session.
- `◆` marks a dispatched row, coloured by what its agent reports to Rex: yellow working, red
  waiting for you or failed, grey idle or done. `◇` means its session is closed.
- The agent gets the ticket as markdown, your extra context, and a workflow: understand, name an
  oracle for each acceptance criterion and see it red, implement, verify until every oracle is
  green, commit. It is told not to push, open a PR or touch the ticket, but for a repo whose tickets
  [end in a draft PR](#from-a-ticket-to-a-draft-pr).
- It [scopes the ticket first](#scoping-a-ticket), unless **Scope first** is off in the form.
- With poteto-mode on, the prompt also tells the agent to read pstack's poteto-mode skill and
  follow it. The workflow still wins, on pushing and opening a PR too. The skill's path comes from
  `~/.claude/plugins/installed_plugins.json`, so the dispatch fails if pstack isn't installed
  there. It is off each time the form opens.
- A ticket's images (PNG, JPEG, GIF and WebP, up to 20 MB each) are downloaded through foreman's own
  Jira sign-in to `ticket/` in the agent's evidence directory. The prompt names each, and has the
  agent open them first and report what in them doesn't match the ticket's text. One that can't be
  downloaded is named as missing, and the dispatch goes on. They don't count as the agent's evidence.
- The agent's prompt is written to `prompt.md` in its evidence directory and read by a shell in
  the new session, so its size doesn't depend on the request Rex takes: 64 KB before server
  0.1.0-preview.22, 1 MiB since.

### Scoping a ticket

A ticket's agent starts by reading, changes nothing, and stops on a report of a screen at most, for you to
approve before it builds:

- whether the ticket is code at all, or someone's change elsewhere: a setting, an edit in Airtable, a question
  to a person;
- what is wrong with the ticket: what it has wrong about the code, leaves out, or what is done already;
- the [oracle](#oracles) for each acceptance criterion, and whether it is red today;
- what it will change, by file, and what it leaves out.

The row reads `scope to approve`, or `has a question` when the scope needs a decision. `>` approves it, and
the agent builds it. With questions left in it `>` asks twice, as that takes the answer the agent
would give to each; `f` answers them otherwise, or sends the scope back. A ticket that isn't code ends there: `K` closes
its session.

**Scope first** in the form, or `foreman dispatch --no-scope`, skips it. It is on each time the form opens. Tasks and fixes
start on the work at once. Only the prompt keeps the agent from changing something while it scopes; a commit made
then shows as the stage **built**.

### From a ticket to a draft PR

In the repos [`draftPrs`](#config) names, a ticket's agent goes on past its commits, once every oracle is green on them:

1. It reviews its branch, with the repo's `fld-review` skill, settles what that finds, and runs the
   oracles again on what it changed.
2. It pushes the branch, plainly, and opens a **draft** PR, with `fld-pr`. A branch that has a PR already gets the push alone.
3. It brings the docs in line, with `fld-docs`, whose docs-only PR is a draft too.
4. It reports, with the PR's link.

A repo without one of those skills has the agent do the first two steps by itself, and skips the third. With an oracle red, or a finding
it can't settle, it doesn't push, and asks in its report. A task's agent stops at its commits; `>` on its row has it
do the same from there.

The PR's row then comes under **review** as `draft to mark ready`, and `>` twice marks it ready: that, merging
and the ticket stay yours.

When CI fails on the PR of an agent dispatched so, foreman sends that back to it, as `>` would,
each time a block loads the PRs. A PR you opened for an agent that was told not to is left to you.

- once for a commit, and twice in a row at most: failing a third time, it waits on you. It counts afresh once CI passes;
- only to an agent whose pane says that it is at rest, on the PR's branch with nothing left to push, its scope approved, and that asks you nothing. For any other, the row waits on you as before;
- while the agent is on it, the PR waits with the others, `FLD-1700 is on it`.

The block's foot says when it did, and the agent's report lists it under **Messages**. A repo whose CI skips draft PRs has none to fail until you mark it ready.

## Tasks

A task is work with no ticket or PR behind it: `t` in the block opens the dispatch form with a
**Task** field in place of the extra context.

- Its key is `task:<repo>-<n>`, numbered per repo directory name and never reused. The worktree is
  `<repo>-task-<n>` on a new `rf/<title>` branch from `origin/develop`, else origin's default
  branch; a name already taken locally or on origin gets `-2`, `-3`…
- `foreman dispatch --base BRANCH` starts it from another branch instead, for work stacked on
  another: origin's branch of that name, else the local one, unpushed commits and all.
- The title is the task's first line. It names the Rex session (`task-foreman-3-add-a-verbose`)
  and the queue row.
- The agent gets the task and the same workflow as a ticket, with a target it states itself in
  place of the acceptance criteria, plus: a question or an investigation is answered in the
  report, with the code left as it is.
- Picking the agent remembers it for the repo; a task doesn't change the repo a Jira project
  starts on.

### A task with no repo

A question, or work outside every repo, needs no checkout: the task form's repos end with **no
repo**, the palette's with **No repo**, and `foreman dispatch` takes
one without `--repo`.

- Its key is `task:<n>`, numbered apart from the repos' tasks and never reused. The agent runs in
  a new, empty scratch directory, `~/.local/state/foreman/tasks/task-<n>`, on no branch; the
  form hides the worktree option, and `--no-worktree` is refused.
- The agent is told to answer in its report, saying what the answer rests on, and to change
  nothing outside its directory unless the task asks. It has no branch to commit on and gets no
  oracles.
- Its agent is remembered apart from every repo's, and starts on Claude until one is picked.
- In the queue it is a task like the others: `d` and `r` have no diff to show,
  and `^x` lists it once its session is closed and removes its scratch directory with the rest.

### `foreman dispatch`

The form's dispatch from the command line, for scripts and agents. Progress goes to stderr, the
result line to stdout.

```
foreman dispatch --repo foreman [--agent claude|auto|yolo] [--effort LEVEL] [--no-worktree] [--poteto] [--title T] [--base B] [--host vps|here] 'what to do'
foreman dispatch [--agent claude|auto|yolo] [--effort LEVEL] [--poteto] [--title T] 'what to ask or do'   # no repo
foreman dispatch --ticket FLD-1700 [--no-scope] [--repo reports-app] [...] ['extra context']
foreman dispatch --pr reports-app#1185 [--draft] [--agent claude] [--effort LEVEL] ['what to focus on']
foreman dispatch --pr reports-app#1185 --fix [--agent claude] [--effort LEVEL] [--title T] ['what to fix']
foreman dispatch --review FLD-1700 [--agent claude] [--effort LEVEL] ['what to focus on']
foreman repos [--json] [--in DIR] [--origin URL]
```

`-` as the text reads it from stdin. A ticket without `--repo` goes to its project's last repo. A
ticket or PR whose agent session is still open needs `--again`, like the form's second `enter`.

- `--notify` shows the result line, or why nothing was dispatched, as a
  [notification](#where-it-runs) as well: for a dispatch started where nobody reads its output,
  as [the palette's](#from-rexs-command-palette) is.
- `--effort LEVEL` (`low`, `medium`, `high`, `xhigh` or `max`) starts the agent at that effort, and
  resuming it keeps it. Without it, as from the form, the agent runs at the level saved for its
  model in Claude Code's settings, the host's on an [agent host](#agent-hosts).
- `--host NAME` runs a ticket's or a task's agent on that [agent host](#agent-hosts), `--host here`
  on this machine, whatever the config says.
- `foreman repos` lists the repos `--repo` takes, each with the agent a dispatch there starts on.
  The one the current directory is in, or `--in DIR`, reads `here`, from inside a worktree too.
  So does the one whose origin ends in the same owner/name as `--origin URL`, whatever host and
  form each URL has (`forgejo:o/r.git`, `ssh://git@host:2222/o/r.git`, `https://…/o/r`): a
  clone on another host.
  `--json` gives `repos` (each one's `name`, `path`, `agent` and `here`), `agents` (each
  one's `label` and `note`), `noRepoAgent`, the agent a task with no repo starts on, and
  `projects`, the last repo each Jira project's tickets went to.

### From Rex's command palette

`rex/foreman.lua` adds two actions to Rex, for whatever session you are in, without a trip to
foreman's: **New Foreman Task…**, a task handed to an agent, and **Show Foreman Page**, an
agent's PR beside its pane. After @almonk's rex-projects.

```lua
-- ~/.config/rex/init.lua
package.path = os.getenv("HOME") .. "/projects/foreman/rex/?.lua;" .. package.path
require("foreman")
rex.bind("cmd+alt+t", "foreman_task")
rex.bind("cmd+alt+b", "foreman_page")
```

New Foreman Task…:

- It asks three things in the palette: the repo, with the one the focused pane's program is in
  first (`here`; a worktree counts as its repo) and **No repo** last, for [a task with no
  repo](#a-task-with-no-repo); the agent, with the one a dispatch in that repo
  starts on first; and the task, in one line. Closing any of them dispatches nothing.
- It then runs `foreman dispatch --notify` and doesn't wait for it: a dispatch fetches origin
  first, and Rex gives an action 30 seconds. The result line, or why nothing was dispatched, comes
  as a notification, and the agent shows in the queue.
- foreman runs through the login shell, whose `PATH` has it. The repo, the agent and the task
  travel in the environment, so the shell reads nothing you typed.
- A pane on a remote host is in a directory of that host's, so its host is asked for the origin
  of the repo it is in (`rex.exec.session`, Rex server 1.0.2-preview.1), and the repo here with
  the same owner/name goes first, as `here`. A pane outside git, or in a repo that isn't here,
  puts none first. The task runs where any dispatch of that repo runs: on this machine, or on
  the [agent host](#agent-hosts) its owner goes to.
- A ticket or a PR goes through the block's form. A longer brief goes through `foreman dispatch -`,
  which reads it from stdin.

Show Foreman Page opens the PR of the agent in the focused pane in a browser split beside that
pane, so the PR sits next to the conversation about it:

- It runs `foreman page` with the focused pane as its `REX_BLOCK`. That finds the dispatch whose
  agent runs in the pane, else the one working in the directory of the pane's program, and asks
  `gh` for the PR of the branch its worktree is on. A review or a fix opens the PR it is about.
- A ticket with no PR yet opens in Jira. A task with no PR has nothing to open, and the action
  fails saying so.
- In a pane with no dispatch, it opens the PR of the branch checked out there, when it has one.
- The page opens as one [beside the block](#pages-beside-the-block) does: in a new tab of the
  browser already in that Rex tab, else in a browser split right of the pane.
- A pane on a remote host fails, an [agent host](#agent-hosts)'s too: the browser would run
  there. `o` on the PR's row in the queue opens it beside the block.

### Reading and steering agents

What the queue shows and does, as commands. KEY is a dispatch's key (`FLD-1700`,
`reports-app#1185`, `fix:reports-app#1185`, `task:foreman-3`), in any case.

Options go before or after KEY, except `reply`'s, which go before it.

```
foreman agents [--json] [--prs | --last-prs] [--upkeep]
                                    every agent by queue group; --prs adds my open PRs and the reviews I
                                    owe, --last-prs those as the block last loaded them
foreman report KEY                  the report, the paths of its evidence, its oracles and what m and T told it;
                                    fails when there is no report
foreman screen [--lines N] KEY      the end of the agent's pane, 40 lines (0: all), and its seen token
foreman reply [--now] [--seen TOKEN] KEY TEXT|-
                                    paste TEXT in the agent's pane and press enter, as the queue's f
foreman answer --seen TOKEN KEY yes|no
                                    answer the agent's permission prompt: yes presses enter in its pane, no
                                    escape, as the queue's y and n
foreman wait [--timeout D] KEY      block until the agent stops working or asks (default 30m), say why
foreman tickets [--json] [--upkeep] [PROJECT | JQL]
                                    the default project's open tickets, or that project's or search's
foreman prs [--json]                the open PRs of the repos checked out here, as the block lists them
foreman show KEY|REPO#N             a ticket, or a PR, as the markdown an agent gets
foreman status [--json] KEY [STATUS]
                                    the statuses Jira lets the ticket take now, or move it to STATUS
foreman assign [--json] [--find TEXT] KEY [me | none | WHO]
                                    who the ticket can go to, or assign it
foreman diff [--beside] KEY         the agent's work in git's pager, here or in a pane beside this one
foreman codiff KEY                  that work in codiff beside the agent's pane, as the queue's r
foreman evidence KEY                its screenshots, videos and captures in a browser beside this pane
foreman log [--dispatch ID] KEY     what the event log has of KEY's last dispatch, or of ID
foreman next [--step STEP] KEY      bring a dispatch's change, or my PR, to its next stage, as the queue's >
foreman tell merge-base|threads|ci PR
                                    have the agent on my PR's branch merge its base in, fix its CI or address its
                                    review threads, as the queue's m and T
foreman reviewed [--pr] KEY         take the agent, or the PR, out of what waits on me, as the queue's x
foreman resume KEY                  reopen a closed agent on its latest conversation, print its session
foreman close [--now] KEY           close the agent's session, as the queue's K
foreman close --drop KEY            take a closed agent off the queue
foreman cleanup [--dry-run | --json] [KEY…]
                                    list finished dispatches and remove what ^x ticks, or only KEY…
foreman oracle run [--stays-green] NAME -- CMD…
                                    from an agent: run an oracle and record how it exits
foreman oracle claim [--stays-green] NAME red|green [NOTE]
                                    from an agent: record the result of an oracle that is no command
foreman draft-review                from a review's agent: leave its findings on the PR as a pending review
foreman today [--json]              the dispatches in progress, my tickets no agent is on yet, what got done
foreman stats [--days N] [--by ticket|repo] [--json]
                                    what the agents used today, or over the last N days
```

- `agents --json` gives each one's `key`, `kind` (ticket, review, fix, task, pr), `group`,
  `state` as the agent reports it to Rex (working, blocked, error, done, idle, open) or `closed`,
  `title`, `agent`, `session`, `pane` (the agent's pane in it), `waitsFor` (what a `blocked` agent
  says it waits for: `permission`, `question` or `auth`, when it says; for a PR, what its row in
  the queue says it waits on), `ports` (what the
  programs in its session [listen on](#ports), each with its `port`, `process` and `url`), `dir`,
  `report` and `reportAt`, `doing` (what a working agent says it is doing), `repo`, `inPr` (with
  `--prs` or `--last-prs`, the open PR of mine that holds its work), `kept` (why its worktree stayed when its PR
  ended), a PR's `news` and `since`, `drafted` (the page of the pending review an agent left), evidence counts, `seen`, the seen token of an agent whose session
  is open, `stage` (how far its change [has come](#stages)) and `next` (what `>` would do: `do`, what the foot `says`, whether
  it asks `twice`, and the `id` to give `foreman next --step`, which names the PR or the scope too), `asks` (what its report asks me), `oracleCount` (how its oracles stand, as its row says it) and `oracles`, the
  [checks it recorded](#oracles), each with its `name`, last `result` and `note`, `wasRed`, `staysGreen`, `stale`, and the `cmd`,
  `exit` code and `commit` of one foreman ran. The plain listing ends a row with those URLs.
- `reply` refuses a closed session, and a working agent unless `--now`: Claude Code handles text
  typed mid-turn its own way.
- `reply`, and the queue's `f`, `m` and `T`, send the text with `rex send --submit`: Rex pastes it
  and presses enter as one piece of input, so nothing typed meanwhile lands between them and the
  enter isn't taken as part of the paste. It takes Rex server 1.0.2-preview.1; an older one refuses
  the flag and nothing is sent.
- A seen token, printed by `screen` under the pane and by `agents --json` as `seen`, stands for
  what the pane showed: the state the agent reports to Rex and a hash of the pane's last 12
  non-blank lines, where a permission prompt, a menu or the input box sits; output higher up, a
  clock or an old spinner, doesn't change it. `reply --seen TOKEN` reads the pane again just
  before typing and refuses when the token no longer matches, so an answer to a prompt that was
  answered meanwhile isn't typed as a message; `screen` again shows what is there now. A working
  agent's spinner and timer sit in those lines, so its token rarely holds for `--now`.
- `answer` presses one key in the agent's own pane, on this machine or an [agent host](#agent-hosts),
  under the rules of [Answering a prompt](#answering-a-prompt). `--seen` is required, and checked as
  `reply`'s is. Pressed, it prints the key and the pane and exits 0; refused, it presses nothing, says why and
  exits 1. A press that fails isn't tried again, as it may have gone through: `screen` shows.
- `tickets --json` gives `tickets`, each with its `key`, `title` and the `tags` cut from it, `status`,
  `category`, `assignee`, `mine`, `type`, `priority` and `url`; `prs --json` gives `prs`, each with its
  `key`, `title`, `status`, `category`, `author`, `requested` (my review is), `mine`, `branch`,
  `failing` checks, `since` and `url`. `truncated` says there were more than the 500 a load takes.
- `--upkeep` is the block's: it has a read also keep foreman's records, and say on stderr, after `upkeep: `, what
  came of it. With `agents` it logs new reports, records sessions found by their label and keeps the
  [status line](#an-agents-status-line)'s glance; with `--prs` it also logs the PRs that opened, ended or reached main,
  [sends failed CI back](#from-a-ticket-to-a-draft-pr) to the agent that opened the PR
  and [removes the worktrees](#cleaning-up) of those that ended; with `tickets` it logs the dispatched
  tickets that are Done and drops from the queue the closed agents whose work is over.
- `status` takes a status, a transition's name or its id, and `assign` a name, an e-mail or an account
  id; a name two share is refused. With `--json`, a list is `choices`, each with its `id`, `name` and
  `note`, and a change is `said` and the `ticket` as Jira has it after.
- `tell` exits 3 when no agent is on the PR's branch, and for `merge-base` prints what a fix would be told.
- `diff --beside` says so rather than open a pane when nothing changed, and keeps the pane open when
  git's pager quits at once.
- `reviewed` lasts until the agent's report has another outcome or question, or the PR has something new. On an
  agent that asks or failed, it lasts until that changes or the agent is seen at work again. `close` refuses a working agent
  unless `--now`, and a closed one unless `--drop`, which leaves its worktree and report.
- `wait` gives an agent that isn't working ten seconds to start, so `reply` then `wait` waits for the
  answer rather than returning at once. One just started on an [agent host](#agent-hosts), which
  has said nothing yet and written no report, gets a minute: Claude Code there takes longer.
- `wait` prints `KEY STATE`, then why the agent stopped, with an exit code for each: 0 done (idle,
  done or closed), then the report's first line; 2 blocked (blocked or error), then what its pane
  asks, the lines a seen token covers reaching up to the top of a taller prompt, and the seen token
  as `screen` prints it; 4 still working, or on a host that doesn't answer, when the timeout ran out. 1 is a failure to wait, as for an unknown KEY.
- `cleanup` never forces: git refuses a worktree with changes, and branches stay. `--json` removes nothing:
  it gives `candidates`, each with its `key`, `dir`, `notes` and whether it would be `picked`, and `failed`.
- `today` prints the queue's [today](#today) view, and with `--json` gives `since`, the start of
  yesterday, and `inProgress`, `upNext` and `done`: rows with a `key`, `kind`, `title`, `repo` and
  `url`, and a dispatch in progress its `state`, a ticket its `status`, one done `what` ended it
  and `at` when, with the `dispatch` that `log` takes. It is there for a script that sums the day up. It reads Rex's sessions, the
  event log and Jira, for the default project's open tickets; when Jira doesn't answer, `upNext`
  is empty and stderr says why.
- `stats` prints the queue's [stats](#stats) view, and with `--json` gives `days`, `since`, `by`,
  `ticketsDone`, `prsMerged`, and `total` and each of `rows` (with its `name`, `title` and `repo`)
  as `in`, `out`, `cacheRead` and `cacheWrite` tokens, `cost` in dollars, `unpriced` tokens and
  `agentSeconds`.

## Agent hosts

An agent can run on another machine Rex reaches, so that agents don't load this one. No dispatch
goes to another machine until the [config](#config) names it under `hosts`: without that key
every agent runs here, and none of what follows applies. foreman here
stays the one that dispatches, keeps the state and shows the block; the host gets
the worktree, the agent's Rex session and a copy of foreman, whose `foreman host` commands do
the work there. Everything goes through Rex: `rex -S HOST` for sessions, `rex.exec.session` for
commands and `rex cp` for files. A command about an agent whose session is open there runs in
that session, in a block of its own that Rex hides and closes; others, such as a dispatch's
before its agent starts, run in a session called `foreman-host`, which is there only while
foreman uses it: it closes itself once 5 minutes pass with none of those (between 5 and 10 after
the last), one still running counting as use, and the next one opens it again. There is no SSH.

- `hosts` in the [config](#config) names each host by its Rex label (`rex hosts`) with the
  owners whose repos go there, by their origin's owner: `{"label": "vps", "owners": ["ricardsmf"]}`.
  A host named without `owners` gets only the dispatches that ask for it with `--host`.
  A ticket that ran before goes back to the host it ran on, so its unpushed commits aren't left
  on another machine; `--host` picks one, or `here`. Reviews, fixes of a PR, tasks with no repo
  and a dispatch with poteto-mode run on this machine.
- A host no dispatch is on is asked nothing: its sessions are listed only while the state has a
  dispatch there.
- A dispatch first checks the host's foreman (`foreman host version`, the SHA-256 of its
  executable) and copies the build kept here for the host's system and architecture
  (`uname -sm`: `foreman-linux-arm64`) there, to `~/.local/bin/foreman`, when it
  isn't that build. The repo is
  `~/<path under home>` there, as here; a host without it clones it from the repo's origin. Then the
  worktree is made as it would be here, on the host's own fetch, and the agent's evidence
  directory there emptied.
- The prompt names the host's paths: its worktree and its evidence directory, where the ticket's
  images are copied too. The repo's skills
  are read from the checkout here. The agent runs the host's `claude`, from its PATH, with no
  status line or MCP config of this machine's, and knows its dispatch by `FOREMAN_KEY`, which
  `foreman oracle` reads, since foreman there keeps no state. A Claude Code that Rex resumes once its
  server there restarts has lost the variable, so the worktree names its dispatch too, in
  `foreman-key` in git's directory for it.
- A host that doesn't answer leaves a new dispatch here, saying so, unless it was asked for by
  name or by the ticket having run there: then the dispatch fails.
- The agent's session is listed with this machine's, its ID as `HOST/ID`, and every call about it
  (`s`, `m`, `T`, capture, kill) goes to that host's server. `s` shows it in the Rex app
  connected here, which is a client of the host's server too, found there by its label. While a
  host doesn't answer a listing within 5 seconds, its agents' state is `unreachable` rather than
  closed; their row says `HOST unreachable`, and `enter` won't resume one, as it may still run there.
- The row says which host an agent is on. Its report and evidence are copied here from the host,
  as `foreman agents`, which the block polls, `report` and `wait` read them, while its session is open and once more after it closes; then the host isn't asked
  for them again unless the session reopens. When its report changes, its commits come too: the host bundles its branch since
  the dispatch, and the bundle is fetched into `refs/foreman/<key>` in the repo here, which links
  its PR as a worktree here would.
- `d` fetches its commits and shows them; what it hasn't committed stays on the host. `r` runs
  codiff on this machine and refuses, as `--review` does. Review threads for it are copied into its
  evidence directory on the host.
- Cleanup leaves a host's dispatches alone, the queue's and `^x`'s. `foreman cleanup KEY`
  removes one: its commits are fetched here first, then its worktree is removed on the host,
  never with `--force`, its branch deleted only at the head it had, and its session closed.

A host needs Rex, git, Claude Code signed in, and `~/.local/bin` on the PATH of its Rex server's
sessions. Its git reaches the repos' origins by this machine's URLs; when it names the server
another way, an `insteadOf` maps one to the other, as on the VPS:
`git config --global --add url.forgejo:.insteadOf ssh://git@git.example.com:2222/`. The first agent in
a repo on a host stops at Claude Code's question whether to trust the folder: it is under **needs
you**, and the answer holds for that repo.

## Questions from agents

An agent on a ticket, a task or a PR to fix is told to ask me in its report: when
it needs an answer to go on, it puts the question there, under a `## Question` heading, with the choices it sees and the one it
would take, and stops. The answer goes to it as a message, with `f` or `foreman reply`, and
starts its next turn.

- Stopped, the agent is done to Rex, so its row comes under **review** with its report, as any
  finished agent's does, and comes back there after `x` when the question is another one; `foreman wait` returns with exit 0 and the report's first line.
- A question the agent asks in its pane, as Claude Code's own question menu, is a prompt like
  any other: the agent is blocked, under **needs you** (see [Answering a prompt](#answering-a-prompt)).
- What `m` and `T` in the queue type into an agent's pane goes in the [event log](#state), and the
  current dispatch's are listed under **Messages** after its report.

## Reviews

- The PR view lists open PRs in the GitHub repos checked out under `~/work/code`, or the
  [config](#config)'s `prRoots`, from `gh` (its own
  sign-in), leaving out bots'. They load when their view shows. PRs that request your review come first, then
  yours.
- Your PRs show their review state (`in review`, `approved`, `changes`, `threads`, `conflict`,
  `draft`) and CI (`✓` passed, `✗` failed, `●` running). `threads` is an open review thread someone
  else had the last word in. Red means something needs you; green means approved with CI done.
  Reading one lists its failing and running checks.
- A repo may hold a PR back with a commit status that fails until it has its reviews:
  `reviewCheck` in the [config](#config) names it, and mine is `review-tier`. It stands for the
  reviews, not for CI: while it fails or is pending the PR is `in review`, whatever GitHub's own
  rule says, and once it passes the PR is `approved`. `ignoreChecks` are left out of CI
  altogether, as the job that posts that status is: its earlier runs stay on the commit, failed
  or cancelled.
- The review worktree is `<repo>-pr-<n>`, detached at the PR head. Dispatching again moves it to
  the current head, unless it has uncommitted changes.
- The agent gets the PR description, its file list, the Jira ticket named in the title or branch,
  and your extra context. It is told to report findings without editing, committing or posting
  anything to GitHub or Jira.

### Drafting a review

A PR that asks for your review, or your team's, is in the [queue](#queue) under **Reviews you owe**. `>` on
it, or `foreman dispatch --pr PR --draft`, starts a review whose agent leaves what it found on the PR
as a pending review of yours: only you see it on GitHub, and you edit and submit it there. Nothing
starts one by itself.

- The agent writes the review to `review.json` beside its report, a body and comments on lines, and
  runs `foreman draft-review`, which posts it with no verdict. foreman has no command that submits or
  approves one, and refuses an agent that wasn't dispatched with `--draft`.
- GitHub refuses a whole review for one comment on a line the diff doesn't show, so foreman moves
  those into the body.
- GitHub takes one pending review a person on a PR. With one of yours there already nothing is posted,
  and the agent's report says so.
- While the agent works, or has a report to read, its own row stands for the PR. After that the PR reads
  `draft to submit`, and `>` opens the draft. Submitting takes the PR off the queue, as GitHub no
  longer asks for your review; asked again, it is back as one with no draft.

### Fixing a PR

`fix it` on the PR's dispatch form, or `foreman dispatch --pr REPO#N --fix`, starts an agent that
fixes the PR on its own branch instead of reviewing it: its review comments, or what the extra
context names.

- Its key is `fix:<repo>#<n>`, so a review of the same PR keeps its own session, report and queue
  row. The session is `fix-<repo>-<n>-<title>`; `--title` names it and the queue row in place of
  the PR's title. The PR's row shows the review's `◆`, else the fix's, and `s` follows it.
- The worktree is the one that already has the PR's head branch checked out, a ticket's or one
  made by hand, whatever it holds; else `<repo>-fix-<n>` on the local branch of that name, as is,
  or on a new one tracking `origin/<head>`. A branch without an upstream gets `origin/<head>`.
- A PR from a fork is refused: its branch isn't on origin.
- The agent gets the PR description and file list, its reviews with a comment, its unresolved
  review threads (inline comments with their replies; resolved ones are counted, not shown), its
  conversation, the Jira ticket named in the title or branch, and your context. It is told to
  commit on the branch on top of the PR's commits; its report says what it did about each comment.
- On a PR of yours whose head branch is its own, the fix finishes the job: once the build, tests and
  linters that cover the change are green, the agent pushes the branch (a plain `git push`, never
  with force), replies on each review thread it addressed with what changed or why it left the
  code as it is, resolves the threads it fixed, and updates the PR description where the change
  makes it wrong. With a check still red it commits, doesn't push, reply or resolve, and says in
  its report which and why. It still asks first, in its report, before it changes the Jira ticket,
  posts to Slack or touches production data.
- On someone else's PR, or one whose head branch is shared (`main`, `master`, `develop`,
  `release/*`, `hotfix/*` and the like), it leaves pushing, replying to and resolving comments,
  and the PR and ticket, to you. A review of a PR stays read-only, and a ticket's or a task's agent
  still doesn't push or open its PR, but where [`draftPrs`](#from-a-ticket-to-a-draft-pr) lets it.
- In the queue, `enter` on one of your PRs goes to its fix agent when there is one, before the
  ticket's.

### A PR that conflicts

`m` on a PR of yours that conflicts with its base, in the queue, has an agent merge the base in.

- It goes to the agent on the PR's branch: the one fixing the PR, else its ticket's, while its
  worktree is on that branch. The ask is typed into its pane, and a closed agent is resumed on
  it. An agent that waits on a prompt is told nothing, since the prompt would take the text as
  its answer: answer it first.
- With no agent on the branch, the dispatch form opens on the PR with `fix it` on and
  the ask as its context, and `enter` dispatches the fix.
- The ask is to merge `origin/<base>`, not to rebase, which would need a push with force; to
  take the base's side where the conflict is with commits the base already has under another
  commit (a PR this one was stacked on, squash-merged); then to build, run the tests and linters
  that cover the files that conflicted, commit the merge, and say in its report what conflicted
  and how each was resolved.
- On a branch of its own, as a [fix](#fixing-a-pr) decides, the agent pushes the merge (plainly)
  once those checks are green, and the PR stops conflicting. With one red, or on a shared branch,
  it doesn't push, so the PR conflicts until you do; its row comes back under **review** once it
  has written that report, the merge commit not yet in the PR.

### A PR with review threads

`T` on a PR of yours with review threads to answer (`threads`), in the queue, has an agent address
them.

- It goes to the agent on the PR's branch, as `m` does: the one fixing the PR, else its ticket's,
  while its worktree is on that branch; a closed agent is resumed, and one that waits on a prompt is
  told nothing.
- The PR's reviews, unresolved threads and conversation, as a fix's prompt has them, are written
  to `threads.md` beside the agent's report, and the agent is told to read it, address each
  unresolved thread and each review comment that asks for a change, commit, and say in its report
  what it did about each.
- On a branch of its own it then publishes as a [fix](#fixing-a-pr) does once its checks are
  green: pushes plainly, replies on the threads it addressed, resolves those it fixed, and
  corrects the PR description. On a shared branch, or with a check red, it doesn't push, reply or
  resolve.
- With no agent on the branch, the dispatch form opens on the PR with `fix it` on, and
  `enter` dispatches the fix, which works from the threads.

### Syncing a stack

`foreman stack sync PR` carries a change to a PR up the PRs of mine stacked on it, as I would by
hand: after a review fix or a conflict fix on the bottom one, each PR on top merges the one under
it and is pushed.

```
foreman stack sync [--repo NAME] [--dry-run] PR     # PR: 1634, #1634 or reports-app#1634
```

- The stack is the one the queue shows (`stackOrder`): my open PRs, each on the one whose branch
  its base is. The sync goes from PR up: PR itself, then each PR stacked on it, directly or not,
  after the one it is on. The PRs under PR, others' PRs on it and other stacks are left alone. A
  number open in two repos needs `--repo`.
- It fetches origin, then for each PR merges `origin/<base>`, the base GitHub has for it, into its
  branch with a merge commit (`--no-ff`) and pushes the branch plainly: never a rebase, never a
  force. Once the PR under it is squash-merged, GitHub moves it onto develop, so it merges
  develop. A base gone from origin stops the sync there.
- A PR whose branch already has its base, and has no commits origin hasn't, is up to date. Commits
  on the local branch that origin hasn't, an agent's fix say, are pushed with it; a local branch
  behind origin's is fast-forwarded first, and one that has parted from origin's stops the sync.
- The merge runs in the worktree that has the branch checked out, a dispatch's or one made by hand,
  only while it has no uncommitted changes to tracked files; with changes, the sync stops there and
  names it. A branch no worktree has is merged in a temporary worktree, removed after: on the
  local branch when there is one, else detached at origin's.
- A merge that conflicts is aborted and stops the sync, nothing pushed. The summary names the files
  and how to hand the PR to an agent: `m` on its row in the queue, once GitHub marks it
  conflicting, or the `foreman dispatch --pr REPO#N --fix` command it prints, with the same ask as
  its extra context. Nothing is dispatched by itself.
- `--dry-run` says what each PR would take (a merge, with what would conflict, from
  `git merge-tree`; a push of local commits; where) and changes nothing. A PR over one that would
  be pushed would merge it then.
- It ends with a line per PR: `up to date`, `merged BASE, pushed OLD..NEW`, `stopped: why` or
  `not reached`, and exits 1 when it stopped.

### Reviewing work before its PR

Outside the repos where a ticket [ends in a draft PR](#from-a-ticket-to-a-draft-pr), an agent commits on its
branch and stops there, so its work has no PR to review yet. Two ways to
review it first:

- `r` on its row in the queue opens the diff `d` shows in codiff's terminal review
  (`codiff --tui`), in a pane split right of the agent's, and brings up the agent's session: from
  the commit its dispatch started on (`--branch`) to the working tree, so what it committed and
  what it hasn't, untracked files too. `--from-block` names the agent's pane, so codiff's `m`
  types your line comments into it as the agent's next prompt, without pressing enter. The agent
  has to be running for that: on a closed one `r` says to resume it with `enter` first. `codiff`
  is looked up on `PATH`; a failing `rex split` shows its first line on the block's last line.
- `foreman dispatch --review KEY` puts another agent on it: a read-only review of the commits
  KEY's agent made since its dispatch, so of at least one. KEY is a ticket's, a task's or a fix's
  dispatch. The reviewer is a task of the same repo, `task:<repo>-<n>`, titled `Review KEY: …`,
  in a worktree `<repo>-task-<n>` detached at the head of that work, so apart from the agent's
  own conversation. It gets the diff to read, the prompt the agent started with and its report,
  the Jira ticket when KEY is one, and your extra text. It reports findings and changes nothing.
  Its row stays until its session is closed and `^x` cleans it up, as a task's does.

## Queue

The queue lists every dispatched agent, whatever its state, every open PR of yours, by what
it waits on, and the PRs that ask for your review, grouped most urgent first. Within a group a repo's items sit together, and the
repo with the newest report comes first. The repo is the main checkout's directory name, so a
worktree counts as its repo.

**Your move** counts what waits on you; with nothing, it says `Nothing waits on you.` Each item of the
first two groups is two lines: its key with what it waits on, its oracles and its age, then its title. So
are the agents at work, under **Agents at work**: the title, then the key, what the agent says it is
doing and its oracles. The rest is a line each, quieter: under **Reviews you owe** those PRs, which **Your
move** doesn't count, under **Waiting on others** the PRs, under **At
rest** the idle and closed agents.

1. **needs you**: agents that wait on a prompt or failed (`●` red); then your PRs with failed CI (the
   row names the check, `✗ Tests (2/4) +1`), changes requested, a review thread to answer or a
   conflict (`✗`).
2. **review**: agents that finished with a report you haven't marked reviewed (`✓`), newest first. A marked
   one comes back when its report states another outcome, in its first line, or [asks](#questions-from-agents)
   something else; an agent that rewrites the rest of its report, as one asked to push does, stays put. An agent whose worktree is on
   the head commit of an open PR of yours isn't among them: its work is in the PR to review, so
   its row reads `in #1395` and sits under idle or closed, until a commit there isn't pushed yet or it asks
   something. The row says `has a question`, else the [stage](#stages), `built` or `checked`; then your approved PRs whose CI
   passed or has no checks (`✓`), ready to merge. One stacked on another open PR of yours isn't
   yours to merge yet: it waits, `approved, after #1366`. So is a draft of yours whose agent is done with it,
   `draft to mark ready`. A PR that waits on others comes here when someone else
   comments on it or reviews it, `new: ana approved`, bots aside, until `x` or `o` on its row,
   or until you answer on the PR or push to it.
3. **owed**: others' PRs that ask for your review by name or through a team (`○`), the one that asked
   longest ago first, drafts aside. The row says who asks and how long ago, or `draft to submit` once an
   agent [drafted the review](#drafting-a-review). `x` leaves one out until your review is asked for
   again; it stays among the PRs.
4. **working**: agents still working (`●` yellow). The row says what the agent reports doing, when it does (Claude Code names its current
   step over OSC 7501), rather than `working`.
5. **waiting**: your PRs that wait on someone else (`○`), so every PR you have open is somewhere
   in the queue. The row says on what: its reviews (what the review check says is missing,
   `needs 2 approvals, has 0`, less the commit it names; without one, who was asked, `with ana +2`, or `no
   reviewer asked`), `CI running`, the PR under it, `draft`, or the agent that is on its failed CI. A ticket's PRs sit together and a
   stack runs from its bottom up, by the branch each merges into. The age is how long it has been open
   for review: since it was made, or last taken out of draft.
6. **idle**: agents whose session is open with nothing new for you (`○`), reviewed or without a report.
7. **closed**: agents whose session is closed (`◇`), folded into one row that counts them (`▸ 8
   closed`); `c`, or `enter` on that row, lists them, and `c` folds them again. They stay until `K` drops them from the queue or `^x` cleans up
   their worktree, and the block's upkeep drops one whose ticket is Done or whose PR is merged or closed,
   each time the tickets load (a task stays: nothing outside says it's done). One whose PR ended
   but whose worktree [stayed](#cleaning-up) isn't dropped: its row reads `worktree kept: why`
   until that is dealt with. A dropped agent shows
   again if its session reopens. `enter` resumes one: a new session in its worktree runs the dispatched agent with `--continue`, which
   picks the newest conversation in that directory, so without a worktree it may be another one.

An agent is found by the session ID recorded at dispatch, else by a session whose label still starts
with its key (`fld-1704`, `review-reports-app-1185`), whose ID is then recorded. Its state is its
own pane's: the one Rex made at dispatch, recorded with the session, so a shell or a fork of its
conversation split beside it doesn't speak for it, and replies and key presses go to that pane. A
session with no recorded pane gets its oldest pane whose program reports a status.

What the selected row holds is what a blocked agent's pane asks, a finished one's
[report](#reports-and-evidence) with its oracles and messages, or else the end of its screen; for a PR,
what `gh pr view` prints.

### Stages

A ticket's, a task's or a fix's change goes through stages on its way to main, and is at the last one whose
check it passed. The reading pane shows them all, the row the one it is at, and `>`, or `foreman next`,
does the one thing the next takes:

| Stage | Once | `>` |
| --- | --- | --- |
| **to scope** | a ticket is dispatched to be [scoped first](#scoping-a-ticket) | approves the scope, and the agent builds it |
| **scoped** | its scope is approved, or the dispatch asked for none | nothing: `f` tells the agent more |
| **built** | its branch has commits made since the dispatch | has the agent run its [oracles](#oracles) |
| **checked** | every oracle is green on what is committed | has the agent push and open a draft PR; with a PR open already, push to it |
| **PR** | a draft PR of yours holds the work | twice, marks it ready for review |
| **in review** | that PR is out of draft | has the agent fix its CI, merge its base in or answer its review, whichever it waits on; approved, opens it for you to merge |
| **merged** | the PR is merged, or the ticket is Done | twice, removes the worktree (`foreman cleanup`); nothing when the row says why it was [kept](#cleaning-up): that is yours to look at first |
| **on main** | the merge has reached the repo's main branch | the same |

- A PR holds the work while its head is the commit the agent has reached. With one still to push, the
  change is back at built or checked.
- An agent is asked for a draft PR only in the repos [`draftPrs`](#config) names, where a ticket's
  [goes there by itself](#from-a-ticket-to-a-draft-pr). Marking it ready and merging stay yours.
- `>` does nothing while the agent works, waits on a prompt or, past its scope, [asks you something](#questions-from-agents),
  and with a PR that waits on others.
- `>` goes by GitHub as it is then. If the row's step is no longer the next one, or is now for another PR or
  another scope, it says so and does nothing.
- **on main** is `main`, else `master`, else the repo's default branch: a PR into `develop` is merged first
  and on main with the release. The block asks GitHub each time it loads the PRs, for 30 days after a merge.
  foreman can't see deploys, so it doesn't say what is in production.
- A PR closed without merging leaves its change **dropped**, until it is opened again. A review, and a task with no repo, have no stage.

### Today

Three lists, which `foreman today` prints too:

- **progress**: the dispatches with something still going on: an agent whose session is open, or
  one that left a report to read or a question. A row says what its row in the queue says. A
  dispatch whose own PR merged, or whose ticket is Done, has left the list whatever its session
  shows. One whose PR was closed without merging is still to do, unless its ticket is Done.
- **up next**: your tickets no agent was dispatched on, in the tickets' order, among the
  default project's. A ticket whose status has `blocked`,
  `review`, `testing` or `staging` in it isn't listed: its work can't start, or is past starting.
- **done**: what got done since the start of yesterday, newest first: a dispatched ticket that
  reached Done, and a PR of yours merged, the one a ticket's or a task's agent opened or the one a
  fix was dispatched on, or that merge reached main. One dispatch is one row, `reports-app#1415 merged, ticket done, on main`. A
  review's PR merging is someone else's work, and isn't listed.

`enter` goes to an agent's session as it does in the queue, opens the dispatch form on a
ticket up next, and opens a done row's ticket or PR in a browser beside the block; `o` opens any
row's. The detail of a dispatch is its timeline: every event the
[log](#state) has of it.

What got done is read from the event log, so it outlives the cleanup of its worktree. foreman
learns of it while it runs. A ticket is found Done each time the block loads the tickets: a
dispatched ticket the load leaves out, as a search for open tickets does once it is done, is
asked about. A PR is found merged when the block's load of open PRs no longer has it: GitHub is
then asked how it ended, and when. A ticket is logged as done at the time foreman finds it so, a
PR at the time it merged.

### Stats

What the agents foreman started used over today, the last 7 days or the last 30 (`←→`), a row
per dispatch or per repo (`g`), the costliest first. `foreman stats [--days N] [--by repo]` prints
the same. Over the rows are the totals, and how many tickets got done and PRs of yours merged in
those days, by the event log. A row's detail splits its tokens by kind.

- **Tokens** are read from the conversations Claude Code keeps under `~/.claude/projects` for the
  directory the agent worked in: each message's input,
  output, cache read and cache write tokens, its subagents' too, a message counted once however
  many conversations hold it. Nothing is recorded as it happens, so once a conversation's file is
  gone what it used is no longer counted.
- **Cost** is at Anthropic's API prices, whatever a subscription charges. Messages are priced by
  model, from the table in `internal/stats/stats.go`: a cache write
  costs 1.25 times the input price when it is kept five minutes and twice when kept an hour, and
  fast mode twice the lot. Tokens of a model the table lacks are counted and left out of the
  cost, which the row's detail says.
- **Agent time** is the time the agents worked: in each conversation, from each prompt to the
  last entry before the next one, so not the wait for you. A gap of more than 30 minutes between
  two entries, the machine asleep, isn't counted, nor a subagent's time, which its caller's
  covers.
- What a worktree's conversations hold goes to the dispatch that had started there last, by the
  log's `dispatched` events: a key dispatched again is still one row, and what the directory held
  before its first dispatch isn't counted. A dispatch without a worktree is left out: its
  directory is the repo's main checkout, shared with whatever else you run there.

### Ports

foreman knows the ports an agent's session listens on, while a program there has one open: the dev server the agent started and left running, or one you started
in a shell split beside it. So what the agent built can be opened as it runs in its worktree.

- `p` opens it in a browser [beside the block](#pages-beside-the-block). With several, each `p` opens the next, lowest first.
  `foreman agents` prints them, and `--json` names the program that holds each.
- They are every pane's in the session, one entry a port number: a server on both `127.0.0.1`
  and `::1` is one. One bound to a single other address is opened there instead of `localhost`.
- The port Claude Code itself listens on isn't one of them: it answers a browser `not found`.
- Every port is opened as `http`, whatever speaks on it; the program's name is there to tell a
  dev server from a debugger's port.
- Rex lists the ports of programs still attached to the terminal, so a server that detached as a
  daemon isn't among them, and it looks for new ones about once a second while terminals are
  busy. It takes Rex 0.1.0-preview.20; an older server lists none.

### Answering a prompt

An agent that reports `blocked` waits on a permission prompt or a menu. Reading its row shows what its
pane asks, read again on every poll; and `y` presses `enter` there, `n` presses `esc`: in Claude Code's
permission prompt, the highlighted "Yes" and a cancel.

- The key is pressed only while the whole prompt is in view and the pane still shows it: the block keeps
  the [seen token](#reading-and-steering-agents) of the pane it read and reads the pane again before
  pressing. A prompt answered meanwhile, or replaced by the next one, gets nothing, and the pane
  is read again.
- They are keys in the pane, not answers: on a menu, `enter` picks whatever is highlighted. Read
  the prompt first; `enter` on the row goes to the session for anything else.
- An agent that says it waits on a question or a sign-in (`kind=question`, `kind=auth` in its
  status) isn't a yes or no: `y` and `n` do nothing there. One that names
  no kind is taken as a permission prompt.
- These keys do it, here and on [the needs you strip](#the-needs-you-strip), and so does one command,
  `foreman answer --seen TOKEN KEY yes|no`, for an answer from outside Rex: `yes` is `y` and `no` is `n`.
  It refuses, pressing nothing, when the pane no longer matches the token, when the agent is
  closed, working or otherwise not blocked, and on a question or a sign-in. It can't tell
  whether you saw the whole prompt: the token covers the pane's last 12 non-blank lines, so read a taller one
  to its top, with `foreman screen --lines 0` if need be.
- `foreman answer` refuses to run for a dispatched agent, so that none approves its own prompt or
  another's with it: when `FOREMAN_KEY` is set, or `REX_BLOCK` is a dispatched agent's recorded pane.
  A shell of yours in a worktree isn't refused. This is a guardrail, not a security boundary: a
  process can unset those variables, or call `rex send-key` itself.

### Reports and evidence

Each dispatch tells the agent to write `report.md` and its evidence to
`~/.local/state/foreman/evidence/<key>/`, outside every repo: screenshots per acceptance criterion
and a short video of a flow (agent-browser) for web UI, `rex capture` dumps for terminal UI, the
commands and their output otherwise. They are for you only; the agent is told never to commit,
attach or link them. A new dispatch empties the directory, and cleaning up a worktree removes it.

`v` in the queue shows them on one page: the videos (with controls, paused), then the screenshots
(each links to the full file), then the `.txt` captures inlined, each under its file name, in one
column that fits the pane. Each press writes the page again, to `.evidence.html` in the same
directory; the hidden name keeps it out of the evidence counts and away from what the agent
writes. With nothing to show, `v` says so and writes nothing.

The page opens [beside the block](#pages-beside-the-block). Outside Rex, or without
`terminal-browser` on `PATH`, `foreman evidence` opens the screenshots and videos in their default apps (Preview,
the video player) instead; captures alone have nothing to open.

### Oracles

An agent on a task or a ticket names an oracle for its change, a check that shows it done, and
is told to see it red before it changes code. foreman runs those that are commands:

```
foreman oracle run "login test" -- pnpm vitest run login
foreman oracle run --stays-green "lint" -- pnpm lint
foreman oracle claim "looks like the design" green "compared at 1280 px"
```

- `run` runs the command where the agent calls it, shows what it prints and exits as it did. 0 is green,
  anything else red. A command that can't start records nothing.
- Both record the code the worktree held, what isn't committed yet included. Once the branch holds other code,
  merged in or committed, the result is **stale**: neither green nor red until it is run again. A
  file that was never committed makes no difference.
- `claim` is for a check that is no command, and the oracle is marked as claimed.
- The agent's row counts them, `3/5 green, 1 claimed, 1 never red, 1 stale`: those whose last run is
  green, of all it recorded, then of the green ones those it only claims and those never red.
- One never recorded red could not fail before the change, so it may have been written to fit it. Another
  command under the same name counts as never red, and a red only claimed doesn't count for a command.
  `--stays-green` is for the one nothing can make red
  first, as the check a refactor must keep, which isn't counted so. The command tells the agent
  when the green it records was never red.
- They are listed under the report, each with its last result, its command and the note it came with.
- The runs are kept in `oracles.jsonl` beside the report, a line each, so a new dispatch starts
  with none. A name is one oracle whatever its case.
- Claude Code runs `foreman oracle claim` without a permission prompt. `run` starts any command, so it asks
  as that command would.

### Pages beside the block

What foreman opens, it opens in `terminal-browser`, in the Rex tab the block is in: the ticket or PR of
`o`, the PR of the queue's `enter` when no agent is on it, the port of `p` and the evidence page of
`v`.

- The page opens in a new tab of the browser already open in the block's Rex tab, or else in one
  split right of its pane.
- Outside Rex, or without `terminal-browser` on `PATH`, a ticket, a PR or a port opens in the
  system browser, as [pages open](#where-it-runs) on that machine.
- `terminal-browser` keeps its own sign-ins, apart from the system browser's: GitHub and Jira
  each ask once there.
- The sign-in of [Jira access](#jira-access) opens in the system browser.
- foreman makes the split itself and starts the browser in it only once Rex has sized the pane.
  Rex creates a pane at a placeholder 80x24 and sizes it seconds later; a browser started at
  once takes the jump in cell height for a font change and zooms the page by the ratio, a zoom
  Chromium then keeps for the page. The wait has no limit, since a pane still at the placeholder
  is one no Rex app shows: the browser starts when one does. The pane says it is waiting only
  once the wait passes two seconds. A pane whose real size is exactly
  80x24 never starts it. A page that already kept a wrong zoom keeps it until `ctrl+0` in the
  browser.

### An agent's status line

A dispatched Claude Code shows a line of foreman's under its prompt, so what waits elsewhere is
seen from inside an agent's session:

```
FLD-1704 · #1395 conflicts with develop · elsewhere 2 need you, 1 to review
```

- It names the dispatch; its [stage](#stages), while no PR holds its work; the open PR of yours on the branch its worktree is on, with what that
  PR's row in the queue says, red when it needs you and green when it is ready to merge or
  someone wrote on it; then how many other items sit under **needs you** and **review**; the reviews
  you owe aren't counted. Its own
  row and its PR's aren't counted: the session shows those.
- The dispatch passes `--settings '{"statusLine":…}'`, which outranks a status line of your own
  settings in that session, and has Claude Code run `foreman statusline` after each turn and
  every 10 seconds.
- The command calls neither Rex nor GitHub. It reads the dispatch from `state.json`, by the pane
  it runs in (`REX_BLOCK`), else by the directory Claude Code started in, and the rest from
  `glance.json` beside it, which the [block](#the-block) rewrites when its queue
  changes. With none open, the line is the dispatch alone.
- An agent dispatched before this has no line until the queue resumes it.

## Cleaning up

A PR's worktree goes by itself once the PR is merged or closed: each time the block loads the open
PRs, every five minutes, each dispatch whose PR is no longer
among them is checked with GitHub. The PR is a fix's or a review's own, or the one a ticket's or a
task's agent opened; dispatches sharing a directory, a fix in its ticket's worktree, go together.
Its worktree goes only when all of these hold; otherwise it stays, and its queue row, `^x` and
`foreman cleanup` say why (`kept: uncommitted changes`):

- it is a worktree foreman made, `<repo>-<key>`, `-pr-<n>`, `-fix-<n>` or `-task-<n>` beside
  its main checkout, and not the checkout itself (a dispatch without a worktree is left alone);
- it is on the PR's head branch, or for a review detached;
- it has no uncommitted changes to tracked files and no untracked files git doesn't ignore;
- it has no commits that neither origin's branches nor the PR's last head on GitHub have;
- no agent of its dispatches is working or waiting on a prompt, as Rex reports it. When Rex
  can't be read, nothing goes.

It goes with `git worktree remove`, never `--force`, its reports and evidence with it, and the
finished agent's Rex session is closed, as `^x` does. The branch is deleted only when its tip is
the PR's head on GitHub, so nothing is lost; otherwise it stays, and a ticket's next dispatch goes
back to it. The block's last line names what went and, once each, what stayed and why. Nothing runs in
the background: with no [block](#the-block) open, nothing is removed until one
loads the PRs again.

`^x` lists the dispatches whose ticket is Done, whose PR is merged or closed (a ticket's or a
task's own PR too), or whose task's session is closed. Those with
uncommitted changes, a working agent or a worktree kept as above start unticked. `enter` runs `git worktree remove` on the
ticked ones (never `--force`, so changes stop it); branches and their commits stay, and the
reports, evidence and the agent's Rex session go.

- A task has nothing outside to say it's done: it is listed once its agent's session is closed.
  One with no repo is listed as `no repo: its scratch directory`, which goes whatever it holds.
- A dispatch that ran without a worktree is listed as `checkout stays`: only its record, reports and
  session go.
- A dispatch whose worktree was removed by hand is listed as `worktree gone`: its record, reports and
  session go.
- Dispatches that share a worktree, as a fix in its ticket's, start ticked only when each of them is
  ready to go; one that isn't is named in the others' notes.
- A dispatch on an [agent host](#agent-hosts) is never listed: `foreman cleanup KEY` removes it.
- A ticket or PR that couldn't be read (Jira or `gh` failed) is reported on the block's last line, not
  taken as still open.

## Rex blocks

[Foreman's block](#the-block) has a smaller one beside it, and both are written in Lua.

### The needs you strip

**Foreman: Needs You** (`com.ricardsmf.needsyou.strip`) is a few lines beside whatever you work on:
the agents under **needs you** in the queue, and under them what the selected one's pane asks.

```
rex block new --split below --ratio 25 com.ricardsmf.needsyou.strip
```

- `↑`/`↓` or `j`/`k` select, and `^r` reads the agents again.
- `y` presses `enter` and `n` presses `esc` in the pane of an agent that waits on a prompt, as
  [in the queue](#answering-a-prompt), and only while the pane still shows what the strip does. The
  whole prompt has to be on the strip, long lines wrapped: with part of it out of sight they press
  nothing and say so. A prompt takes the rows of the other agents when it needs them.
- `r` replies to any other agent, through `foreman reply --seen`. A prompt takes no reply: the text
  would land in its menu.
- `enter` goes to the agent's session, in the app the strip is in. For an agent on an
  [agent host](#agent-hosts) it says to open it from the queue.
- It runs `foreman agents --json` within a second or so of a status, a port, a pane or a session changing on
  this Rex server, and every 5 seconds besides, while the block is open.

### Block types in Lua

The strip is `rex/needs_you.lua` and foreman's block `rex/foreman_queue.lua`, with its board in
`rex/foreman_board.lua`, today and the stats in `rex/foreman_day.lua` and its menus in
`rex/foreman_menu.lua`, over what they share in `rex/foreman_agents.lua`. `rex/foreman.lua` declares
both where the server runs block types in Lua and `~/.local/bin/foreman` has what they ask of it. Rex
calls that API experimental and doesn't document it yet. What it took to find out:

- Rex names a block's creator by its type's name up to the last dot, and refuses a creator another
  plugin has. A block already open is found by its type's name, so neither changes.
- A block runs one handler at a time, timers included, so a key waits for whatever `rex.exec` is in
  progress, and `rex.exec.start`'s command ends with the handler that started it. Foreman's
  block runs its loads in a process group of their own, which write to
  `~/.local/state/foreman/blocks/<block>/`, and a timer collects them.
- A block type's own `on` table gets the events of the block's session alone; `rex.on`, as the module loads,
  hears every session's, since 1.1.0-preview.3. A plugin runs those handlers, and the functions it gives
  `rex.after`, one at a time, so one that waits holds up the rest, and a reload stops what they run. So
  `rex/foreman_agents.lua` only counts the events, each block's timer looks at whether the count grew, and
  the loads stay jobs of their own.
- A Lua block has no program status, so its session shows no foreman badge in the session picker.
- `rex.exec` can wait inside `pcall` since 1.1.0-preview.4, and not before.
- A key handler has no client for `rex.client.queue`, and a block can't call its own methods, `size`
  among them. The blocks look up the client that owns them with `rex.session.list_blocks{}`, which
  with no session named lists the block's own, and ask it with `client.perform`.
- A block open across a `rex config reload` runs the new code, but keeps the list of methods it was made
  with: one added since is refused until the block is opened anew.
- Rex restarts a Lua plugin when its own module changes, not one that module requires: after an edit
  to another file of `rex/`, `touch` `rex/foreman_queue.lua`, and `rex/needs_you.lua` for
  `rex/foreman_agents.lua`, before `rex config reload`.
- `self:input` takes a `title` and the `text` it starts with, and gives one line. More is written in
  an editor `rex split --wait` runs on a file.

## Config

`~/.config/foreman/config.json` overrides the defaults, all optional; an unknown key is an error:

```json
{
  "site": "https://bloqit.atlassian.net",
  "cloudId": "1eb9eb54-74a9-4d94-8eb1-a1a7696be552",
  "defaultProject": "FLD",
  "branchPrefix": "rf/",
  "reviewCheck": "review-tier",
  "ignoreChecks": ["post review-tier status"],
  "draftPrs": ["reports-app"],
  "hosts": [{"label": "vps", "owners": ["ricardsmf"]}],
  "roots": ["~/work/code", "~/projects"],
  "prRoots": ["~/work/code"]
}
```

`reviewCheck` and `ignoreChecks` say which of a PR's checks aren't CI; see [Reviews](#reviews).
`"reviewCheck": ""` and `"ignoreChecks": []` turn that off. `draftPrs` are the repos, by their checkout's directory
name, whose agents may push their branch and open a draft PR of it: a ticket's [by itself](#from-a-ticket-to-a-draft-pr), a task's when `>` [asks](#stages). `reports-app` by default, `[]` for none. `hosts` are the
[agent hosts](#agent-hosts), none by default: every agent then runs on this machine. `roots` are
the directories whose checkouts are the repos, `~/work/code` and `~/projects` by default, and
`prRoots` those of them whose checkouts' PRs the block lists, `~/work/code` by default.

## State

- State (repo per project, last agent per repo, dispatched tickets, PRs and tasks with their sessions, titles and the effort asked for, the agent host of each that runs on one with its branch, repo here and evidence directory there, each session's agent pane, the last task number per repo, queue items
  marked reviewed, the branch each cleaned-up ticket's worktree was on, why a finished PR's
  worktree was kept) is in
  `~/.local/state/foreman/state.json`, written atomically. foreman's commands (`dispatch`, `cleanup`…) all write it,
  so each write holds `state.json.lock`. An unreadable
  file is moved to `state.json.corrupt` rather than overwritten.
- `~/.local/state/foreman/glance.json` is what [an agent's status line](#an-agents-status-line)
  reads of the queue: the keys under **needs you** and **review**, and for each dispatch its stage and the PR on
  its branch with what it waits on. `agents --upkeep` writes it, with the time, `at`; one two
  minutes old is read as none. `prs.json` beside it has the open PRs as `agents --prs --upkeep` last loaded
  them, for the glances in between and for `agents --last-prs`, which the block lists every 5 seconds.
- What happens in each dispatch is appended to `~/.local/state/foreman/events.jsonl`, one JSON
  line per event, which nothing rewrites or removes: a cleanup or the key's next dispatch keeps it.

  ```json
  {"at":"2026-11-22T12:06:28.877Z","key":"FLD-1","dispatch":"20261122T120628.877Z","by":"me","kind":"reply","text":"merge develop into #7"}
  ```

  `dispatch` is the dispatch's id, the time it started, which tells apart the runs of a key
  dispatched more than once. `by` is `agent`, `me` or `foreman`, for what foreman saw itself.
  `kind` is one of:
  - `dispatched`, with `title`, `agent`, `dir` (where the agent works), `repo` (its main checkout)
    and `startedFrom`.
  - `reply`, what `m`, `T` or `>` typed into its pane: what the report lists under **Messages**.
  - `reported` the first time the queue sees its `report.md`, and
    `report-rewritten` each time it changes after; `at` is the report's time and `text` its first
    line.
  - `pr-opened` when the queue loads a PR of mine on a ticket's or task's worktree branch, `text`
    being its key and URL; `pr-merged` or `pr-closed` once that PR is no longer among the open
    ones, `text` being its key and `at` the time GitHub gives.
  - `ticket-done` when the block finds a dispatched ticket Done, each time the tickets load; and
    for a review or a fix, whose key is its PR's, `pr-merged` or `pr-closed` when it finds
    the dispatch over (in `^x`, as it drops finished agents from the queue, or as the queue
    removes its worktree).
  - `on-main` once the merge of a PR of mine is on its repo's main branch, `text` being the PR's key. The first
    load to look for them dates those it finds as their merge.
  - `review-drafted`, a review's agent left its findings on the PR, `text` being the pending review's page.
  - `cleaned-up`, with the reason `^x` gave, `merged` or `closed` by `foreman` when the queue
    removed the worktree itself, or `worktree gone`.

  Each change is logged once, whichever process sees it first: the dispatch's record in
  `state.json` keeps its `id`, the time of the report logged (`reported`), the PR logged (`pr`),
  how that PR ended (`prEnded`), whether its merge is on main (`onMain`) and how the dispatch did (`ended`), whether its scope waits on me (`scoping`),
  whether it was told to open a draft PR (`opensPr`), when it drafted a review (`draftedAt`),
  and the commit whose failed CI its agent was last told of (`ciAsked`), with how often in a row (`ciAsks`). Each append holds a lock on the file, so lines
  from foreman's commands and the queue never interleave.

## Development

`go test ./...` covers the pure logic and the worktree branch choice against throwaway git repos.

The block runs `~/.local/bin/foreman` for each read, so it has the new code as soon as
`go build -o ~/.local/bin/foreman .` has installed it. When an install goes with a change to `rex/`,
install first, then `rex config reload`.

The code is `main.go`, which reads the command line, over the packages in `internal/`, one a
folder. Each package's `doc.go` says what it holds, and each file's first comment what the file
holds. A package imports only packages below it here:

- `cli`: the commands.
- `today`: what is in progress, up next and done.
- `cleanup`: removing the dispatches whose work is over.
- `dispatch`: starting an agent on a ticket, a task, a PR or a review of an agent's work, and what
  its prompt says.
- `stats`: what the agents used.
- `queue`: the queue's items, what an agent's pane shows, and the glance its status line reads.
- `place`: where a dispatch's agent runs, this machine or an agent host.
- `eventlog`, `agents`, `evidence`: the event log, the agents a dispatch starts, and an agent's
  report, evidence and oracles.
- `browser`, `rex`, `github`, `git`, `jira`, `state`, `config`: terminal-browser, Rex, gh, the
  repos and worktrees, Jira, `state.json` and `config.json`.
- `tui`, `platform`, `paths`, `shell`: the look of what is printed, the operating system, where things are kept, and
  running a command.

Tests sit beside their package. What several packages' tests share is in `testkit`, and each fake
is in a `*test` package under the one it fakes (`rex/rextest`, `jira/jiratest`, …). Every test
package's `TestMain` calls `testkit.Main`, which gives the run a state file of its own and keeps it from
signing in to Jira.

Every call to Rex goes through `rex.Client`; `rexCLI` (`internal/rex/cli.go`, and `hosts_cli.go`
for an agent host) is the only code that runs `rex`, and the tests put `rextest`'s fake in its
place. The fake runs an [agent host](#agent-hosts)'s `foreman host` commands in the test's own
process, on its own paths, in `cli`, whose `fakeHost` hands it `RunHost`.

Two seams keep the rest of the code from knowing where it runs:

- `place.Place` (`internal/place/place.go`) is the machine a dispatch's agent runs on: `Here`, this one,
  or `onHost` (`hosts_place.go`), an agent host. Dispatching, the queue and the commands ask a
  dispatch's place (`place.Of`) for whatever another machine does differently: making the
  worktree, starting and resuming the agent, where its commits are, its diff, handing it a file.
  Another kind of place is another implementation of `place.Place`. All there is about agent
  hosts is in `internal/place/hosts*.go`, rex's `hosts*.go` and cli's `host.go`.
- `internal/platform` has what differs by operating system: opening a page or a file, and a
  notification.

The suite passes on Linux as on macOS. From a Mac, a container runs it on a copy of the tree:

```
docker run --rm -v "$PWD":/src:ro golang:1.27 sh -c 'cp -r /src /work && cd /work &&
  git config --global user.name t && git config --global user.email t@example.com && go test -race ./...'
```

An agent host gets the build of foreman kept here for its system and architecture; build them
beside this machine's, and the next dispatch to the host copies its one there:

```
go build -o ~/.local/bin/foreman . && \
  GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o ~/.local/share/foreman/foreman-linux-arm64 . && \
  GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o ~/.local/share/foreman/foreman-linux-amd64 .
```

Every session foreman starts asks `rex whoami` for its session and sets `REX_SESSION` before it
runs its command: Rex gives a pane `REX_BLOCK` alone, and with both a program in the pane can name
it, to show its Rex status or go to it.

The files in `rex/` run inside Rex, not in foreman. `go test` covers them as well:
`internal/cli/lua_test.go`, `needs_you_test.go` and `foreman_queue_test.go` run them in gopher-lua, the Lua Rex embeds, against a stand-in
for the `rex` table, with `foreman repos` answered by the command itself. To try a change in Rex before reloading the
config, `rex do rex/foreman.lua --action foreman_task`: the prompts show in the app, and a task
that is answered is really dispatched. `rex config reload` loads the file for the key.
