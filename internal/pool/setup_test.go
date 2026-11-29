package pool

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/testrepo"
)

// cloneToSetUp builds the clone ~/code/api, not yet a context, with slots
// worktrees beside it as an older dv laid them out.
func cloneToSetUp(t *testing.T, slots int) *testrepo.Repo {
	t.Helper()
	home := testrepo.Isolate(t)
	return testrepo.BuildClone(t, filepath.Join(home, "code"), "api", slots)
}

func nestedRequest(path string) SetupRequest {
	return SetupRequest{Source: ExistingClone{Path: path}, Template: config.TemplateNested, PoolName: "services", Worktrees: 3}
}

func readyPlan(t *testing.T, request SetupRequest) SetupPlan {
	t.Helper()
	plan := PlanSetup(context.Background(), request)
	if !plan.Ready() {
		t.Fatalf("plan has problems: %+v", plan.Problems)
	}
	return plan
}

func runPlan(t *testing.T, plan SetupPlan) *Setup {
	t.Helper()
	setup, err := plan.Start()
	if err != nil {
		t.Fatal(err)
	}
	if err := setup.Run(context.Background(), func(SetupStep) {}); err != nil {
		t.Fatal(err)
	}
	return setup
}

// listing renders a plan's directories relative to its base, with their
// roles and whether they exist, one per line.
func listing(plan SetupPlan) string {
	roles := map[PathRole]string{RoleDirectory: "dir", RoleClone: "clone", RolePool: "pool", RoleWorktree: "worktree"}
	var lines []string
	for _, directory := range plan.Directories {
		relative, _ := filepath.Rel(plan.Base, directory.Path)
		state := "new"
		if directory.Exists {
			state = "exists"
		}
		lines = append(lines, relative+" "+roles[directory.Role]+" "+state)
	}
	return strings.Join(lines, "\n")
}

func TestANestedPlanMovesTheCloneIntoItsPool(t *testing.T) {
	r := cloneToSetUp(t, 0)
	code := r.Dir
	t.Chdir(r.Main)
	plan := readyPlan(t, nestedRequest(r.Main))

	want := "services pool new\nservices/api clone new\nservices/dev-1 worktree new\nservices/dev-2 worktree new\nservices/dev-3 worktree new"
	if got := listing(plan); got != want {
		t.Fatalf("directories:\n%s\nwant:\n%s", got, want)
	}
	newMain := filepath.Join(code, "services", "api")
	if plan.Name != "api" || plan.Main != newMain || plan.Root != filepath.Join(code, "services") || plan.Prefix != "dev-" || plan.Base != code {
		t.Fatalf("plan: %+v", plan)
	}
	if !slices.Equal(plan.Moves, []Move{{From: r.Main, To: newMain}}) || plan.BaseRef != "origin/main" {
		t.Fatalf("moves %v, base ref %q", plan.Moves, plan.BaseRef)
	}
	if !slices.Equal(plan.OpensFrom, []string{plan.Root}) || plan.ChangeInto != newMain {
		t.Fatalf("opens from %v, changes into %q", plan.OpensFrom, plan.ChangeInto)
	}

	setup := runPlan(t, plan)
	registered, ok := setup.Context()
	if !ok || registered.Name() != "api" {
		t.Fatalf("context %v, %v", registered, ok)
	}
	stored, err := registered.Registration(context.Background())
	if err != nil || stored.Main != newMain || stored.Root != plan.Root {
		t.Fatalf("registration %+v, %v", stored, err)
	}
	if exists(r.Main) {
		t.Fatalf("%s is still there", r.Main)
	}
	for _, path := range plan.NewWorktrees() {
		if head := r.Git(path, "rev-parse", "HEAD"); head != r.Git(newMain, "rev-parse", "origin/main") {
			t.Fatalf("%s is at %s", path, head)
		}
	}
	if opened, _ := config.LastOpened(); opened["api"].IsZero() {
		t.Fatal("the context was not marked opened")
	}
}

// Moving a clone keeps every worktree it already has working, inside the
// clone or out, with their uncommitted changes, and keeps the clone's own.
func TestMovingACloneKeepsItsWorktreesWorking(t *testing.T) {
	r := cloneToSetUp(t, 0)
	outside := filepath.Join(r.Dir, "elsewhere")
	inside := filepath.Join(r.Main, ".worktrees", "fix")
	r.Git(r.Main, "worktree", "add", "-q", "-b", "me/outside", outside, "origin/main")
	r.Git(r.Main, "worktree", "add", "-q", "-b", "me/inside", inside, "origin/main")
	r.Write(r.Main, "README.md", "edited in the clone\n")
	r.Write(outside, "README.md", "edited outside\n")
	r.Write(inside, "notes.txt", "untracked inside\n")
	t.Chdir(inside)

	plan := readyPlan(t, nestedRequest(r.Main))
	newMain := filepath.Join(r.Dir, "services", "api")
	newInside := filepath.Join(newMain, ".worktrees", "fix")
	if !slices.Equal(plan.Moves, []Move{{From: r.Main, To: newMain}, {From: inside, To: newInside}}) {
		t.Fatalf("moves %v", plan.Moves)
	}
	if !slices.Equal(plan.Reconnected, []string{outside}) || plan.ChangeInto != newInside {
		t.Fatalf("reconnected %v, changes into %q", plan.Reconnected, plan.ChangeInto)
	}
	runPlan(t, plan)

	for dir, want := range map[string]string{newMain: "M README.md\n?? .worktrees/", outside: "M README.md", newInside: "?? notes.txt"} {
		if status := r.Git(dir, "status", "--porcelain"); status != want {
			t.Errorf("status in %s: %q, want %q", dir, status, want)
		}
	}
	listed := r.Git(newMain, "worktree", "list", "--porcelain")
	for _, path := range []string{newMain, outside, newInside} {
		if !strings.Contains(listed, "worktree "+path+"\n") {
			t.Errorf("git worktree list lacks %s:\n%s", path, listed)
		}
	}
	if strings.Contains(listed, "prunable") {
		t.Errorf("a worktree lost its clone:\n%s", listed)
	}
}

