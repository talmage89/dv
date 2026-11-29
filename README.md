# dv

A full-screen manager for pools of git worktrees, one pool for each repository
you work in.

Keeping several long-lived branches checked out side by side avoids the cost
of switching branches in one clone: reinstalling dependencies, restarting dev
servers, per-branch databases. dv treats those worktrees as an anonymous pool.
You ask for a branch, and dv finds it or checks it out into a free worktree.
Directory names never matter, so worktrees are never repacked and a
long-running session stays in its directory.

```
  dv  my-project                           6 checked out · 2 free · 1 parked · 1 deleted on origin

  / search, or paste a branch and press enter

  ›   1m   busy    alex/checkout-retry-backoff
     53m   waiting alex/settings-page-redesign
     21h *         alex/flaky-upload-test
      2d           alex/faster-search-index
      3d           alex/fix-login-redirect  gone
      4d           sam/release-notes

                   parked
     13d           alex/2026-09-11-orm-upgrade-spike

  ────────────────────────────────────────────────────────────────────────────────────────────────
  alex/checkout-retry-backoff                       commits · 4 ahead of main
  dev-7 · clean · pushed                              36360ef fix: retry checkout on a transie… 1m
  4 ahead, 0 behind main · active 04:58               0d9df8b test: cover the retry ceiling    11m
                                                      bca7c8f feat: back off between checkout… 21m
  sessions                                            1 more
    claude  checkout-retry busy
                                                    files · 1 changed against main  +74 −0
                                                      …ex-checkout-retry-backoff.go +74 −0  ++++++

  J jump   P park   D detach   S sweep   X exec   C contexts   ? help
```

## Install

dv needs git 2.41 or later. Releases include binaries for macOS and Linux on
amd64 and arm64. This installs the latest one to `~/.local/bin`, which must be
on your `PATH`. Run it again to upgrade:

```bash
os=$(uname -s | tr A-Z a-z); arch=$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
mkdir -p ~/.local/bin
curl -fsSL "https://github.com/talmage89/dv/releases/latest/download/dv_${os}_${arch}.tar.gz" \
  | tar -xz -C ~/.local/bin dv
dv install --write    # adds eval "$(command dv shell-init)" to your shell rc
```

