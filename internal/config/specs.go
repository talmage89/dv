package config

import (
	"context"
	"os"
	"path/filepath"

	"github.com/talmage89/dv/internal/gitx"
)

// Key identifies a setting. It is the setting's name under [dv] in a settings
// file, and the name `dv config` takes.
type Key string

const (
	KeyMain            Key = "main"
	KeyRoot            Key = "root"
	KeyPrefix          Key = "prefix"
	KeyBase            Key = "base"
	KeyJump            Key = "jump"
	KeySyncEnv         Key = "syncEnv"
	KeyEnvSource       Key = "envSource"
	KeySyncClaude      Key = "syncClaude"
	KeyUser            Key = "user"
	KeyEmails          Key = "emails"
	KeyPreviewLayout   Key = "previewLayout"
	KeyPreviewSections Key = "previewSections"
	KeyPreviewCommand  Key = "previewCommand"
	KeyPalette         Key = "palette"
	KeyTemplate        Key = "template"
	KeyRunJobs         Key = "runJobs"
)

// Scope says which settings file a setting lives in.
type Scope int

const (
	// ScopeContext settings belong to one context and live only in its file.
	// The shared file never supplies them.
	ScopeContext Scope = iota
	// ScopeShared settings live in the shared file and apply to every context;
	// a context's file can override any of them.
	ScopeShared
)

// Kind says what values a setting takes and how dv checks them.
type Kind int

const (
	KindText       Kind = iota // any text
	KindPath                   // a directory; stored absolute, ~ expands
	KindBool                   // true or false
	KindCount                  // a whole number, at least 1
	KindChoice                 // one of the spec's Options
	KindChoiceList             // any of the spec's Options, comma-separated
	KindPlaces                 // jump places, one per line (see JumpPlace)
)

// Spec declares a setting, once: its key, scope, kind, default, and the words
// the config screen and `dv config` describe it with.
type Spec struct {
	Key     Key
	Scope   Scope
	Kind    Kind
	Label   string
	Help    string
	EnvVar  string   // overrides the setting for one shell, when set
	Options []string // the values a KindChoice or KindChoiceList setting allows
	Default func(c *Config) string
}

// Specs lists every setting in display order: a context's own settings, then
// the shared ones. It is assigned in init because some defaults resolve other
// settings through Get, which reads Specs.
var Specs []Spec

func init() {
	Specs = specs()
}