// A plan that cannot run changes nothing, and Start refuses it.
func TestARefusedPlanChangesNothing(t *testing.T) {
	r := cloneToSetUp(t, 0)
	taken := filepath.Join(r.Dir, "services")
	if err := os.Mkdir(taken, 0o755); err != nil {
		t.Fatal(err)
	}
	plan := PlanSetup(context.Background(), nestedRequest(r.Main))
	if plan.Ready() || plan.Problems[0].Field != FieldPoolName || !strings.Contains(plan.Problems[0].Message, taken+" already exists") {
		t.Fatalf("problems %+v", plan.Problems)
	}
	if _, err := plan.Start(); err == nil {
		t.Fatal("started a plan with problems")
	}
	if !isDirectory(r.Main) || exists(filepath.Join(taken, "api")) {
		t.Fatal("the clone moved")
	}
	if contexts, _, _ := config.Contexts(context.Background()); len(contexts) != 0 {
		t.Fatalf("registered %v", contexts)
	}
}

// A directory that appears where the clone was to go after the plan was
// made stops the set-up before it moves anything.
func TestADirectoryThatAppearsAfterPlanningStopsTheMove(t *testing.T) {
	r := cloneToSetUp(t, 0)
	plan := readyPlan(t, nestedRequest(r.Main))
	setup, err := plan.Start()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(plan.Main, 0o755); err != nil {
		t.Fatal(err)
	}
	err = setup.Run(context.Background(), func(SetupStep) {})
	if err == nil || !strings.Contains(err.Error(), "Nothing changed on disk") {
		t.Fatalf("run: %v", err)
	}
	if !isDirectory(filepath.Join(r.Main, ".git")) || exists(filepath.Join(plan.Main, ".git")) {
		t.Fatal("the clone moved")
	}
}

// The first step plans again, so a session that started in the clone after
// the plan was made keeps the clone where it is.
func TestASessionStartedAfterPlanningStopsTheMove(t *testing.T) {
	r := cloneToSetUp(t, 0)
	plan := readyPlan(t, nestedRequest(r.Main))
	setup, err := plan.Start()
	if err != nil {
		t.Fatal(err)
	}
	r.ClaudeAgents(`[{"pid": 1, "cwd": "` + r.Main + `", "kind": "interactive", "status": "busy"}]`)
	err = setup.Run(context.Background(), func(SetupStep) {})
	if err == nil || !strings.Contains(err.Error(), "A claude session runs in "+r.Main) {
		t.Fatalf("run: %v", err)
	}
	if !isDirectory(filepath.Join(r.Main, ".git")) || exists(plan.Main) {
		t.Fatal("the clone moved")
	}
}

// A worktree added outside the clone after the plan was made, which the
// plan would not reconnect, stops the set-up before it moves anything, even
// one git links by a relative path, which its own repair would not reach.
func TestAWorktreeAddedAfterPlanningStopsTheMove(t *testing.T) {
	r := cloneToSetUp(t, 0)
	r.Git(r.Main, "config", "worktree.useRelativePaths", "true")
	plan := readyPlan(t, nestedRequest(r.Main))
	setup, err := plan.Start()
	if err != nil {
		t.Fatal(err)
	}
	late := filepath.Join(r.Dir, "late")
	r.Git(r.Main, "worktree", "add", "-q", "--detach", late, "origin/main")

	err = setup.Run(context.Background(), func(SetupStep) {})
	if err == nil || !strings.Contains(err.Error(), "what set-up would do changed since it was planned") || !strings.Contains(err.Error(), "Nothing changed on disk") {
		t.Fatalf("run: %v", err)
	}
	if !isDirectory(filepath.Join(r.Main, ".git")) || exists(plan.Main) {
		t.Fatal("the clone moved")
	}
	assertConnected(t, r, r.Main, late)
}

// When registering fails after the clone moved, the clone goes back where
// it was, and its worktrees follow it back.
func TestAFailedRegistrationMovesTheCloneBack(t *testing.T) {
	r := cloneToSetUp(t, 0)
	outside := filepath.Join(r.Dir, "elsewhere")
	r.Git(r.Main, "worktree", "add", "-q", "-b", "me/outside", outside, "origin/main")
	plan := readyPlan(t, nestedRequest(r.Main))

	contexts := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "dv", "contexts")
	if err := os.MkdirAll(contexts, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(contexts, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(contexts, 0o755) })
	setup, err := plan.Start()
	if err != nil {
		t.Fatal(err)
	}
	var ran []string
	err = setup.Run(context.Background(), func(step SetupStep) { ran = append(ran, step.Label()) })
	if err == nil || !strings.Contains(err.Error(), "dv moved the clone back to "+r.Main+", and nothing else changed") {
		t.Fatalf("run: %v", err)
	}
	if len(ran) != 3 || !strings.HasPrefix(ran[2], "registering") {
		t.Fatalf("steps that ran: %q", ran)
	}
	if !isDirectory(filepath.Join(r.Main, ".git")) || exists(filepath.Join(r.Dir, "services")) {
		t.Fatal("the clone or the directory made for it is not as it was")
	}
	if status := r.Git(outside, "status", "--porcelain", "--branch"); !strings.HasPrefix(status, "## me/outside") {
		t.Fatalf("the outside worktree: %q", status)
	}
	if listed := r.Git(r.Main, "worktree", "list"); strings.Contains(listed, "prunable") || strings.Contains(listed, "services") {
		t.Fatalf("worktrees:\n%s", listed)
	}
}

