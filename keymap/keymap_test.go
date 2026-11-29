package keymap

import (
	"strings"
	"testing"
)

func loadDefaults(t *testing.T, overrides string) *Keymap {
	t.Helper()
	defaults, err := files.ReadFile("defaults.conf")
	if err != nil {
		t.Fatal(err)
	}
	keymap, err := load(defaults, []byte(overrides))
	if err != nil {
		t.Fatal(err)
	}
	return keymap
}

func TestDefaultsBindEveryActionWithoutConflicts(t *testing.T) {
	keymap := loadDefaults(t, "")
	if len(keymap.Warnings) != 0 {
		t.Fatalf("warnings = %q", keymap.Warnings)
	}
	for action, key := range map[Action]string{
		HomePark: "P", HomeConfig: "O", HomeExec: "X", HomeRemove: "R",
		HomeSearch: "/", HomeQuit: "q", HomeJump: "J", HomeContexts: "C",
		HomeListUp: "k", HomeListDown: "j", LogUndo: "u", ModalStash: "s", ListStash: "s",
	} {
		if !keymap.Is(key, action) {
			t.Errorf("%s is not on %s", action, key)
		}
	}
	for _, key := range []string{"M", "W", "Z"} {
		if !keymap.Is(key, HomeMoved) {
			t.Errorf("%s is not on %s", HomeMoved, key)
		}
	}
}

func TestOverridesFollowRenamedActionsAndSayWhereRemovedOnesWent(t *testing.T) {
	keymap := loadDefaults(t, "home.run E\nhome.delete ctrl+d\nhome.scale G\nhome.main\nhome.nope Q\nscale.apply space\n")
	if !keymap.Is("E", HomeExec) || keymap.Is("X", HomeExec) {
		t.Errorf("home.run's keys should replace home.exec's: %v", keymap.bindings[HomeExec])
	}
	if !keymap.Is("ctrl+d", HomeRemove) {
		t.Errorf("home.delete's keys should apply to home.remove: %v", keymap.bindings[HomeRemove])
	}
	want := []string{
		"overrides.conf: line 1: home.run is home.exec now; its keys apply to home.exec",
		"overrides.conf: line 2: home.delete is home.remove now; its keys apply to home.remove",
		"overrides.conf: line 3: home.scale was removed: the pool size is the first row of config now (home.config)",
		"overrides.conf: line 4: home.main was removed: the main worktree is a jump place now (home.jump)",
		`overrides.conf: line 5: unknown action "home.nope"`,
		"overrides.conf: line 6: scale.apply was removed: the pool size is the first row of config now, where config.edit applies it",
	}
	if strings.Join(keymap.Warnings, "\n") != strings.Join(want, "\n") {
		t.Fatalf("warnings =\n%s\nwant\n%s", strings.Join(keymap.Warnings, "\n"), strings.Join(want, "\n"))
	}
}

func TestDefaultsMustUseCurrentNames(t *testing.T) {
	defaults, err := files.ReadFile("defaults.conf")
	if err != nil {
		t.Fatal(err)
	}
	stale := strings.Replace(string(defaults), "home.exec ", "home.run ", 1)
	if _, err := load([]byte(stale), nil); err == nil {
		t.Fatal("a defaults file using a renamed action loaded")
	}
}

func TestListFocusTurnsLowercaseIntoCommands(t *testing.T) {
	keymap := loadDefaults(t, "")
	cases := []struct{ key, want string }{
		{"p", "P"}, // parks, as P does
		{"s", "S"}, // the log and modals bind s, but not home
		{"j", "j"}, // home.list-down
		{"k", "k"}, // home.list-up
		{"q", "q"}, // home.quit
		{"P", "P"}, // already a command
		{"/", "/"}, // not a letter
		{"enter", "enter"},
		{"ctrl+p", "ctrl+p"},
	}
	for _, c := range cases {
		if got := keymap.ListFocus(c.key, ScopeHome); got != c.want {
			t.Errorf("ListFocus(%q) = %q, want %q", c.key, got, c.want)
		}
	}

	rebound := loadDefaults(t, "home.list-down down\nhome.park p\n")
	if got := rebound.ListFocus("j", ScopeHome); got != "J" {
		t.Errorf("with j free, ListFocus(j) = %q, want J, which jumps", got)
	}
	if got := rebound.ListFocus("p", ScopeHome); got != "p" || !rebound.Is(got, HomePark) {
		t.Errorf("with park on p, ListFocus(p) = %q, want p itself", got)
	}
}

