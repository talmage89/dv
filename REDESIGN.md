# dv redesign

The spec and the plan for dv's interface redesign and multi-repository contexts. This file lives on
the redesign branch; whether it survives the release is the owner's call. Only the managing agent edits
it. Everyone else reads it, and records their own decisions in their completion notes.

Precedence: this spec, then the mockup (an interactive page kept outside the repository; text renders
of its screens accompany each agent's brief), then the existing code's conventions. Where the spec is
silent the mockup shows intent. Where both are silent on something a user would notice, it is a
question, not a judgment call.

## Spec

### Home screen

- **A fixed frame.** The context name and pool counts sit on the top line. Messages and background
  activity share the second-to-last line, and key hints sit on the last line. Filtering or scrolling
  the list never moves them. Counts shorten for narrow terminals: `12 checked out · 7 free · 1 parked ·
  2 deleted on origin`, then `12 out · 7 free · 1 parked · 2 gone`, then `7 free`.
- **Search and list focus.** The search line is focused on open. Esc in the search clears it and moves
  focus to the list. In the list, `j` and `k` move, `/` searches again, and esc or `q` quits. `/`
  focuses the search only from the list; inside the search it types a slash, because branch names
  contain slashes. Ctrl+C quits from anywhere.
- **Lowercase commands in the list.** Once focus leaves the search, lowercase letters run commands too,
  such as `p` to park. `j`, `k` and `q` keep moving and quitting, so jump stays on `J`. While you type
  in the search, letters only type.
- **Jump mode.** `J` clears the search and the selection and turns the hint row into a list of places:
  `e` empty, a free worktree detached at the base ref; `m` main, the main worktree; and any place you
  add, such as `r` release for a free worktree at `origin/release`. The header shows `› jump`, and the
  preview shows where each place would land. One more key goes there; esc goes back. Each place is a
  worktree that meets a condition, either the main worktree or a free one at a ref, so config lists a
  place as a key, a label, and `main`, `base` or a ref. Place keys work in either case.
- **A preview pane.** It sits to the right of the list at 110 columns and wider, and below it from 72
  columns; below 72 it shrinks to the three detail lines dv shows today. Below the list and at 96
  columns or more it splits into two columns. It has no key: config sets its layout (`auto`, `right`,
  `below`, `off`) and turns each section on or off. The sections are status, sessions, commits (ahead
  of the base), files (changed against the merge base, with line counts) and command (the output of a
  configurable command, default `git log --graph --oneline -8 $DV_BRANCH`, run with the `DV_*`
  variables). All five are on by default; long ones shorten to fit the height. The preview is computed
  in the background a beat after the cursor stops and cached by commit, so moving through the list never
  waits on git.
- **Color in the preview.** Line counts are green for additions and red for removals, with a git-style
  `+`/`-` bar. Commit hashes are yellow, as in `git log`, and the count of commits ahead of the base is
  green. These are ANSI colors, so they follow the terminal's theme.
- **Ordered hints.** Related actions sit next to each other, evenly spaced, with no visual grouping:
  `/ search` (list focus only), `N new` (only once you have typed), `J jump`, `P park` (`unpark` on a
  parked branch), `D detach` (checked-out branches only), `S sweep`, `X exec`, `C contexts`, `esc quit`
  (list focus only), `? help`. Enter is not hinted. Config and the action log stay off the row and are
  listed under `?`. When the row is too narrow, hints drop by priority, and `? help` always stays.
- **Silver.** A new selection palette runs gray to white on dark terminals and gray to black on light
  ones. Every palette adapts its lightness to the terminal background. Silver is one more choice; tide
  stays the default.
- **Old keys.** `M`, `W` and `Z` show a message saying where their actions moved.

### Actions

- **Actions land at once.** Park, detach, remove, checkout and scale change the screen the moment you
  press the key, and git finishes the work in the background. A spinner and a verb (`parking`) mark
  the row while its work runs, and the message line names the work. If it fails, the row goes back where
  it was and the message line says why. Checkout moves the row at once, but dv can only exit into the
  worktree once git has finished.
- **Confirm only when something is at stake.** `D` detaches at once when the worktree is clean and no
  session runs in it. Otherwise it names what is at stake and asks: `y` goes ahead and discards
  uncommitted changes, `s` stashes them first, `n` cancels. A running session ends up on the base ref,
  because detaching moves the worktree there. Park follows the same rule, since parking is a detach
  that keeps the branch listed. `R` removes a branch at once in the same way, unless that would lose
  commits that exist only on the branch, uncommitted changes, or a session's place, in which case it
  asks. A stash's commit is recorded in the action log.
- **Detach, park and remove.** Detach frees the worktree but keeps the branch, so it can be checked out
  again later. Park is a detach that keeps the branch listed on the home screen. Remove deletes the
  branch from the clone (git's `branch -D`), freeing its worktree first when it is checked out.
- **Exec.** `X` runs one command in every worktree, replacing run on `R`. `dv run` becomes `dv exec`,
  with `run` kept as an alias. Commands still see `DV_WORKTREE`, `DV_BRANCH`, `DV_MAIN` and `DV_ROOT`.
- **Pool size** moves into config as its first row, with a preview of the worktrees it would add or
  remove. `dv scale` stays on the command line.
- **The action log.** dv appends every action to `~/.config/dv/contexts/<name>/actions.log` as a line of
  JSON, outside the repository. Each line records the time, the action, the branch, the commit the
  branch pointed at, the worktree, and any stash dv made, so a deleted branch can be restored at that
  commit after its name is gone. `L` lists the log newest first and shows each entry's undo command;
  `u` runs it (check the branch out again, restore a branch at its commit, apply a stash again). dv only
  writes the log locally and sends it nowhere. Park marks stay in git (`branch.<name>.dvparked`), which
  deletes them along with the branch.

### Sweep

`S` opens the sweep screen, which fetches and finds candidates by itself. Clean candidates are chosen
and swept one after another, each with today's spinner and then `✓`, or `×` on failure. Candidates with
uncommitted changes, a running session or a park mark stay unchosen (`○`) until you choose them: space
chooses one, `a` chooses all, and enter sweeps the chosen ones. A chosen branch's changes are discarded
unless `s` marks them to be stashed; the row and the hint say which. Once nothing is left to choose,
the screen closes itself three seconds after the work finishes, with a countdown; while anything waits
for a choice it stays open. Leaving the screen does not stop a sweep: the activity line says
`sweeping`, and a summary message appears at the end.

### Contexts

Each repository dv manages is a context. Every setting lives in one directory, so dv writes no settings
into a repository.

- **Where you stand picks the context.** dv opens a context from any worktree of its repository
  (matched by the shared `.git` directory), from a submodule in one that no context holds, and from
  its pool directory itself or a plain directory under it; when two pool directories hold the place,
  the deeper one wins. Where a git repository and a pool directory both hold it, the deeper of the two
  decides, and a repository whose top level is the pool directory counts as the deeper: a clone no
  context holds, sitting in a context's pool directory, is not a context, while a pool directory
  inside an enclosing repository, such as a home directory kept in git, still opens its context. With
  the nested template the pool directory holds the clone as well, so dv opens the context from that
  directory too. Inside the clone of a context whose settings file cannot be read, dv refuses and
  names that file.
- **Outside a context, the interface opens the picker.** It lists contexts most recently opened first,
  each with its pool directory, its counts (`12 checked out · 7 free`, read from `git worktree list`
  only) and when it was last opened. No session information. In a git repository that is not a context
  yet, the first row offers to set it up. Two more rows clone from a URL and set up a clone elsewhere
  on disk. `C` on the home screen opens the picker too, and esc goes back. `R` forgets a context after
  a prompt: dv deletes its settings and leaves its directories alone. Opening another context closes
  the interface and reopens it on the new one; a redraw is acceptable for now and is smoothed at the
  end of the effort.
- **The command line refuses outside a context.** It names the contexts it knows:
  `dv: not in a context. Run dv inside one, or pass --ctx with one of: my-project, docs-site`. `--ctx`
  takes a context's name or any path inside it, and `DEV_REPO` acts as a per-shell `--ctx`. `help`,
  `version`, `install`, `shell-init`, `init`, `clone` and `contexts` work anywhere; outside a context
  `dv config` shows only the settings for all contexts.
- **One settings directory.** Everything lives in `$XDG_CONFIG_HOME/dv`, else `~/.config/dv`, on every
  OS. `config` holds the settings for all contexts. `contexts/<name>/config` holds one context's
  settings and can override any of those; `contexts/<name>/env` holds its env suffix;
  `contexts/<name>/actions.log` its action log. `templates/<name>` holds your own templates, and
  `recent` records when each context was last opened. The config files use git's config syntax and dv
  reads and writes them with `git config --file`, so it needs no new parser. A context is named after
  its clone's directory.
- **Scopes.** Each context keeps its own worktree count, main clone, root, prefix, base, jump places,
  syncEnv, env suffix and syncClaude. User, emails, preview layout, sections and command, palette,
  template and runJobs apply to all contexts, and a context can override any of them. `DEV_ROOT` and
  `DEV_USER` still override for one shell.
- **The env suffix is a file.** `contexts/<name>/env` replaces the one-line `envLine` and holds as many
  lines as you need. dv appends it to every worktree's `.env`, with `{name}` replaced by the
  worktree's directory name. Enter on it in config opens `$EDITOR`, and dv comes back when the editor
  closes.
- **Setting up shows the result first.** The set-up screen asks for a template, a name for the pool
  directory and how many worktrees to start with (and the URL, or the clone's path, when it is not the
  current directory). As you type, it draws the directories as they will be, including any move and any
  directory that already exists, and says where dv will open the context from. Nothing changes on disk
  until enter. When the clone moves out from under your shell, dv changes into its new path.
- **Templates.** `beside` is today's layout: the clone stays where it is and the pool sits beside it.
  `nested`, the default, puts the clone and its worktrees in one pool directory. `main` is nested with
  the clone named `main`. Your own template is a file in `templates/` with `main`, `root` and `prefix`
  lines using `{pool}` and `{repo}`. A template only fills a new context's first settings.
- **From the command line.** `dv init [<dir>] [--template <name>] [--pool <name>] [--worktrees <n>]
  [--yes]` sets up an existing clone, and `dv clone <url>` takes the same flags. When the template moves
  the clone, both print the plan and ask first; `--yes` skips the question. `dv contexts` lists the
  contexts, most recently opened first; `dv contexts forget <name>` forgets one.

### Upgrading

- **Automatic, once.** The first run of the new version finds `[dev]` in `~/.gitconfig` and no
  settings directory, and writes the new files. It registers the stored repository as a context named
  after its clone, keeps its root and prefix exactly as they were (writing derived defaults explicitly),
  moves nothing on disk, and prints a notice of at most two lines (what it wrote, and the cleanup command), plus one naming any settings it could not place.
- **Nothing old is deleted.** dv leaves `[dev]` in `~/.gitconfig` and ignores it from then on, so an
  older dv still works after a downgrade. The notice gives `git config --global --remove-section dev`.
- **Old pools are found without asking.** With no stored repository, running dv inside a clone whose
  worktrees follow the old layout (`<clone>-worktrees/<prefix>N`) registers it as a beside context
  instead of offering set-up.
- **The same files come out.** The one-line `envLine` becomes the env file, and every worktree's `.env`
  comes out byte for byte the same, so sync neither rewrites nor flags any of them.
- **Old names keep working.** `DEV_REPO`, `DEV_ROOT` and `DEV_USER` as above. `dv run` runs exec. In
  `overrides.conf`, `home.run` and `home.delete` map to their new names with a note in the log, and
  removed actions say where they went. `dv config repo` explains contexts, and `dv config envLine
  <value>` writes the env file.

### Keymap, config and release

- Rebound: `home.park` from `Z` to `P`; `home.config` from `C` to `O`.
- Renamed: `home.run` on `R` becomes `home.exec` on `X`; `home.delete` on `X` becomes `home.remove` on
  `R`.
- New: `home.search` (`/`), `home.quit` (`q`), `home.jump` (`J`), `home.contexts` (`C`), list movement
  on `j` and `k`, `log.undo` (`u`), `modal.stash` and `list.stash` (`s`), and actions for the picker
  and the set-up screen. The keys inside jump mode come from config.
- Removed from home: `home.scale`, `home.main` and `home.fresh`. Main and fresh become the default jump
  places; one action, `home.moved`, binds M, W and Z to a message saying where they went.
- Also renamed or removed during delivery: every `run.*` action is now `exec.*`; the `scale.*` actions
  went with the scale screen; `log.clear` went with the session log. Old names in `overrides.conf` map
  to the new ones, or warn where they went.
- New settings: `previewLayout` (default `auto`), `previewSections` (default all five),
  `previewCommand`, `jump` (one place per line: a key, a label, and `main` or a ref; defaults
  `e empty base` and `m main main`), `template` (default `nested`). `palette` gains `silver`.
  `envLine` becomes the env file.
- Breaking changes, all in one release: esc in the search no longer quits; park, remove, run, scale and
  config move to new keys; main and fresh move into jump mode; sweep starts without a review step; a
  stored repository no longer applies from every directory; settings move to the settings directory,
  copied from `~/.gitconfig` on first run; `envLine` becomes a file. The release is a `feat!:` (a minor
  bump while dv is 0.x) whose body lists each change.

### Speed

Separate from the redesign, done in the finishing phase:

- Pass `-c core.untrackedCache=true` on dv's `git status` calls, which fills git's untracked cache in
  each worktree's index without changing repository config.
- Check a branch out into the free worktree whose HEAD is nearest it, rather than the lowest-numbered
  one.

## Plan

Three phases. At most two agents write at once, each in its own worktree on its own branch off the
redesign branch, and each lane runs one agent at a time. The managing agent merges lanes into the
redesign branch. Nothing reaches `main` until the owner approves the release candidate.

| Phase | Lane | Todo groups | Owns |
|---|---|---|---|
| 1 | Settings | 2, 3 | `internal/config`, context registry and resolution, env suffix and env sync, the action log store, exec history location, migration, the CLI's repository loading and `dv config` storage, interim set-up wiring, `internal/testrepo` isolation |
| 1 | Building blocks | 1, 5 | the agent runtime port and Claude adapter, sessions' runtime name, the action runner in `internal/tui/app.go`, stash and detach-to-base in `internal/pool`, all of `keymap/` (including renamed-action mapping for overrides), the interface's `Result` seam for opening the picker |
| 2 | Around home | 4, 9, 10 | `internal/cli`, templates and the set-up engine, the picker and set-up screens, startup routing and the reopen loop, the config screen and its pool size row |
| 2 | Inside home | 6, 7, 8 | `home.go`, the frame, header, message line and hints in `app.go`, the help sheet, preview data, jump mode, palettes, action wiring and prompts, the log screen, the exec screen, sweep |
| 3 | Finish | 11, 12 | speed, smoothing the context switch, README, full verification, migration rehearsal, release notes |

The owner reviews phase 1's contracts (settings scopes, the context type and resolution, the action log
API, the runtime port, the action runner, the keymap) before phase 2 starts, and the release candidate
before anything merges.

## Todo

Lanes: S settings, B building blocks, A around home, H inside home, F finish.

1. Foundations
   - [x] B: agent runtime port in `pool` (name, installed, sessions per worktree), Claude as the first adapter, a registry for more
   - [x] B: sessions carry their runtime's name through snapshot, cache and the home column
   - [x] B: action runner: change the model at once, run git in the background, track several actions, roll back and report on failure
   - [x] B: stash support: `git stash push -u` with a dv message, returning the stash commit
   - [x] B: free a worktree by detaching it at the base ref, so a running session keeps a valid directory
2. Settings and contexts
   - [x] S: settings store in the settings directory, git config syntax through `git config --file`
   - [x] S: two scopes; a context's value overrides the shared one; environment variables still win
   - [x] S: context registry (`contexts/<name>/config`): add, forget, list
   - [x] S: `recent` file: touched on open, read for most-recent-first order
   - [x] S: resolution from the working directory: any worktree of a registered repository, or under its pool directory; deepest wins
   - [x] S: `--ctx <name|path>` resolution, and `DEV_REPO` as its per-shell form
   - [x] S: env suffix file: any number of lines, `{name}` replaced, exactly one trailing newline
   - [x] S: env sync's staleness check compares against the newer of the shared source and the suffix file
   - [x] S: action log store: one JSON line per action (time, action, branch, commit, worktree, stash), read newest first
   - [x] S: exec history per context
3. Migration
   - [x] S: detect an old setup: `dev.*` in the global git config and no settings directory config
   - [x] S: register `dev.repo` as a context named after the clone, with root and prefix written explicitly
   - [x] S: split old keys into context and shared scopes; `envLine` into the env file
   - [x] S: leave `[dev]` in place and ignored; print one notice with the cleanup command
   - [x] S: with no `dev.repo`, register a clone whose worktrees follow the old `<clone>-worktrees/<prefix>N` layout as beside
   - [x] B: `overrides.conf`: `home.run` → `home.exec`, `home.delete` → `home.remove` with a log note; removed actions say where they went
   - [x] S: `dv config repo` explains contexts; `dv config envLine <value>` writes the env file
   - [x] S: tests from beside and nested fixtures; `.env` output byte-identical after migration
4. Command line
   - [x] A: refuse outside a context with the list of contexts; the commands that work anywhere
   - [x] A: templates: built-in nested, beside, main; user templates with validation that names file and line
   - [x] A: `template` setting, default nested
   - [x] A: set-up engine in `pool`: plan, then move the clone, `git worktree repair`, create the pool, add worktrees, register, touch recent
   - [x] A: `dv init [<dir>] [--template] [--pool] [--worktrees] [--yes]`
   - [x] A: `dv clone <url>` with the same flags
   - [x] A: `dv contexts` and `dv contexts forget <name>`
   - [x] A: `dv exec`, keeping `run` as an alias
   - [x] A: `dv config` shows both scopes, writes each key to its scope, `--local` overrides a shared key for this context, `dv config env` opens `$EDITOR`
   - [x] A: `dv log`: the action log, newest first
   - [x] A: usage text
5. Keymap
   - [x] B: rebind park Z→P and config C→O
   - [x] B: rename `home.run` → `home.exec` (X), `home.delete` → `home.remove` (R)
   - [x] B: add `home.search`, `home.quit`, `home.jump`, `home.contexts`, list movement j/k, `log.undo`, `modal.stash`, `list.stash`
   - [x] B: remove `home.fresh`, `home.main`, `home.scale`
   - [x] B: picker actions (open, forget, back) and set-up actions (next and previous field, change, submit, cancel)
   - [x] B: lowercase commands in list focus: a lowercase letter runs its uppercase binding unless the list binds it
   - [x] B: jump place keys match in either case
6. Home screen
   - [x] H: fixed frame with shortening counts; message and hint lines pinned to the bottom
   - [x] H: focus model (search, list, esc, q, /, "press / to search")
   - [x] H: hint row order and priorities; `? help` never drops
   - [x] H: preview layout and `previewLayout`
   - [x] H: preview sections and `previewSections`; shortening; two columns below at ≥96
   - [x] H: preview data: commits ahead, files with line counts, `previewCommand` with `DV_*`
   - [x] H: preview computed in the background after the cursor settles, cached by commit
   - [x] H: preview colors
   - [x] H: jump mode
   - [x] H: jump to a ref (free worktree detached at the ref) and to main
   - [x] H: silver palette; every palette adapts to the terminal background
   - [x] H: help sheet regrouped: search, list, go to, branch, pool, app
   - [x] H: old keys M, W, Z say where they moved
7. Actions
   - [x] H: row spinner and verb; message line; rollback with the reason
   - [x] H: checkout lands at once; exit after git finishes
   - [x] H: detach with the stake rule and the y/s/n prompt
   - [x] H: park and unpark with the same rule, including branches not checked out
   - [x] H: remove with the stake rule and the stash option
   - [x] A: pool size as config's first row with the add/remove preview; scale screen leaves home
   - [x] H: run screen becomes the exec screen
   - [x] H: every action writes the log
   - [x] H: log screen: newest first, undo command, `u` runs it
8. Sweep
   - [x] H: fetch and candidates on open
   - [x] H: clean candidates swept in turn with spinner, ✓ or ×
   - [x] H: the rest unchosen; space, s, a, enter
   - [x] H: closes 3 s after the work ends with a countdown, only when nothing is left to choose
   - [x] H: leaving does not stop it; activity line and summary
9. Contexts in the interface
   - [x] A: startup routing: home inside a context, the picker outside, the picker with set-up first in an unregistered git repository; retire `setup.go`
   - [x] A: picker rows, detail lines, forget with a prompt, esc back or quit
   - [x] A: `C` opens the picker; opening another context reopens the interface on it
   - [x] A: set-up screen: fields, live directory tree, validation, detection line, shell-move note
   - [x] A: set-up runs with progress, registers, and the picker shows it
10. Config screen
    - [x] A: two scope sections with their file paths
    - [x] A: context rows: worktrees, main clone, root, prefix, base, jump places, syncEnv, env suffix, syncClaude
    - [x] A: jump place editing: edit, add, remove
    - [x] A: shared rows: user, emails, preview layout, sections and command, palette, template, runJobs
    - [x] A: env suffix opens `$EDITOR` with the interface suspended; sync reruns after
11. Speed
    - [x] F: `-c core.untrackedCache=true` on dv's status calls
    - [x] F: check out into the free worktree whose HEAD is nearest the branch
12. Finish
    - [x] F: smooth the context switch so it does not redraw from scratch
    - [x] F: README: contexts, init, clone, templates, settings directory, env file, keys, upgrade notes, screen example
    - [x] F: every new key and command on every surface
    - [x] F: full tests; gofmt, vet, `make test`, golangci-lint
    - [x] F: migration rehearsal on a sandboxed copy of a real older setup
    - [x] F: release commit message listing each breaking change and the migration
    - [ ] F: merge to `main` without REDESIGN.md or any other implementation-only markdown

## Decisions

Rulings and judgment calls made during delivery, newest last.

- 2026-11-28, owner: silver is an option; tide stays the default.
- 2026-11-28, owner: lowercase letters run commands in list focus, not while searching.
- 2026-11-28, owner: the action log moves to the settings directory; park marks stay in git.
- 2026-11-28, owner: opening another context may redraw for now; smooth it in the finishing phase.
- 2026-11-28, owner: no commits reach `main` until the owner approves the release candidate.
- 2026-11-28, owner: the branch may be pushed so CI runs golangci-lint.
- 2026-11-28, owner: REDESIGN.md and any other implementation-only markdown stay on this branch and never reach `main` or a release.
- 2026-11-28, phase 1: settings files use git config syntax with one `[dv]` section in both files and today's key names; a context's clone is the `main` key; jump places are a multi-valued `jump` key.
- 2026-11-28, phase 1: `envSource` is per context (its default follows the context's root). The worktree count is not stored; it is the number of pooled worktrees on disk.
- 2026-11-28, phase 1: resolution picks the deepest match; at equal depth a repository match beats a pool match; `DEV_ROOT` changes the pool of the context dv is in, never which context that is; a selector names a context before it names a path.
- 2026-11-28, phase 1: the upgrade copies `[dev]` once (into `older-pools` for clones found later), writes root, prefix, syncEnv and syncClaude explicitly and base and envSource only when `[dev]` set them, and dates the env suffix 1970 so the first sync never overwrites a hand-edited `.env`. Older pools are found wherever dv stands in an unregistered clone with the old layout. A forgotten repository is remembered and never registered again unless set-up or `dv init` is asked to. The notice is at most two lines, plus one naming settings left behind.
- 2026-11-28, phase 1: while any context file is unreadable, nothing new is registered; that context is left out with a warning naming its file.
- 2026-11-28, phase 1: the action log records `by` (sweep or scale) and has kinds for a worktree scale added or removed.
- 2026-11-28, phase 1: one keymap action, `home.moved`, binds M, W and Z to one message saying where main, fresh and park went. Remove's verb and message are `removing` and `Removed <branch>`. The runJobs setting's label is "Exec parallelism" (Go name `KeyRunJobs`).
- 2026-11-28, phase 1: discarding removes only files untracked under the branch's own ignore rules that are still untracked after the worktree moves, never through a symlink and never a directory; a file the branch ignores but the base tracks takes the base's copy, and copy says so.
- 2026-11-28, phase 1: quitting while git works keeps the interface drawing and says what it waits for; a second ctrl+c cancels that work and a third closes the interface; failures that arrive after it closes print on stderr. Cancelling git sends SIGTERM and kills after two seconds.
- 2026-11-28, phase 1: undoing a cancelled action runs to completion, and puts stashed changes back only into a clean worktree.
- 2026-11-28, owner: the repository dv stands in wins over a pool-directory match; a clone that is not a context is never acted on as the surrounding pool's context. A broken context file is named, never fallen through. Refined by the managing agent the same day: the deeper of the repository's top level and the pool directory decides, so a pool inside an enclosing repository (a home directory kept in git) still opens its context.
- 2026-11-28, owner: phase 2 runs a trimmed chain: architecture and clean in one pass, high effort except assessment, one assessment and fix, a second assessment only where a fix touches discard, stash or remove.
- 2026-11-29, managing agent: clone refuses only inside a context's repository, worktrees or pool directory; inside another working tree it warns and proceeds, as git clone does, so a home directory kept in git keeps working.