// Once the context is registered, a worktree that cannot be added leaves
// the context in place and says what is missing.
func TestAWorktreeThatCannotBeAddedLeavesTheContext(t *testing.T) {
	r := cloneToSetUp(t, 0)
	plan := readyPlan(t, nestedRequest(r.Main))
	setup, err := plan.Start()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, step := range setup.Steps() {
		if strings.HasPrefix(step.Label(), "adding dev-2") {
			if err := os.Chmod(plan.Root, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(plan.Root, 0o755) })
		}
		if err = step.Do(ctx); err != nil {
			break
		}
	}
	left := LeftBehind(err)
	if len(left) != 1 || left[0] != "api is a context now, with 1 of its 3 new worktrees; dv scale 3 adds the rest" {
		t.Fatalf("run: %v, leaving %q", err, left)
	}
	if registered, ok := setup.Context(); !ok || registered.Name() != "api" {
		t.Fatal("the context went")
	}
	if !isDirectory(filepath.Join(plan.Main, ".git")) {
		t.Fatal("the clone is not at its new place")
	}
}

// A clone an older dv pooled beside itself is set up as it is, whatever
// template was asked for, and its worktrees count toward the pool.
func TestABesideLayoutIsRecognizedAndKept(t *testing.T) {
	r := cloneToSetUp(t, 2)
	plan := readyPlan(t, nestedRequest(r.Main))
	if !plan.Recognized || plan.Template.Name != config.TemplateBeside || plan.Moved() || plan.Main != r.Main || plan.Root != r.Root {
		t.Fatalf("plan: %+v", plan)
	}
	want := "api clone exists\napi-worktrees pool exists\napi-worktrees/dev-1 worktree exists\napi-worktrees/dev-2 worktree exists\napi-worktrees/dev-3 worktree new"
	if got := listing(plan); got != want {
		t.Fatalf("directories:\n%s\nwant:\n%s", got, want)
	}
	if !slices.Equal(plan.OpensFrom, []string{r.Main, r.Root}) || plan.ChangeInto != "" {
		t.Fatalf("opens from %v, changes into %q", plan.OpensFrom, plan.ChangeInto)
	}
	runPlan(t, plan)
	if !isDirectory(r.Slot(3)) || !isDirectory(r.Slot(1)) {
		t.Fatal("worktrees are not as planned")
	}
}

// A session running in the clone keeps set-up from moving it, since what
// the session writes would land where the clone was.
func TestASessionInTheCloneRefusesAMove(t *testing.T) {
	r := cloneToSetUp(t, 0)
	r.ClaudeAgents(`[{"pid": 1, "cwd": "` + filepath.Join(r.Main, "web") + `", "kind": "interactive", "status": "busy"}]`)
	plan := PlanSetup(context.Background(), nestedRequest(r.Main))
	if plan.Ready() || !strings.Contains(plan.Problems[0].Message, "A claude session runs in "+r.Main) {
		t.Fatalf("problems %+v", plan.Problems)
	}

	beside := nestedRequest(r.Main)
	beside.Template = config.TemplateBeside
	readyPlan(t, beside)
}

func TestASubmoduleIsNeverMoved(t *testing.T) {
	r := cloneToSetUp(t, 0)
	library := testrepo.BuildClone(t, filepath.Join(r.Dir, "libs"), "library", 0)
	r.Git(r.Main, "submodule", "add", "-q", filepath.Join(library.Dir, "library-origin.git"), "library")
	submodule := filepath.Join(r.Main, "library")

	plan := PlanSetup(context.Background(), nestedRequest(submodule))
	if plan.Ready() || !strings.Contains(plan.Problems[0].Message, submodule+" is a submodule of "+r.Main) {
		t.Fatalf("problems %+v", plan.Problems)
	}
}

func TestANewClonePlansWhereItGoes(t *testing.T) {
	r := cloneToSetUp(t, 0)
	origin := filepath.Join(r.Dir, "api-origin.git")
	into := filepath.Join(r.Dir, "work")
	if err := os.Mkdir(into, 0o755); err != nil {
		t.Fatal(err)
	}
	request := SetupRequest{Source: NewClone{URL: origin, Into: into}, Template: config.TemplateMain, PoolName: "payments", Worktrees: 1}
	plan := readyPlan(t, request)
	want := "payments pool new\npayments/main clone new\npayments/dev-1 worktree new"
	if got := listing(plan); got != want || plan.Name != "api-origin" || plan.ChangeInto != plan.Main || plan.BaseRef != "" {
		t.Fatalf("directories:\n%s\nplan %+v", got, plan)
	}
	setup := runPlan(t, plan)
	if registered, ok := setup.Context(); !ok || registered.Name() != "api-origin" {
		t.Fatal("not registered")
	}
	if head := r.Git(filepath.Join(into, "payments", "dev-1"), "rev-parse", "HEAD"); head != r.Git(r.Main, "rev-parse", "origin/main") {
		t.Fatalf("dev-1 is at %s", head)
	}

	again := PlanSetup(context.Background(), request)
	if again.Ready() {
		t.Fatal("planned a second clone onto the first")
	}
}

