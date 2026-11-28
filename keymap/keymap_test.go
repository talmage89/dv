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
	k, err := load(defaults, []byte(overrides))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestDefaultsBindEveryActionWithoutConflicts(t *testing.T) {
	k := loadDefaults(t, "")
	if len(k.Warnings) != 0 {
		t.Fatalf("warnings = %q", k.Warnings)
	}
	for action, key := range map[Action]string{
		HomePark: "P", HomeConfig: "O", HomeExec: "X", HomeRemove: "R",
		HomeSearch: "/", HomeQuit: "q", HomeJump: "J", HomeContexts: "C",
		HomeListUp: "k", HomeListDown: "j", LogUndo: "u", ModalStash: "s", ListStash: "s",
	} {
		if !k.Is(key, action) {
			t.Errorf("%s is not on %s", action, key)
		}
	}
}

func TestOverridesFollowRenamedActionsAndSayWhereRemovedOnesWent(t *testing.T) {
	k := loadDefaults(t, "home.run E\nhome.delete ctrl+d\nhome.scale G\nhome.main\nhome.nope Q\n")
	if !k.Is("E", HomeExec) || k.Is("X", HomeExec) {
		t.Errorf("home.run's keys should replace home.exec's: %v", k.bindings[HomeExec])
	}
	if !k.Is("ctrl+d", HomeRemove) {
		t.Errorf("home.delete's keys should apply to home.remove: %v", k.bindings[HomeRemove])
	}
	want := []string{
		"overrides.conf: line 1: home.run is home.exec now; its keys apply to home.exec",
		"overrides.conf: line 2: home.delete is home.remove now; its keys apply to home.remove",
		"overrides.conf: line 3: home.scale was removed: the pool size is the first row of config now (home.config)",
		"overrides.conf: line 4: home.main was removed: the main worktree is a jump place now (home.jump)",
		`overrides.conf: line 5: unknown action "home.nope"`,
	}
	if strings.Join(k.Warnings, "\n") != strings.Join(want, "\n") {
		t.Fatalf("warnings =\n%s\nwant\n%s", strings.Join(k.Warnings, "\n"), strings.Join(want, "\n"))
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
	k := loadDefaults(t, "")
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
		if got := k.ListFocus(c.key, ScopeHome); got != c.want {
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

	if got := k.ListFocus("a", ScopePicker); got != "A" {
		t.Errorf("in the picker alone, ListFocus(a) = %q, want A", got)
	}
	if got := k.ListFocus("a", ScopePicker, ScopeList); got != "a" {
		t.Errorf("with the list scope, which binds a, ListFocus(a) = %q, want a", got)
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