func specs() []Spec {
	return []Spec{
		{Key: KeyMain, Scope: ScopeContext, Kind: KindPath, Label: "Main clone",
			Help: "The clone's main worktree. dv opens this context from any worktree of its repository."},
		{Key: KeyRoot, Scope: ScopeContext, Kind: KindPath, Label: "Worktree root", EnvVar: "DEV_ROOT",
			Help: "The pool directory, holding the pooled worktrees. dv opens this context from anywhere under it that is not inside a git repository deeper than it.",
			Default: func(c *Config) string {
				if main := c.String(KeyMain); main != "" {
					return besideRoot(main)
				}
				return ""
			}},
		{Key: KeyPrefix, Scope: ScopeContext, Kind: KindText, Label: "Worktree prefix",
			Help:    "Pooled worktrees are named <prefix><n> inside the root.",
			Default: func(*Config) string { return defaultPrefix }},
		{Key: KeyBase, Scope: ScopeContext, Kind: KindText, Label: "New branch base",
			Help:    "Ref new branches start from. Fetched before each new branch. Defaults to origin's default branch.",
			Default: func(c *Config) string { return DefaultBase(context.Background(), c.String(KeyMain)) }},
		{Key: KeyJump, Scope: ScopeContext, Kind: KindPlaces, Label: "Jump places",
			Help:    "Places jump mode offers, one per line: a key, a label, and main (the main worktree), base (a free worktree at the base ref), or a ref.",
			Default: func(*Config) string { return "e empty base\nm main main" }},
		{Key: KeySyncEnv, Scope: ScopeContext, Kind: KindBool, Label: "Sync .env",
			Help:    "Keep each worktree's .env equal to the shared source plus this context's env suffix.",
			Default: func(*Config) string { return "false" }},
		{Key: KeyEnvSource, Scope: ScopeContext, Kind: KindPath, Label: ".env source",
			Help: "Shared .env copied into every worktree.",
			Default: func(c *Config) string {
				if root := c.String(KeyRoot); root != "" {
					return filepath.Join(root, ".env")
				}
				return ""
			}},
		{Key: KeySyncClaude, Scope: ScopeContext, Kind: KindBool, Label: "Sync .claude",
			Help:    "Symlink the main worktree's gitignored .claude files into every worktree.",
			Default: func(*Config) string { return "true" }},
		{Key: KeyUser, Scope: ScopeShared, Kind: KindText, Label: "Branch namespace", EnvVar: "DEV_USER",
			Help:    "Your branch prefix (user/…), suggested when a new branch name has none.",
			Default: func(*Config) string { return os.Getenv("USER") }},
		{Key: KeyEmails, Scope: ScopeShared, Kind: KindText, Label: "Your emails",
			Help: "Comma-separated commit author emails that make a branch yours. dv sweep frees worktrees holding branches without a commit by any of them.",
			Default: func(c *Config) string {
				email, _ := gitx.Run(context.Background(), c.String(KeyMain), "config", "user.email")
				return email
			}},
		{Key: KeyPreviewLayout, Scope: ScopeShared, Kind: KindChoice, Label: "Preview layout", Options: []string{"auto", "right", "below", "off"},
			Help:    "Where the preview sits: auto (right of the list when wide, below it when narrower), right, below, or off.",
			Default: func(*Config) string { return "auto" }},
		{Key: KeyPreviewSections, Scope: ScopeShared, Kind: KindChoiceList, Label: "Preview sections", Options: PreviewSections,
			Help:    "The preview's sections, comma-separated: status, sessions, commits, files, command.",
			Default: func(*Config) string { return joinList(PreviewSections) }},
		{Key: KeyPreviewCommand, Scope: ScopeShared, Kind: KindText, Label: "Preview command",
			Help:    "Shell command whose output the preview's command section shows. It sees DV_WORKTREE, DV_BRANCH, DV_MAIN and DV_ROOT.",
			Default: func(*Config) string { return "git log --graph --oneline -8 $DV_BRANCH" }},
		{Key: KeyPalette, Scope: ScopeShared, Kind: KindChoice, Label: "Selection color", Options: []string{"tide", "ember", "orchid", "silver", "mono"},
			Help:    "The drifting gradient on the selected row: tide (teal to blue), ember (coral to amber), orchid (rose to violet), silver (gray to white, or to black on a light terminal), or mono (no color, no motion).",
			Default: func(*Config) string { return "tide" }},
		{Key: KeyTemplate, Scope: ScopeShared, Kind: KindText, Label: "Template",
			Help:    "The layout set-up offers first: nested, beside, main, or one of your own in templates/.",
			Default: func(*Config) string { return DefaultTemplate }},
		{Key: KeyRunJobs, Scope: ScopeShared, Kind: KindCount, Label: "Exec parallelism",
			Help:    "How many worktrees the exec screen runs a command in at once.",
			Default: func(*Config) string { return "4" }},
	}
}

// PreviewSections are the preview's sections, in the order it draws them.
var PreviewSections = []string{"status", "sessions", "commits", "files", "command"}

// defaultPrefix starts the name of every pooled worktree unless a context
// sets its own prefix.
const defaultPrefix = "dev-"

// DefaultBase is the base ref of a context whose main clone is main and
// that sets none: origin's default branch, else origin/main.
func DefaultBase(ctx context.Context, main string) string {
	if ref, err := gitx.Run(ctx, main, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil && ref != "" {
		return ref
	}
	return "origin/main"
}

// besideSuffix follows the clone's name in the name of the pool directory
// today's beside layout gives it.
const besideSuffix = "-worktrees"

// besideRoot is the pool directory of today's beside layout: next to the
// clone, named after it.
func besideRoot(main string) string { return main + besideSuffix }

// BesidePoolName is the name of the pool directory today's beside layout
// gives a clone whose directory is named repo.
func BesidePoolName(repo string) string { return repo + besideSuffix }

// SpecFor returns the spec for key.
func SpecFor(key Key) (Spec, bool) {
	for _, s := range Specs {
		if s.Key == key {
			return s, true
		}
	}
	return Spec{}, false
}