func TestPlanProblems(t *testing.T) {
	r := cloneToSetUp(t, 0)
	plain := filepath.Join(r.Dir, "plain")
	if err := os.Mkdir(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		change func(*SetupRequest)
		field  SetupField
		kind   ProblemKind
		want   string
	}{
		{"no path", func(q *SetupRequest) { q.Source = ExistingClone{} }, FieldSource, ProblemIncomplete, "Enter the path of the clone."},
		{"no url", func(q *SetupRequest) { q.Source = NewClone{Into: r.Dir} }, FieldSource, ProblemIncomplete, "Enter the URL to clone."},
		{"not a clone", func(q *SetupRequest) { q.Source = ExistingClone{Path: plain} }, FieldSource, ProblemRefused, plain + " is not inside a git clone."},
		{"no pool name", func(q *SetupRequest) { q.PoolName = " " }, FieldPoolName, ProblemIncomplete, "Name the pool directory"},
		{"two names", func(q *SetupRequest) { q.PoolName = "a/b" }, FieldPoolName, ProblemRefused, "one directory name"},
		{"pool is the clone", func(q *SetupRequest) { q.Template, q.PoolName = config.TemplateBeside, "api" }, FieldPoolName, ProblemRefused, "would be the clone"},
		{"unknown template", func(q *SetupRequest) { q.Template = "shrot" }, FieldTemplate, ProblemRefused, "no template is named"},
		{"too many", func(q *SetupRequest) { q.Worktrees = MaxSlots + 1 }, FieldWorktrees, ProblemRefused, "0 to 64 worktrees"},
	} {
		request := nestedRequest(r.Main)
		test.change(&request)
		plan := PlanSetup(context.Background(), request)
		if len(plan.Problems) == 0 {
			t.Errorf("%s: no problem", test.name)
			continue
		}
		problem := plan.Problems[0]
		if problem.Field != test.field || problem.Kind != test.kind || !strings.Contains(problem.Message, test.want) {
			t.Errorf("%s: %+v, want field %d, kind %d, %q", test.name, problem, test.field, test.kind, test.want)
		}
	}

	// Until the pool is named, the plan keeps the placeholder in its paths.
	unnamed := nestedRequest(r.Main)
	unnamed.PoolName = ""
	plan := PlanSetup(context.Background(), unnamed)
	if want := "{pool} pool new\n{pool}/api clone new\n{pool}/dev-1 worktree new\n{pool}/dev-2 worktree new\n{pool}/dev-3 worktree new"; listing(plan) != want || len(plan.Problems) != 1 || !plan.Moved() {
		t.Fatalf("without a pool name: directories:\n%s\nproblems %+v", listing(plan), plan.Problems)
	}

	// A recognized layout ignores the template asked for, so a bad one is
	// no problem.
	besideClone := testrepo.BuildClone(t, r.Dir, "web", 1)
	recognized := nestedRequest(besideClone.Main)
	recognized.Template = "shrot"
	readyPlan(t, recognized)

	r.Register("api")
	plan = PlanSetup(context.Background(), nestedRequest(r.Main))
	if plan.Ready() || !strings.Contains(plan.Problems[0].Message, "is in the context api already") {
		t.Fatalf("a context's clone: %+v", plan.Problems)
	}
}

func TestRepositoryName(t *testing.T) {
	for url, want := range map[string]string{
		"git@github.com:acme/payments.git":  "payments",
		"https://example.com/acme/payments": "payments",
		"https://example.com/acme/web.git/": "web",
		"/srv/git/api.git":                  "api",
		"server:repo":                       "repo",
	} {
		if got := repositoryName(url); got != want {
			t.Errorf("repositoryName(%q) = %q, want %q", url, got, want)
		}
	}
}