func TestIsPlaceMatchesEitherCase(t *testing.T) {
	cases := []struct {
		pressed, place string
		want           bool
	}{
		{"e", "e", true},
		{"E", "e", true},
		{"m", "M", true},
		{"r", "e", false},
		{"ctrl+e", "e", false},
		{"ctrl+e", "ctrl+e", true},
		{" ", "space", true},
	}
	for _, c := range cases {
		if got := IsPlace(c.pressed, c.place); got != c.want {
			t.Errorf("IsPlace(%q, %q) = %v, want %v", c.pressed, c.place, got, c.want)
		}
	}
}

func TestBoundListsAKeysActionsWithTheWinnerFirst(t *testing.T) {
	keymap := loadDefaults(t, "home.detach P\n")
	want := "P is bound to both home.park and home.detach; home.park wins where both apply"
	if !strings.Contains(strings.Join(keymap.Warnings, "\n"), want) {
		t.Fatalf("warnings = %q, want %q", keymap.Warnings, want)
	}
	bound := keymap.Bound("P", ScopeHome)
	if len(bound) != 2 || bound[0] != HomePark || bound[1] != HomeDetach {
		t.Fatalf("Bound(P) = %v, want the warning's winner first", bound)
	}
	if bound := keymap.Bound("P", ScopeList); len(bound) != 0 {
		t.Fatalf("Bound(P) in the list scope = %v", bound)
	}
	if bound := keymap.Bound(" ", ScopeList); len(bound) != 1 || bound[0] != ListToggle {
		t.Fatalf("Bound(space) = %v", bound)
	}
}

func TestIsHintedNamesOnlyTheFirstKey(t *testing.T) {
	keymap := loadDefaults(t, "list.toggle space x\n")
	if !keymap.IsHinted("y", ModalYes) || keymap.IsHinted("Y", ModalYes) || keymap.IsHinted("enter", ModalYes) {
		t.Fatal("IsHinted(modal.yes) holds for a key besides the first, y")
	}
	if !keymap.IsHinted(" ", ListToggle) || keymap.IsHinted("x", ListToggle) {
		t.Fatal("IsHinted(list.toggle) does not hold for space alone")
	}
}

// The run screen became the exec screen, so its actions carry exec's name;
// an override written for the old names still applies.
func TestRunScreenOverridesApplyToTheExecScreen(t *testing.T) {
	keymap := loadDefaults(t, "run.stop K\nrun.rerun-failed ctrl+r\nlog.clear c\nrun.rerun-all ctrl+a\n")
	if !keymap.Is("K", ExecStop) || !keymap.Is("ctrl+r", ExecRerunFailed) || !keymap.Is("ctrl+a", ExecRerunAll) {
		t.Errorf("exec.stop = %v, exec.rerun-failed = %v, exec.rerun-all = %v", keymap.bindings[ExecStop], keymap.bindings[ExecRerunFailed], keymap.bindings[ExecRerunAll])
	}
	want := []string{
		"overrides.conf: line 1: run.stop is exec.stop now; its keys apply to exec.stop",
		"overrides.conf: line 2: run.rerun-failed is exec.rerun-failed now; its keys apply to exec.rerun-failed",
		"overrides.conf: line 3: log.clear was removed: the log lists the actions dv took, which it keeps, so there is nothing to clear",
		"overrides.conf: line 4: run.rerun-all is exec.rerun-all now; its keys apply to exec.rerun-all",
	}
	if strings.Join(keymap.Warnings, "\n") != strings.Join(want, "\n") {
		t.Fatalf("warnings =\n%s\nwant\n%s", strings.Join(keymap.Warnings, "\n"), strings.Join(want, "\n"))
	}
}

// Arrow pairs read as one glyph pair, as the hint rows draw them; any other
// pair keeps a slash between its keys.
func TestPairJoinsArrowsSideBySide(t *testing.T) {
	keymap := loadDefaults(t, "list.up k\n")
	for _, test := range []struct {
		first, second Action
		want          string
	}{
		{ExecHistoryPrev, ExecHistoryNext, "↑↓"},
		{SetupPrevChoice, SetupNextChoice, "←→"},
		{ExecPageUp, ExecPageDown, "pgup/pgdn"},
		{ListUp, ListDown, "k/↓"},
	} {
		if got := keymap.Pair(test.first, test.second); got != test.want {
			t.Errorf("Pair(%s, %s) = %q, want %q", test.first, test.second, got, test.want)
		}
	}
}
