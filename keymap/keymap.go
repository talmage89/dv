// Package keymap resolves dv's key bindings: defaults.conf, overlaid by an
// optional overrides.conf. Both are compiled in, so changing a binding takes
// a rebuild.
package keymap

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"unicode"
)

//go:embed *.conf
var files embed.FS

// Action names something a key can do, as "<scope>.<name>".
type Action string

// Scope is the part of an action's name before the dot: the screen or kind
// of control whose keys it binds. A key means one action per scope.
type Scope string

const (
	ScopeHome      Scope = "home"
	ScopeList      Scope = "list"
	ScopeText      Scope = "text"
	ScopeNewBranch Scope = "newbranch"
	ScopeConfig    Scope = "config"
	ScopeLog       Scope = "log"
	ScopeExec      Scope = "exec"
	ScopePicker    Scope = "picker"
	ScopeSetup     Scope = "setup"
	ScopeModal     Scope = "modal"
)

// Scope is the scope action belongs to.
func (a Action) Scope() Scope {
	scope, _, _ := strings.Cut(string(a), ".")
	return Scope(scope)
}

const (
	HomeOpen     Action = "home.open"
	HomeEscape   Action = "home.escape"
	HomeUp       Action = "home.up"
	HomeDown     Action = "home.down"
	HomeListUp   Action = "home.list-up"
	HomeListDown Action = "home.list-down"
	HomePageUp   Action = "home.page-up"
	HomePageDown Action = "home.page-down"
	HomeSearch   Action = "home.search"
	HomeQuit     Action = "home.quit"
	HomeHelp     Action = "home.help"
	HomeNew      Action = "home.new"
	HomeJump     Action = "home.jump"
	HomePark     Action = "home.park"
	HomeDetach   Action = "home.detach"
	HomeRemove   Action = "home.remove"
	HomeCopy     Action = "home.copy"
	HomeSweep    Action = "home.sweep"
	HomeExec     Action = "home.exec"
	HomeContexts Action = "home.contexts"
	HomeConfig   Action = "home.config"
	HomeLog      Action = "home.log"
	HomeFetch    Action = "home.fetch"

	// HomeMoved is on the keys whose actions moved in the redesign, to say
	// where they went.
	HomeMoved Action = "home.moved"

	ListUp        Action = "list.up"
	ListDown      Action = "list.down"
	ListPageUp    Action = "list.page-up"
	ListPageDown  Action = "list.page-down"
	ListToggle    Action = "list.toggle"
	ListToggleAll Action = "list.toggle-all"
	ListStash     Action = "list.stash"
	ListConfirm   Action = "list.confirm"
	ListBack      Action = "list.back"
	ListHelp      Action = "list.help"

	TextSubmit Action = "text.submit"
	TextCancel Action = "text.cancel"

	NewBranchSwitch Action = "newbranch.switch"

	ConfigEdit  Action = "config.edit"
	ConfigPrev  Action = "config.prev"
	ConfigNext  Action = "config.next"
	ConfigReset Action = "config.reset"

	LogUndo      Action = "log.undo"
	LogSync      Action = "log.sync"
	LogForceSync Action = "log.force-sync"

	ExecWhere       Action = "exec.where"
	ExecHistoryPrev Action = "exec.history-prev"
	ExecHistoryNext Action = "exec.history-next"
	ExecPageUp      Action = "exec.page-up"
	ExecPageDown    Action = "exec.page-down"
	ExecTop         Action = "exec.top"
	ExecBottom      Action = "exec.bottom"
	ExecZoom        Action = "exec.zoom"
	ExecFailedOnly  Action = "exec.failed-only"
	ExecRerunFailed Action = "exec.rerun-failed"
	ExecRerunAll    Action = "exec.rerun-all"
	ExecStop        Action = "exec.stop"
	ExecEdit        Action = "exec.edit"

	PickerOpen   Action = "picker.open"
	PickerForget Action = "picker.forget"
	PickerBack   Action = "picker.back"

	SetupNextField  Action = "setup.next-field"
	SetupPrevField  Action = "setup.prev-field"
	SetupNextChoice Action = "setup.next-choice"
	SetupPrevChoice Action = "setup.prev-choice"
	SetupSubmit     Action = "setup.submit"
	SetupCancel     Action = "setup.cancel"

	ModalYes   Action = "modal.yes"
	ModalStash Action = "modal.stash"
	ModalNo    Action = "modal.no"
)