// Cloning refuses a directory in a context's repository or pool directory,
// naming the directory that holds the pool directory to clone from instead.
// Inside any other working tree, such as a home directory kept in git, it
// warns that the clone will sit inside that repository, and goes ahead.
func TestCloningRefusesOnlyAContextsTerritory(t *testing.T) {
	r := testrepo.New(t, 1)
	inPool := filepath.Join(r.Root, "notes")
	if err := os.Mkdir(inPool, 0o755); err != nil {
		t.Fatal(err)
	}
	cloning := func(into string) SetupPlan {
		return PlanSetup(context.Background(), SetupRequest{Source: NewClone{URL: "https://example.com/team/web.git", Into: into},
			Template: config.TemplateNested, PoolName: "web", Worktrees: 1})
	}
	for name, into := range map[string]string{"a worktree": r.Slot(1), "the clone": r.Main, "the pool directory": r.Root, "a directory in the pool": inPool, "the git directory": filepath.Join(r.Main, ".git")} {
		plan := cloning(into)
		want := "Clone from a directory outside it, such as " + filepath.Dir(r.Root) + "."
		if len(plan.Problems) != 1 || plan.Problems[0].Kind != ProblemRefused || !strings.Contains(plan.Problems[0].Message, "of the context app, so dv will not clone there") ||
			!strings.HasSuffix(plan.Problems[0].Message, want) {
			t.Errorf("cloning into %s: problems %+v; want one refusal naming app and %s", name, plan.Problems, filepath.Dir(r.Root))
		}
	}

	// Beside its pool, the clone and its git directory are the context's
	// repository outside the pool directory.
	beside := testrepo.Build(t, filepath.Join(r.Dir, "elsewhere"), testrepo.Beside, 1)
	beside.Register("docs")
	for name, into := range map[string]string{"a clone beside its pool": beside.Main, "its git directory": filepath.Join(beside.Main, ".git")} {
		plan := cloning(into)
		if len(plan.Problems) != 1 || !strings.Contains(plan.Problems[0].Message, "inside the repository of the context docs") ||
			!strings.HasSuffix(plan.Problems[0].Message, "such as "+filepath.Dir(beside.Root)+".") {
			t.Errorf("cloning into %s: problems %+v; want one refusal naming docs's repository and %s", name, plan.Problems, filepath.Dir(beside.Root))
		}
	}

	home := filepath.Join(r.Dir, "home-in-git")
	code := filepath.Join(home, "code")
	if err := os.MkdirAll(code, 0o755); err != nil {
		t.Fatal(err)
	}
	r.Git(home, "init", "-q")
	plan := cloning(code)
	want := code + " is inside the git working tree " + home + ", so the clone will sit inside that repository."
	if !plan.Ready() || len(plan.Warnings) != 1 || plan.Warnings[0] != want {
		t.Fatalf("cloning under a home kept in git: problems %+v, warnings %q; want it ready, warning %q", plan.Problems, plan.Warnings, want)
	}
	if outside := cloning(r.Dir); !outside.Ready() || len(outside.Warnings) != 0 {
		t.Fatalf("cloning outside every repository: problems %+v, warnings %q", outside.Problems, outside.Warnings)
	}
}

func TestCountWorktrees(t *testing.T) {
	r := cloneToSetUp(t, 3)
	r.Checkout(1, "me/one")
	r.Git(r.Main, "worktree", "add", "-q", "-b", "me/outside", filepath.Join(r.Dir, "outside"), "origin/main")
	counts, err := CountWorktrees(context.Background(), config.Beside(r.Main))
	if err != nil || counts.CheckedOut != 2 || !slices.Equal(counts.Detached, []string{r.Slot(2), r.Slot(3)}) {
		t.Fatalf("counts %+v, %v", counts, err)
	}

	moved := config.Beside(r.Main)
	moved.Main = filepath.Join(r.Dir, "moved-away")
	if _, err := CountWorktrees(context.Background(), moved); !errors.Is(err, ErrCloneMissing) {
		t.Fatalf("counting a context whose clone is gone: %v, want ErrCloneMissing", err)
	}
}

// Of the detached worktrees, CountFree counts those free by the home
// screen's rule: clean, with no agent session running.
func TestCountFreeCountsCleanWorktreesWithNoSession(t *testing.T) {
	r := cloneToSetUp(t, 3)
	r.Write(r.Slot(1), "untracked.txt", "a change\n")
	r.ClaudeAgents(`[{"pid": 1, "cwd": "` + r.Slot(2) + `", "kind": "interactive", "status": "busy"}]`)
	if free := CountFree(context.Background(), []string{r.Slot(1), r.Slot(2), r.Slot(3)}); free != 1 {
		t.Fatalf("free = %d, want 1: dev-1 has a change and dev-2 a session", free)
	}
}

// A clone that keeps its git directory apart, seen from one of its linked
// worktrees, gives dv no way to tell where its working tree is, so set-up
// refuses rather than move the git directory. From the working tree itself
// it moves the working tree, and the clone keeps working.
func TestASeparateGitDirectoryIsNeverTakenForTheClone(t *testing.T) {
	home := testrepo.Isolate(t)
	gitDirectory := filepath.Join(home, "gitdirs", "api")
	r := testrepo.BuildSeparateGitDir(t, filepath.Join(home, "code"), "api", gitDirectory, 0)
	linked := filepath.Join(r.Dir, "linked")
	r.Git(r.Main, "worktree", "add", "-q", "--detach", linked, "origin/main")

	plan := PlanSetup(context.Background(), nestedRequest(linked))
	if plan.Ready() || plan.Problems[0].Field != FieldSource || !strings.Contains(plan.Problems[0].Message, "Set up the clone from inside its working tree instead.") {
		t.Fatalf("problems %+v", plan.Problems)
	}
	if !isDirectory(gitDirectory) || r.Git(r.Main, "status", "--porcelain") != "" {
		t.Fatal("the clone changed")
	}

	plan = readyPlan(t, nestedRequest(r.Main))
	runPlan(t, plan)
	if status := r.Git(plan.Main, "status", "--porcelain", "--branch"); !strings.HasPrefix(status, "## main") {
		t.Fatalf("the moved clone: %q", status)
	}
	if status := r.Git(linked, "status", "--porcelain"); status != "" {
		t.Fatalf("the linked worktree: %q", status)
	}
}

// relativeWorktrees gives the clone r worktrees git links by relative
// paths, one inside the clone and one beside it, and returns them.
func relativeWorktrees(t *testing.T, r *testrepo.Repo) (inside, outside string) {
	t.Helper()
	r.Git(r.Main, "config", "worktree.useRelativePaths", "true")
	inside = filepath.Join(r.Main, ".worktrees", "fix")
	outside = filepath.Join(r.Dir, "elsewhere")
	r.Git(r.Main, "worktree", "add", "-q", "-b", "me/inside", inside, "origin/main")
	r.Git(r.Main, "worktree", "add", "-q", "-b", "me/outside", outside, "origin/main")
	return inside, outside
}