macOS quarantines a binary downloaded through a browser; clear it with
`xattr -d com.apple.quarantine dv`. The
[releases page](https://github.com/talmage89/dv/releases) lists every version
with checksums.

To build from source instead (Go 1.25 or later), which is also how custom
[key bindings](#key-bindings) are compiled in:

```bash
git clone https://github.com/talmage89/dv.git
cd dv
make install          # builds ~/.local/bin/dv (PREFIX=… to change)
dv install --write
```

The shell integration lets dv change your shell's directory. A program cannot
do that itself, so dv writes the target to a file and the `dv` shell function
changes into it. `dv install` without `--write` says whether the integration
is installed and prints the line to add to `~/.zshrc` or `~/.bashrc`.

Upgrading from a dv that kept its settings in `~/.gitconfig`? Read
[Upgrading from an older dv](#upgrading-from-an-older-dv).

## Contexts

Each repository dv manages is a context: a main clone, a pool directory that
holds its pooled worktrees, and its own settings. A context is named after its
clone's directory as it was before set-up (a clone in `~/.dotfiles` becomes
`dotfiles`), even when a template renames the clone, as `main` does, and no two
contexts share a name or a pool directory.

### Where you stand picks the context

dv opens a context from:

- any worktree of its repository, the main clone or a pooled worktree;
- a submodule inside one of those that no context holds itself;
- its pool directory, or a plain directory under it.

When several could apply, the deeper one decides. A git repository wins over a
pool directory at the same depth, so a clone that is not a context stays
outside every context even when it sits inside a pool directory. A pool
directory inside an enclosing repository, such as a home directory kept in
git, still opens its context.

Outside every context, `dv` opens the [picker](#the-picker-and-set-up), and
the other commands refuse and name the contexts they know:

```
dv: not in a context. Run dv inside one, or pass --ctx with one of: my-project, docs-site
```

`--ctx <name|path>` picks a context by its name or by any path inside it, before
or after the command (`dv --ctx my-project ls`, `dv ls --ctx ~/code/my-project-worktrees`).
`DEV_REPO` does the same for a whole shell. `help`, `version`, `install`,
`shell-init`, `init`, `clone` and `contexts` work anywhere and take no `--ctx`.

### Setting one up

Run `dv` inside a clone that is not a context yet and the picker offers to set
it up. From the command line:

```bash
cd ~/code/my-project && dv init     # set up the clone you stand in
dv clone git@example.com:alex/my-project.git    # clone into this directory, then set it up
```

Both show the plan first: the directories as they will be, and where dv will
open the context from. When the template moves the clone, they ask before
moving it; `--yes` skips the question. When the clone moves out from under
your shell, or was just cloned, dv changes into its new place, which needs the
shell integration.

### Templates

A template decides where a new context's clone and pool directory go:

| Template | Layout |
|---|---|
| `nested` (the default) | one pool directory holds the clone and its worktrees: `<pool>/my-project`, `<pool>/dev-1`, … |
| `beside` | the clone stays where it is, and the pool directory sits beside it: `my-project`, `<pool>/dev-1`, … |
| `main` | nested, with the clone named `main`: `<pool>/main`, `<pool>/dev-1`, … |

```
nested                         beside                         main
my-project-worktrees/          my-project/                    my-project-worktrees/
  my-project/   the clone      my-project-worktrees/            main/       the clone
  dev-1/                         dev-1/                         dev-1/
  dev-2/                         dev-2/                         dev-2/
```

The `template` setting picks the one set-up offers first. A template only fills
a new context's first settings (its main clone, root and prefix); changing
templates later moves nothing.

Your own templates are files in `templates/` in the
[settings directory](#the-settings-directory), named after the template. Each
has `main` and `root` lines, and optionally `prefix` (default `dev-`). Paths are
relative to the directory the clone sits in, and may use `{pool}`, the pool
name set-up asks for, and `{repo}`, the clone's directory name:

```
# ~/.config/dv/templates/wt: the clone and its worktrees in one directory, the worktrees in wt/
main    {pool}/{repo}
root    {pool}/wt
prefix  w
```

A template file with a mistake is left out, and dv names the file and line.

### What set-up refuses

Set-up changes nothing on disk until you confirm, and refuses rather than half
finishing: when the destination already exists, when a session runs in the
clone it would move, inside a submodule, from a linked worktree of a clone made
with `--separate-git-dir`, while one of the clone's worktrees is missing from
disk, or while a worktree outside the clone has initialized submodules. Each
refusal says how to recover. A move runs `git worktree repair`, so worktrees the
clone already had follow it; if moving the clone back after a failure fails
too, dv prints the exact repair command.

## The picker and set-up

`dv` outside a context, or `C` on the home screen, opens the picker. Opened
with `C`, it sits over home: the open context goes on working underneath, and
`esc` goes back to it. Opening another context waits for the open one's running
actions to end, as quitting does, and says what it waits for.

```
  dv  ›  contexts                                                                       2 contexts

  contexts, most recently opened first

  ›  docs-site      ~/code/web                    0 checked out · 3 free     now
     my-project     ~/code/my-project-worktrees   6 checked out · 2 free     now

     + clone a repository from a URL
     + set up a clone already on disk

      main clone ~/code/web/docs-site  ·  template nested  ·  base origin/main
      dv opens docs-site from anywhere under ~/code/web.

  ↑↓ move   enter open   R forget   esc back
```

Each context shows its pool directory, its counts and when it was last opened.
Inside a clone that is not a context yet, the first row offers to set it up.
Opened from a context's home, the picker clones beside that context's pool
directory; elsewhere, into the directory dv runs in, never inside a context's
repository or pool, and with a warning on the set-up screen when that
directory is inside another git working tree.
Opening another context shows its home in the same interface. `R` forgets a
context after asking, and its hint shows only on a context's row, so a picker
with no contexts offers none: dv deletes the context's settings, env suffix,
action log and exec history, and leaves its clone, worktrees and pool directory
as they are. dv never registers a
forgotten repository again unless you set it up again.

The set-up screen asks for the clone's path (or the URL), a template, a name for
the pool directory and how many worktrees to start with. The name starts as the
one `dv init` and `dv clone` use, the repository's name plus `-worktrees`, and
you can change it. As you type, it draws
the directories as they will be, marking what is new, what moves and what
already exists, and lists any problem under its field. Nothing changes on disk
until `enter`. The set-up then runs on the picker's row, and the context
appears there when it is done; `enter` on it then opens it.

```
  dv  ›  contexts  ›  set up

  Set up a clone that is already on disk as a context.         nothing changes on disk until enter

    clone       ~/code/docs-site
    template    nested   one pool directory holds the clone and its worktrees
  › pool name   web
    worktrees   3   to start with; config changes it later

  ~/code/
  ├─ web/            new · the pool directory
  │  ├─ docs-site/   the clone, moved from ~/code/docs-site
  │  ├─ dev-1/       new worktree, detached at origin/main
  │  ├─ dev-2/       new worktree
  │  └─ dev-3/       new worktree
  └─ …               everything else in ~/code stays as it is

  dv will open docs-site from anywhere under ~/code/web.
  dv moves the clone, then runs git worktree repair so any worktrees it already has follow it.

  ↑↓ field   ←→ change   enter set up   esc back
```

## The interface

`dv` with no arguments opens the home screen of the context you stand in. The
context and its counts sit on the top line, messages and background work on
the line above the hints, and the hints on the last line. Filtering or
scrolling never moves them. On narrow terminals the counts shorten
(`6 out · 2 free · 1 parked · 1 gone`, then `2 free`) and hints drop, though
`? help` always stays.

The list shows checked-out branches, most recently worked on first, then
parked branches. While you search, other local branches are listed too, and a
name that does not exist locally is offered as a fetch from origin. A pasted
branch name that matches exactly moves to the top, so pasting a name and
pressing `enter` opens that branch.

**Search and list.** The search has focus when dv opens, and letters type into
it while uppercase letters run commands. That is unambiguous because branch
names are lowercase, and a paste arrives as one event, so pasting never runs a
command. `esc` clears the search and moves focus to the list. There, `j` and
`k` move, `/` searches again, `esc` or `q` quits, and any other lowercase letter
runs its uppercase command, so `p` parks. Inside the search, `/` types a slash.

### Keys

| Key | |
|---|---|
| `enter` | open the selected branch, checking it out into a free worktree first if needed |
| `↑` `↓` | move (also `ctrl+p` `ctrl+n`, `ctrl+k` `ctrl+j`, `shift+tab` `tab`) |
| `pgup` `pgdn` | move a page |
| `esc` | in the search, clear it and go to the list; in the list, quit |
| `j` `k` | move, in the list |
| `/` | search again, from the list |
| `q` | quit, from the list |
| `N` | new branch from the base ref, named from the search |
| `J` | jump to a place: then `e` empty or `m` main, or a place you added |
| `P` | park, or unpark a parked branch |
| `D` | detach: free the worktree and keep the branch |
| `R` | remove the branch, freeing its worktree first |
| `Y` | copy the branch name |
| `S` | sweep |
| `X` | exec: run one command in every worktree |
| `C` | contexts: open the picker |
| `O` | config |
| `L` | the action log, with undo |
| `F` | fetch origin |
| `?` | every key for the current screen |
| `ctrl+c` | quit, from any screen |

`M`, `W` and `Z` say where their old actions went.

**Rows.** A red `*` marks uncommitted changes, and `gone` marks a branch whose
upstream was deleted on origin. When Claude Code is installed, a column before
the name says what the sessions in that worktree are doing: `waiting` for you,
`busy`, `idle`, or, for a background agent, `done`, `failed` or `stopped`. A
worktree with several sessions shows the one that most wants attention and
counts the rest (`busy +1`). While an action works on a row, a spinner and a
verb (`parking`) mark it.

**The preview** shows the selected branch: its status and worktree, its
sessions, its commits ahead of the base ref, the files it changed against the
merge base with line counts, and the output of a command. It sits right of the
list from 110 columns, below it from 72 columns (in two columns from 96), and
shrinks to three detail lines under 72. It is read in the background a moment
after the cursor stops and cached by commit, so moving through the list never
waits on git. The `previewLayout`, `previewSections` and `previewCommand`
settings shape it. The command runs in the branch's worktree, or in the main
worktree for a branch not checked out, and is stopped after 5 seconds. Colors
are ANSI colors, so they follow your terminal's theme.

**Jump mode.** `J` turns the hint row into a list of places, and the preview
shows where each would land. One more key goes there; `esc` goes back. The
default places are `e` empty, a free worktree detached at the base ref, and `m`
main, the main worktree. Add your own in config, such as `r` release for a free
worktree at `origin/release`. Place keys work in either case.

**The selected row** carries a slowly drifting gradient. Pick its colors with
the `palette` setting: `tide`, `ember`, `orchid`, `silver`, or `mono` for none.
Every palette adapts to light and dark terminals.

### Other screens

Each screen's hint row shows its main keys, and `?` lists them all on the screens with a list.

| Screen | Keys |
|---|---|
| Picker | `↑` `↓` move, `enter` open the context or set one up, `R` forget, `esc` or `q` back to the context you came from, or quit |
| Set-up | `↑` `↓` (also `tab` `shift+tab`, `ctrl+n` `ctrl+p`) field, `←` `→` change the template or the number of worktrees, `enter` set up, `esc` back |
| Prompt | `y` go ahead, `s` stash first where offered, `n` or `esc` cancel |
| Sweep | `↑` `↓` move, `space` choose, `a` choose all, `s` stash instead of discarding, `enter` sweep the chosen, `esc` leave |
| Log | `↑` `↓` `pgup` `pgdn` move, `u` undo, `s` sync, `f` force sync, `esc` back |
| Config | `↑` `↓` move, `←` `→` change, `space` turn on or off, `enter` edit or apply, `u` reset or remove a jump place, `esc` back |
| Exec, composing | `enter` run, `tab` every worktree or only main and checked-out branches, `↑` `↓` history, `esc` back |
| Exec, output | `↑` `↓` worktree, `pgup` `pgdn` scroll, `g` `G` top and bottom, `enter` zoom, `f` failures only, `r` rerun failed, `R` rerun all, `e` edit, `x` stop, `esc` back |
| New branch | `enter` create and open, `tab` switch between name and base, `esc` back |

### Key bindings

Every key on every screen is defined in
[`keymap/defaults.conf`](keymap/defaults.conf), one action per line. To change
one, copy its line into `keymap/overrides.conf` (gitignored), edit the keys,
and run `make install`. The hints, help sheets and messages follow your
bindings. Bind home commands to uppercase letters or `ctrl+` keys so they work
from the search and the list alike. `ctrl+c` always quits or stops and cannot
be rebound. An override line that names an unknown action, and a key bound to
two actions on one screen, are reported under the log (`L`).

## Behavior worth knowing

**Free worktrees.** A worktree is free when it is detached, has no uncommitted
changes, and has no session running in it. dv only checks a branch out into a
free worktree, choosing the one whose HEAD is nearest the branch so git rewrites
as few files as possible, and lowering the pool size only removes free
worktrees.

**Recency.** A branch's age is the latest of its commits, its reflog, checkouts
in its worktree, and Claude Code transcript activity in its worktree. Claude
activity counts only after the branch was checked out there, so a previous
occupant's sessions are not attributed to it.

**Actions land at once.** Park, detach, remove and checkout change the screen
the moment you press the key, and git finishes the work in the background.
Several actions can run together. If one fails, its row goes back where it was
and the message line says why. dv changes into a worktree only once git has
finished checking the branch out there. When an action takes the selected row
off the list, no row is selected, so no key acts on a neighbor, until you move.

**Detach, park and remove.** Detach frees the worktree by moving it to the base
ref, detached, and keeps the branch, so a session running there keeps a valid
directory. Park is a detach that keeps the branch listed on the home screen;
parking a branch that is not checked out only marks it, and checking a parked
branch out unparks it. Remove deletes the branch from the clone (as
`git branch -D` does), freeing its worktree first.

**Prompts and stash.** These act at once when nothing is at stake. Otherwise a
prompt names what is: `y` goes ahead and discards the uncommitted changes it
named, `s` stashes them first, `n` cancels. Remove also asks when the branch
holds commits nothing else has, counting them first, and confirming never loses
more than it said. A prompt that discards goes ahead only on `y`, never on
`enter`. A prompt, the sweep and the log ignore answers until half a second
passes with no key pressed, saying "not listening yet" meanwhile, so a word
typed quickly never answers one. A stash keeps untracked files too, carries a
`dv <action> from <worktree>` message, and is recorded in the action log.
Discarding keeps files the branch ignores, except where the base ref tracks the
same path, which takes the base ref's copy, and never deletes through a
symbolic link.

**The action log.** dv appends every action, from the interface and the command
line alike, to `contexts/<name>/actions.log` in the
[settings directory](#the-settings-directory), one line of JSON each: the time,
the action, the branch, the commit it pointed at, the worktree, and any stash
dv made. dv writes it locally and sends it nowhere. `L` lists it newest first
with each entry's undo, and `u` runs it: check the branch out again (in the
worktree it left, when that is free), restore a removed branch at its commit
with its upstream when origin still has it, or apply a stash again, into a
clean worktree only. Undo works after the branch's name is gone, and an undone
entry says so. Sync issues, fetch failures and keymap warnings show under the
log too. `dv log` prints it.

**Sweep.** `S` fetches origin and finds two kinds of branch. A branch deleted on
origin, usually after a merge, is removed. A checked-out branch that is not
yours is freed from its worktree and kept; it is not yours when none of the
commits it has beyond the base ref is by one of your `emails` (a merged branch
is judged by its last commit). Clean candidates are swept at once, one after
another, each marked `✓`, or `×` on failure. Candidates with uncommitted
changes, a running session or a park mark wait, unchosen, for you to choose
them. A chosen branch's changes are discarded unless `s` marks them to be
stashed. Once nothing is left to choose, the screen closes three seconds after
the work ends. Leaving does not stop a sweep: the message line says
`sweeping`, and a summary appears when it ends. A branch in the main worktree,
or one whose status cannot be read, is never swept.

**Sync and the env suffix.** Sync runs in the background each time the
interface opens and after the pool grows. With `syncEnv` on, it keeps each
worktree's `.env` equal to the shared source (`envSource`) followed by the
context's env suffix, with `{name}` replaced by the worktree's directory name,
which suits per-worktree ports or databases. The env suffix is a file,
`contexts/<name>/env`, of any number of lines; edit it with `dv config env` or
`enter` on its row in config, which opens a copy in `$EDITOR` and saves it once
the editor closes, so no sync meanwhile reads half an edit. It may be a
symbolic link, for example into your dotfiles, and dv writes through it. With
`syncClaude` on, sync also links the main worktree's gitignored `.claude` files
into every worktree. Automatic sync only makes changes that cannot lose data: a worktree
`.env` edited after the shared source and the suffix, or a regular file where a
link belongs, is reported under the log instead of overwritten, and `f` there
(or `dv sync --force`) overwrites it. After you edit the suffix, or set it with
`dv config envLine`, dv rewrites only the `.env` files it wrote with the old
suffix and reports the rest.

**Quitting while git works.** Quitting while actions run keeps the screen up
and says what dv waits for. `ctrl+c` then cancels that work, and another
`ctrl+c` closes the interface without waiting. A cancelled action says what it
left behind, and failures that arrive after the interface closes print on the
terminal. A message of several lines, such as a failure with git's output,
shows joined on one line, and dv prints it whole when it exits.

**Startup** draws from local state at once. Dirty markers come from the last
run's cache and refresh in the background, along with sessions and a fetch.
dv reads status with git's untracked cache turned on for that call, which
speeds later reads without changing your repository's config.

**Sessions** come from `claude agents --json`, which lists interactive sessions
and background agents. A finished background agent still counts until it is
stopped, because its process stays in the worktree. With a Claude Code version
that lacks the command, dv finds running `claude` processes instead and shows
them as `running`.

## Command line

```
dv                     open the interface
dv <branch>            go to <branch>, checking it out into a free worktree if needed
dv new [--base <ref>] <branch>
                       create <branch> from the base ref (or <ref>) in a free worktree
                       and go there
dv main                go to the main worktree

dv ls                  list checked-out and parked branches, most recent first
dv park <branch>       free <branch>'s worktree but keep it listed
dv unpark <branch>     take the park mark off <branch>
dv sweep [--force] [--no-fetch]
                       remove branches deleted on origin; free worktrees holding
                       branches with no commit of yours
dv scale [<n>]         show or change the number of pooled worktrees
dv exec [-x <dir>]... <command>
                       run a command in every worktree, one after another
dv sync [env|claude] [--force]
                       sync .env and .claude into every worktree
dv unsync claude       remove the .claude links
dv log                 list what dv did in this context, newest first

dv init [<dir>] [--template <name>] [--pool <name>] [--worktrees <n>] [--yes]
dv clone <url> [--template <name>] [--pool <name>] [--worktrees <n>] [--yes]
dv contexts            list the contexts, most recently opened first
dv contexts forget <name>

dv config [--local] [<key> [<value> | --unset]]
dv config env          edit this context's env suffix in $EDITOR, then sync .env
dv install [--write]   set up the shell integration
dv shell-init          print the shell function
dv version
dv help
```

Any command that needs a context takes `--ctx <name|path>` before or after it.

- **`dv <branch>`** fetches a branch that exists only on origin and creates it
  as a tracking branch.
- **`dv sweep`** skips what the interface would ask about: parked branches,
  running sessions, and uncommitted changes. `--force` discards the changes of
  a branch deleted on origin. `--no-fetch` uses the last fetch.
- **`dv exec`** runs `<command>` directly in the main worktree and each pooled
  worktree, skipping any directory named with `-x` (or `--exclude`). `dv run`
  does the same. The command, like the exec screen's and the preview's, sees
  `DV_WORKTREE`, `DV_BRANCH` (empty in a free worktree), `DV_MAIN` (the main
  worktree) and `DV_ROOT` (the pool directory).
- **`dv init`** sets up the clone at `<dir>`, default the one you stand in, and
  **`dv clone`** clones `<url>` into the current directory and sets it up. It
  refuses a directory inside a context's clone, worktrees or pool directory,
  naming one outside to clone from; inside any other git working tree it warns
  that the clone will sit inside that repository and asks before going ahead
  (`--yes` goes ahead).
  `--template` picks a template (default: the `template` setting), `--pool`
  names the pool directory (default: the clone's name plus `-worktrees`),
  `--worktrees` sets how many to start with (default 3), and `--yes` skips the
  question before a move.
- **`dv config`** with no key lists this context's settings and those for all
  contexts, each with where its value comes from. A key alone prints its
  value. A value writes the key to the file its scope names; `--local` writes a
  setting for all contexts into this context's file, overriding it here only.
  Outside a context, `dv config` shows and changes only the settings for all
  contexts. Quote a value that has spaces.

## Configuration

Every setting is editable in config (`O`) or with `dv config`. Settings come in
two scopes. A context's own settings live only in its file. Settings for all
contexts live in the shared file, and a context's file can override any of
them. A value comes from, in order: an environment variable, where one applies;
the context's file; the shared file; the default.

Per context:

| Key | Default | |
|---|---|---|
| `main` | set at set-up | the main clone; dv opens the context from any worktree of its repository |
| `root` | set at set-up | the pool directory; `DEV_ROOT` overrides it for every context opened in that shell |
| `prefix` | `dev-` | pooled worktree directory prefix |
| `base` | origin's default branch | where new branches start and detached worktrees wait |
| `jump` | `e empty base` and `m main main` | jump places, one per line: a key, a label, and `main`, `base` or a ref |
| `syncEnv` | `false` | keep each worktree's `.env` in sync |
| `envSource` | `<root>/.env` | the shared `.env` |
| `syncClaude` | `true` | link the main worktree's gitignored `.claude` files into every worktree |

The pool size is not stored: it is the number of pooled worktrees on disk. The
first row of config changes it (`←` `→`, then `enter`), previewing the
worktrees it would add or remove, and `dv scale` does the same. The env suffix
is the file `contexts/<name>/env`, edited with `dv config env`.

For all contexts:

| Key | Default | |
|---|---|---|
| `user` | `$USER` | your branch namespace, suggested for new branches; `DEV_USER` overrides it for one shell |
| `emails` | git `user.email` | your commit emails, comma-separated; sweep frees worktrees holding branches with no commit by any of them |
| `previewLayout` | `auto` | `auto`, `right`, `below` or `off` |
| `previewSections` | all five | any of `status`, `sessions`, `commits`, `files`, `command`, comma-separated |
| `previewCommand` | `git log --graph --oneline -8 $DV_BRANCH` | the preview's command section, run with the `DV_*` variables |
| `palette` | `tide` | selection gradient: `tide`, `ember`, `orchid`, `silver`, `mono` |
| `template` | `nested` | the template set-up offers first |
| `runJobs` | `4` | how many worktrees the exec screen runs a command in at once |

The settings files use git's config syntax under one `[dv]` section, and hand
edits are fine. A jump place is one `jump` line each:

```ini
[dv]
	jump = e empty base
	jump = m main main
	jump = r release origin/release
```

A context whose settings file cannot be read is left out with a warning naming
the file, and dv registers no new context until you fix the file or forget the
context. Inside that context's clone, dv refuses and names the file.

## The settings directory

Everything dv keeps lives in `$XDG_CONFIG_HOME/dv`, else `~/.config/dv`, on
every OS. dv writes no settings into a repository.

```
~/.config/dv/
  config                        settings for all contexts
  contexts/<name>/config        one context's settings
  contexts/<name>/env           its env suffix
  contexts/<name>/actions.log   its action log
  contexts/<name>/exec-history  its exec screen's command history
  templates/<name>              your templates
  recent                        when each context was last opened
  forgotten                     repositories whose contexts you forgot
  .lock                         held while dv registers, forgets or opens a context
  older-pools                   an older dv's repository settings, for its pools found later
  upgrade-notice                present until the upgrade notice is shown
```

Park marks stay in git, in the branch's own config section
(`branch.<name>.dvparked`), so git deletes them along with the branch.

## Upgrading from an older dv

Older versions kept their settings in `[dev]` in `~/.gitconfig` and managed one
stored repository. The first run of this version carries that over once, by
itself, and moves nothing on disk:

- The stored repository becomes a context named after its clone, keeping the
  layout it already has. Its `root` and `prefix` are written exactly as
  they were. `root`, `prefix`, `base`, `syncEnv`, `envSource` and `syncClaude`
  go to `contexts/<name>/config`; `user`, `emails`, `palette` and `runJobs` go
  to `config`.
- `envLine` becomes the env suffix file, and every worktree's `.env` comes out
  byte for byte the same. The file is dated 1970 on purpose, so the first sync
  treats a hand-edited `.env` as before. The run history becomes
  `exec-history`.
- dv prints what it wrote, at most a few lines. It leaves `[dev]` in place and
  ignores it from then on, so an older dv still works after a downgrade. Once
  you no longer need it, remove it with
  `git config --global --remove-section dev`.

Older pools are found without asking. Running dv in a clone whose worktrees
follow the old layout (`<clone>-worktrees/<prefix>N`, or under `[dev]`'s root
or `$DEV_ROOT`) registers it as a beside context, carrying `[dev]`'s
repository settings, the first time dv runs there or reaches it through
`DEV_REPO`.

What changes for you:

- A stored repository no longer applies from every directory. Run dv inside the
  clone or its pool directory, or name the context with `--ctx` or `DEV_REPO`.
  `DEV_ROOT` and `DEV_USER` still override for one shell; `DEV_ROOT` applies to
  every context opened there.
- Keys moved. Park is `P` (was `Z`), config is `O` (was `C`), exec is `X` (was
  run on `R`), remove is `R` (was delete on `X`), and `C` opens the picker.
  Main and fresh are jump places (`J`, then `m` or `e`), and the pool size is the
  first row of config. `M`, `W` and `Z` say where their actions went.
- `esc` in the search clears it and moves to the list rather than quitting.
- Sweep starts at once, sweeping clean branches without a review step.
- `dv run` is `dv exec`, kept as an alias. `dv config envLine <line>` writes the
  env suffix and `dv config envLine` prints it, and `dv config repo` explains
  contexts.
- In `keymap/overrides.conf`, `home.run` and `home.delete` apply to `home.exec`
  and `home.remove`, and `run.*` actions to `exec.*`, each with a warning under
  the log. Lines naming `home.fresh`, `home.main`, `home.scale`, `scale.*` or
  `log.clear` are ignored with a warning saying where the action went.

## Development

See [AGENTS.md](AGENTS.md). Every push to `main` that passes CI and changes the
program publishes a release, versioned from its commit types as AGENTS.md
describes.

```bash
make test     # go test -race ./...
make lint     # golangci-lint
make build    # ./bin/dv
```