// actions lists every Action; defaults.conf must bind each one. Where two
// actions of a scope share a key, the earlier one wins.
var actions = []Action{
	HomeOpen, HomeEscape, HomeUp, HomeDown, HomeListUp, HomeListDown,
	HomePageUp, HomePageDown, HomeSearch, HomeQuit, HomeHelp,
	HomeNew, HomeJump, HomePark, HomeDetach, HomeRemove, HomeCopy,
	HomeSweep, HomeExec, HomeContexts, HomeConfig, HomeLog, HomeFetch,
	HomeMoved,
	ListUp, ListDown, ListPageUp, ListPageDown, ListToggle, ListToggleAll,
	ListStash, ListConfirm, ListBack, ListHelp,
	TextSubmit, TextCancel,
	NewBranchSwitch,
	ConfigEdit, ConfigPrev, ConfigNext, ConfigReset,
	LogUndo, LogSync, LogForceSync,
	ExecWhere, ExecHistoryPrev, ExecHistoryNext, ExecPageUp, ExecPageDown, ExecTop,
	ExecBottom, ExecZoom, ExecFailedOnly, ExecRerunFailed, ExecRerunAll, ExecStop, ExecEdit,
	PickerOpen, PickerForget, PickerBack,
	SetupNextField, SetupPrevField, SetupNextChoice, SetupPrevChoice,
	SetupSubmit, SetupCancel,
	ModalYes, ModalStash, ModalNo,
}

// renamed maps actions renamed in the redesign to their new names. An
// override naming an old one applies to the new one, with a warning.
var renamed = map[Action]Action{
	"home.run":    HomeExec,
	"home.delete": HomeRemove,

	"run.where":        ExecWhere,
	"run.history-prev": ExecHistoryPrev,
	"run.history-next": ExecHistoryNext,
	"run.page-up":      ExecPageUp,
	"run.page-down":    ExecPageDown,
	"run.top":          ExecTop,
	"run.bottom":       ExecBottom,
	"run.zoom":         ExecZoom,
	"run.failed-only":  ExecFailedOnly,
	"run.rerun-failed": ExecRerunFailed,
	"run.rerun-all":    ExecRerunAll,
	"run.stop":         ExecStop,
	"run.edit":         ExecEdit,
}

// removed maps actions that no longer exist to where their behavior went,
// for the warning an override naming one gets.
var removed = map[Action]string{
	"home.fresh":  "a free worktree at the base ref is a jump place now (" + string(HomeJump) + ")",
	"home.main":   "the main worktree is a jump place now (" + string(HomeJump) + ")",
	"home.scale":  "the pool size is the first row of config now (" + string(HomeConfig) + ")",
	"scale.down":  "the pool size is the first row of config now, where " + string(ConfigPrev) + " lowers it",
	"scale.up":    "the pool size is the first row of config now, where " + string(ConfigNext) + " raises it",
	"scale.erase": "the pool size is the first row of config now, changed with " + string(ConfigPrev) + " and " + string(ConfigNext),
	"scale.apply": "the pool size is the first row of config now, where " + string(ConfigEdit) + " applies it",
	"log.clear":   "the log lists the actions dv took, which it keeps, so there is nothing to clear",
}

// Keymap maps actions to the keys that trigger them.
type Keymap struct {
	bindings map[Action][]string
	// Warnings describes override lines that were ignored and keys bound to
	// more than one action in a scope.
	Warnings []string
}

// Load reads the compiled-in defaults and overrides. A defaults file that
// misses or misnames an action is an error; a bad override is a warning.
func Load() (*Keymap, error) {
	defaults, err := files.ReadFile("defaults.conf")
	if err != nil {
		return nil, err
	}
	overrides, overridesErr := files.ReadFile("overrides.conf")
	keymap, err := load(defaults, overrides)
	if err != nil {
		return nil, err
	}
	if overridesErr != nil && !errors.Is(overridesErr, fs.ErrNotExist) {
		keymap.Warnings = append(keymap.Warnings, "overrides.conf: "+overridesErr.Error())
	}
	return keymap, nil
}

func load(defaults, overrides []byte) (*Keymap, error) {
	keymap := &Keymap{bindings: map[Action][]string{}}
	if errs := keymap.apply(defaults); len(errs) > 0 {
		return nil, fmt.Errorf("defaults.conf: %s", strings.Join(errs, "; "))
	}
	for _, action := range actions {
		if _, ok := keymap.bindings[action]; !ok {
			return nil, fmt.Errorf("defaults.conf: %s is not bound", action)
		}
	}
	for _, msg := range keymap.apply(overrides) {
		keymap.Warnings = append(keymap.Warnings, "overrides.conf: "+msg)
	}
	keymap.Warnings = append(keymap.Warnings, keymap.conflicts()...)
	return keymap, nil
}