// assertConnected fails unless every worktree works and the clone at main
// lists none of them as prunable.
func assertConnected(t *testing.T, r *testrepo.Repo, main string, worktrees ...string) {
	t.Helper()
	for _, worktree := range worktrees {
		cmd := exec.Command("git", "-C", worktree, "status", "--porcelain")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("git status in %s: %v: %s", worktree, err, out)
		}
	}
	if listed := r.Git(main, "worktree", "list"); strings.Contains(listed, "prunable") {
		t.Errorf("a worktree lost its clone:\n%s", listed)
	}
}

// Worktrees linked by relative paths, inside the clone and out, work after
// the clone moves.
func TestMovingACloneReconnectsRelativeWorktrees(t *testing.T) {
	r := cloneToSetUp(t, 0)
	inside, outside := relativeWorktrees(t, r)
	plan := readyPlan(t, nestedRequest(r.Main))
	runPlan(t, plan)
	assertConnected(t, r, plan.Main, filepath.Join(plan.Main, ".worktrees", "fix"), outside)
	if exists(inside) {
		t.Fatalf("%s is still there", inside)
	}
}

// Moving the clone back after a failure reconnects relative worktrees too.
func TestMovingACloneBackReconnectsRelativeWorktrees(t *testing.T) {
	r := cloneToSetUp(t, 0)
	inside, outside := relativeWorktrees(t, r)
	plan := readyPlan(t, nestedRequest(r.Main))
	contexts := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "dv", "contexts")
	if err := os.MkdirAll(contexts, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(contexts, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(contexts, 0o755) })
	setup, err := plan.Start()
	if err != nil {
		t.Fatal(err)
	}
	err = setup.Run(context.Background(), func(SetupStep) {})
	if err == nil || !strings.Contains(err.Error(), "dv moved the clone back to "+r.Main+", and nothing else changed") {
		t.Fatalf("run: %v", err)
	}
	assertConnected(t, r, r.Main, inside, outside)
}

// gitSkippingRepair puts a git first on the PATH whose first git worktree
// repair does nothing and succeeds, as a repair that missed a worktree
// would; every other git call is the real git's.
func gitSkippingRepair(t *testing.T) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	mark := filepath.Join(bin, "skip-repair")
	if err := os.WriteFile(mark, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncase \"$*\" in *\"worktree repair\"*) if [ -f '" + mark + "' ]; then rm '" + mark + "'; exit 0; fi;; esac\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A worktree left disconnected after the repair keeps set-up from
// reporting success: the clone moves back, its worktrees are reconnected
// there, and the error names the worktree.
func TestAWorktreeLeftDisconnectedMovesTheCloneBack(t *testing.T) {
	r := cloneToSetUp(t, 0)
	inside := filepath.Join(r.Main, ".worktrees", "fix")
	r.Git(r.Main, "worktree", "add", "-q", "-b", "me/inside", inside, "origin/main")
	plan := readyPlan(t, nestedRequest(r.Main))
	setup, err := plan.Start()
	if err != nil {
		t.Fatal(err)
	}
	gitSkippingRepair(t)
	err = setup.Run(context.Background(), func(SetupStep) {})
	movedInside := filepath.Join(plan.Main, ".worktrees", "fix")
	if err == nil || !strings.Contains(err.Error(), "left "+movedInside+" disconnected") || !strings.Contains(err.Error(), "dv moved the clone back to "+r.Main) {
		t.Fatalf("run: %v", err)
	}
	if _, registered := setup.Context(); registered {
		t.Fatal("registered a context whose worktree is disconnected")
	}
	assertConnected(t, r, r.Main, inside)
}

// A cancel after the clone moved and its worktrees were repaired reaches
// the step that registers, which moves the clone back rather than leave it
// moved and unregistered.
func TestACancelBeforeRegisteringMovesTheCloneBack(t *testing.T) {
	r := cloneToSetUp(t, 0)
	outside := filepath.Join(r.Dir, "elsewhere")
	r.Git(r.Main, "worktree", "add", "-q", "-b", "me/outside", outside, "origin/main")
	plan := readyPlan(t, nestedRequest(r.Main))
	setup, err := plan.Start()
	if err != nil {
		t.Fatal(err)
	}
	steps := setup.Steps()
	for _, step := range steps[:2] {
		if err := step.Do(context.Background()); err != nil {
			t.Fatalf("%s: %v", step.Label(), err)
		}
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	err = steps[2].Do(cancelled)
	if !strings.HasPrefix(steps[2].Label(), "registering") || err == nil || !errors.Is(err, context.Canceled) ||
		!strings.Contains(err.Error(), "set-up was cancelled. dv moved the clone back to "+r.Main+", and nothing else changed") {
		t.Fatalf("%s: %v", steps[2].Label(), err)
	}
	if _, registered := setup.Context(); registered {
		t.Fatal("registered after the cancel")
	}
	if !isDirectory(filepath.Join(r.Main, ".git")) || exists(plan.Main) {
		t.Fatal("the clone is not back where it was")
	}
	assertConnected(t, r, r.Main, outside)
}

// A cancel that lands before the clone moves keeps it where it is.
func TestACancelBeforeTheMoveChangesNothing(t *testing.T) {
	r := cloneToSetUp(t, 0)
	plan := readyPlan(t, nestedRequest(r.Main))
	setup, err := plan.Start()
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	err = setup.moveClone(cancelled)
	if err == nil || !strings.Contains(err.Error(), "set-up was cancelled before the clone moved") {
		t.Fatalf("move: %v", err)
	}
	if !isDirectory(filepath.Join(r.Main, ".git")) || exists(filepath.Join(r.Dir, "services")) {
		t.Fatal("the clone moved, or a directory made for it stayed")
	}
}

// A step whose git a cancel stopped says the set-up was cancelled, in that
// step, and what that left.
func TestAStepACancelStoppedSaysSo(t *testing.T) {
	r := cloneToSetUp(t, 0)
	plan := readyPlan(t, nestedRequest(r.Main))
	setup, err := plan.Start()
	if err != nil {
		t.Fatal(err)
	}
	steps := setup.Steps()
	if err := steps[0].Do(context.Background()); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	err = steps[1].Do(cancelled)
	if err == nil || !strings.HasPrefix(err.Error(), "set-up was cancelled while repairing the clone's worktrees: ") ||
		!strings.HasSuffix(err.Error(), "dv moved the clone back to "+r.Main+", and nothing else changed") {
		t.Fatalf("repair: %v", err)
	}
	if !isDirectory(filepath.Join(r.Main, ".git")) {
		t.Fatal("the clone is not back where it was")
	}
}

// A name or a pool directory another context has is refused with a
// recovery the person can take, since a context is named after its
// clone's directory and no field chooses another name.
func TestARefusedRegistrationSaysWhatToDo(t *testing.T) {
	r := cloneToSetUp(t, 0)
	other := testrepo.BuildClone(t, filepath.Join(r.Dir, "elsewhere"), "api", 0)
	other.Register("api")

	plan := PlanSetup(context.Background(), nestedRequest(r.Main))
	if plan.Ready() || !strings.Contains(plan.Problems[0].Message, "Forget api first, in the picker or with dv contexts forget api, or rename this clone's directory and set it up again.") {
		t.Fatalf("an existing clone: %+v", plan.Problems)
	}

	into := filepath.Join(r.Dir, "work")
	if err := os.Mkdir(into, 0o755); err != nil {
		t.Fatal(err)
	}
	cloning := SetupRequest{Source: NewClone{URL: "https://example.com/team/api.git", Into: into}, Template: config.TemplateNested, PoolName: "services", Worktrees: 1}
	plan = PlanSetup(context.Background(), cloning)
	if plan.Ready() || !strings.Contains(plan.Problems[0].Message, "or clone the repository with git clone into a directory of another name and set that clone up.") {
		t.Fatalf("a new clone: %+v", plan.Problems)
	}

	web := testrepo.BuildClone(t, filepath.Join(r.Dir, "elsewhere"), "web", 0)
	if _, err := config.Register(context.Background(), config.Registration{Name: "web", Main: web.Main, Root: filepath.Join(r.Dir, "services"), Prefix: "dev-"}); err != nil {
		t.Fatal(err)
	}
	if err := other.Context.Forget(context.Background()); err != nil {
		t.Fatal(err)
	}
	plan = PlanSetup(context.Background(), nestedRequest(r.Main))
	want := "The context web already uses " + filepath.Join(r.Dir, "services") + " as its pool directory. Pick another pool name or template, or forget web first"
	if plan.Ready() || plan.Problems[0].Field != FieldPoolName || !strings.Contains(plan.Problems[0].Message, want) {
		t.Fatalf("a pool directory in use: %+v", plan.Problems)
	}
}

// A worktree whose directory is away, as on a drive not connected, keeps the
// clone from moving, locked or not: set-up names it and says how to
// reconnect or forget it, rather than leave it behind or fail mid-move.
func TestAWorktreeThatIsNotThereStopsTheMove(t *testing.T) {
	for _, locked := range []bool{true, false} {
		r := cloneToSetUp(t, 0)
		away := filepath.Join(r.Dir, "usb")
		r.Git(r.Main, "worktree", "add", "-q", "--detach", away, "origin/main")
		recovery := "or forget it with git -C " + r.Main + " worktree prune."
		if locked {
			r.Git(r.Main, "worktree", "lock", "--reason", "on a removable drive", away)
			recovery = "or forget it with git -C " + r.Main + " worktree unlock " + away + ", then git -C " + r.Main + " worktree prune."
		}
		if err := os.Rename(away, filepath.Join(t.TempDir(), "usb")); err != nil {
			t.Fatal(err)
		}

		plan := PlanSetup(context.Background(), nestedRequest(r.Main))
		if plan.Ready() || len(plan.Problems) != 1 || !strings.Contains(plan.Problems[0].Message, away+", a worktree of this clone, is not there") ||
			!strings.Contains(plan.Problems[0].Message, recovery) || plan.Moved() {
			t.Fatalf("locked %v: problems %+v", locked, plan.Problems)
		}
		beside := nestedRequest(r.Main)
		beside.Template = config.TemplateBeside
		readyPlan(t, beside)
	}
}

// superprojectWithSubmodule gives the clone r a submodule lib, committed,
// and a linked worktree outside the clone, and returns that worktree.
func superprojectWithSubmodule(t *testing.T, r *testrepo.Repo) (outside string) {
	t.Helper()
	library := testrepo.BuildClone(t, filepath.Join(r.Dir, "libs"), "library", 0)
	r.Git(r.Main, "submodule", "add", "-q", filepath.Join(library.Dir, "library-origin.git"), "lib")
	r.Git(r.Main, "commit", "-qm", "add lib")
	outside = filepath.Join(r.Dir, "elsewhere")
	r.Git(r.Main, "worktree", "add", "-q", "--detach", outside, "HEAD")
	return outside
}

// git keeps the submodules of a worktree outside the clone inside the
// clone's git directory, linked by relative paths that moving the clone
// breaks, so a worktree outside with initialized submodules keeps the clone
// from moving. Once that worktree is removed as set-up says, or while its
// submodules are not initialized, the move goes ahead and everything works.
func TestAWorktreeOutsideWithSubmodulesStopsTheMove(t *testing.T) {
	r := cloneToSetUp(t, 0)
	outside := superprojectWithSubmodule(t, r)
	r.Git(r.Main, "submodule", "update", "-q", "--init")
	r.Git(outside, "submodule", "update", "-q", "--init")
	refused := PlanSetup(context.Background(), nestedRequest(r.Main))
	if refused.Ready() || len(refused.Problems) != 1 || !strings.Contains(refused.Problems[0].Message, outside+", a worktree of this clone outside it, has submodules") ||
		!strings.Contains(refused.Problems[0].Message, "git worktree remove --force "+outside) {
		t.Fatalf("problems %+v", refused.Problems)
	}

	r.Git(r.Main, "worktree", "remove", "--force", outside)
	r.Git(r.Main, "worktree", "add", "-q", "--detach", outside, "HEAD")
	plan := readyPlan(t, nestedRequest(r.Main))
	runPlan(t, plan)
	r.Git(outside, "submodule", "update", "-q", "--init")
	assertConnected(t, r, plan.Main, outside, filepath.Join(plan.Main, "lib"), filepath.Join(outside, "lib"))
}

// Confirming that worktrees are connected again includes their submodules:
// a worktree whose submodules a move broke is not connected, though git
// worktree repair mended the worktree itself.
func TestConfirmingTheWorktreesIncludesTheirSubmodules(t *testing.T) {
	r := cloneToSetUp(t, 0)
	outside := superprojectWithSubmodule(t, r)
	r.Git(outside, "submodule", "update", "-q", "--init")
	moved := filepath.Join(r.Dir, "services", "api")
	if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(r.Main, moved); err != nil {
		t.Fatal(err)
	}

	err := reconnect(context.Background(), moved, []string{outside})
	if err == nil || !strings.Contains(err.Error(), "the submodules of "+outside+" do not work with the clone at "+moved) {
		t.Fatalf("reconnect: %v", err)
	}
}

// gitFailingRepairAfterMove puts a git first on the PATH whose git worktree
// repair in moved fails after making a directory where the clone was, at
// clone, so moving the clone back fails too; every other git call is the
// real git's.
func gitFailingRepairAfterMove(t *testing.T, moved, clone string) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in *\"worktree repair\"*) if [ \"$(pwd -P)\" = '" + moved + "' ]; then mkdir -p '" + clone + "' && echo x > '" + clone + "/notes.txt'; echo 'fatal: repair refused' >&2; exit 128; fi;; esac\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// When moving the clone back fails too, set-up says where the clone is,
// that the context is not registered, and the one command that reconnects
// every worktree, relative ones and those whose paths need quoting
// included. Running exactly that command reconnects them all.
func TestAFailedMoveBackGivesTheCommandThatReconnectsEveryWorktree(t *testing.T) {
	r := cloneToSetUp(t, 0)
	inside, outside := relativeWorktrees(t, r)
	spaced := filepath.Join(r.Dir, "my notes")
	r.Git(r.Main, "worktree", "add", "-q", "--detach", spaced, "origin/main")
	plan := readyPlan(t, nestedRequest(r.Main))
	setup, err := plan.Start()
	if err != nil {
		t.Fatal(err)
	}
	gitFailingRepairAfterMove(t, plan.Main, r.Main)

	err = setup.Run(context.Background(), func(SetupStep) {})
	movedInside := filepath.Join(plan.Main, ".worktrees", "fix")
	command := "git -C " + plan.Main + " worktree repair " + movedInside + " " + outside + " " + strings.ReplaceAll(spaced, " ", "\\ ")
	want := "so it is at " + plan.Main + ", and the context is not registered; to reconnect every one of its worktrees there, run " + command
	if err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("run: %v\nwant it to end: %s", err, want)
	}
	if exists(inside) {
		t.Fatalf("%s is still there", inside)
	}

	repair := exec.Command("sh", "-c", command)
	repair.Env = append(os.Environ(), "PATH="+strings.SplitN(os.Getenv("PATH"), string(os.PathListSeparator), 2)[1])
	if out, err := repair.CombinedOutput(); err != nil {
		t.Fatalf("the recovery: %v: %s", err, out)
	}
	assertConnected(t, r, plan.Main, movedInside, outside, spaced)
}

func TestShellWordsReadBackAsThePath(t *testing.T) {
	for _, path := range []string{"/code/app", "/code/my notes", "/code/it's", "/code/a$b`c\"d", "/code/(x)&y;z|w", "~/code/app"} {
		out, err := exec.Command("sh", "-c", "printf %s "+shellWord(path)).Output()
		want := path
		if strings.HasPrefix(path, "~/") {
			want = os.Getenv("HOME") + path[1:]
		}
		if err != nil || string(out) != want {
			t.Errorf("shellWord(%q) = %q, which reads back as %q (%v)", path, shellWord(path), out, err)
		}
	}
}