// apply reads binding lines into k and returns a message per line that did
// not apply as written: a renamed action's keys apply to its new name, and a
// removed or unknown action's are ignored.
func (k *Keymap) apply(data []byte) []string {
	var messages []string
	for n, line := range strings.Split(string(data), "\n") {
		if i := strings.Index(line, "#"); i >= 0 && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			line = line[:i]
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		action := Action(fields[0])
		if newName, ok := renamed[action]; ok {
			messages = append(messages, fmt.Sprintf("line %d: %s is %s now; its keys apply to %s", n+1, action, newName, newName))
			action = newName
		}
		if where, ok := removed[action]; ok {
			messages = append(messages, fmt.Sprintf("line %d: %s was removed: %s", n+1, action, where))
			continue
		}
		if !slices.Contains(actions, action) {
			messages = append(messages, fmt.Sprintf("line %d: unknown action %q", n+1, action))
			continue
		}
		k.bindings[action] = fields[1:]
	}
	return messages
}

// conflicts reports keys bound to two actions of the same scope.
func (k *Keymap) conflicts() []string {
	var out []string
	owner := map[string]Action{}
	for _, action := range actions {
		for _, key := range k.bindings[action] {
			id := string(action.Scope()) + "\x00" + key
			if other, ok := owner[id]; ok {
				out = append(out, fmt.Sprintf("%s is bound to both %s and %s; %s wins where both apply", key, other, action, other))
				continue
			}
			owner[id] = action
		}
	}
	return out
}

// Is reports whether key, as bubbletea names a key press, triggers action.
func (k *Keymap) Is(key string, action Action) bool {
	if key == " " {
		key = "space"
	}
	return slices.Contains(k.bindings[action], key)
}

// IsHinted reports whether key, as bubbletea names a key press, is the key
// hints name for action: the first bound to it.
func (k *Keymap) IsHinted(key string, action Action) bool {
	if key == " " {
		key = "space"
	}
	bound := k.bindings[action]
	return len(bound) > 0 && bound[0] == key
}

// Bound returns the actions of scope that key triggers, in the order the
// conflict warnings settle a shared key: the first one wins where several
// apply. A screen dispatches a key to the first of them it acts on.
func (k *Keymap) Bound(key string, scope Scope) []Action {
	if key == " " {
		key = "space"
	}
	var bound []Action
	for _, action := range actions {
		if action.Scope() == scope && slices.Contains(k.bindings[action], key) {
			bound = append(bound, action)
		}
	}
	return bound
}

// ListFocus returns the key a screen acts on while its list has focus.
// Letters no longer type into a search there, so a lowercase letter stands
// for its uppercase form, and p runs what P runs, unless an action in scope
// binds the letter itself, as home.list-down binds j. Any other key comes
// back as it was.
func (k *Keymap) ListFocus(key string, scope Scope) string {
	lowercaseLetter := len(key) == 1 && 'a' <= key[0] && key[0] <= 'z'
	if !lowercaseLetter {
		return key
	}
	for action, keys := range k.bindings {
		if action.Scope() == scope && slices.Contains(keys, key) {
			return key
		}
	}
	return strings.ToUpper(key)
}

// IsPlace reports whether pressed goes to the jump place whose key is
// placeKey. Place keys work in either case, so e and E both go to the place
// on e.
func IsPlace(pressed, placeKey string) bool {
	if pressed == " " {
		pressed = "space"
	}
	if isLetter(pressed) && isLetter(placeKey) {
		return strings.EqualFold(pressed, placeKey)
	}
	return pressed == placeKey
}

func isLetter(key string) bool {
	return len(key) == 1 && unicode.IsLetter(rune(key[0]))
}

// Key is the display name of action's first key, for hint lines.
func (k *Keymap) Key(action Action) string {
	if keys := k.bindings[action]; len(keys) > 0 {
		return display(keys[0])
	}
	return "—"
}

// Keys is the display names of every key bound to action, for help sheets.
func (k *Keymap) Keys(action Action) string {
	keys := k.bindings[action]
	if len(keys) == 0 {
		return "—"
	}
	names := make([]string, len(keys))
	for i, key := range keys {
		names[i] = display(key)
	}
	return strings.Join(names, " ")
}

// Pair joins the first keys of two actions: two arrows side by side, as in
// "↑↓", and any other keys with a slash, as in "pgup/pgdn".
func (k *Keymap) Pair(first, second Action) string {
	firstKey, secondKey := k.Key(first), k.Key(second)
	if isArrow(firstKey) && isArrow(secondKey) {
		return firstKey + secondKey
	}
	return firstKey + "/" + secondKey
}

func isArrow(displayed string) bool {
	return displayed == symbols["up"] || displayed == symbols["down"] ||
		displayed == symbols["left"] || displayed == symbols["right"]
}

var symbols = map[string]string{
	"up":     "↑",
	"down":   "↓",
	"left":   "←",
	"right":  "→",
	"pgdown": "pgdn",
}

func display(key string) string {
	if s, ok := symbols[key]; ok {
		return s
	}
	return key
}
