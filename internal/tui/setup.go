package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/keymap"
)

// setupModel asks which repository dv should manage, for a run outside every
// context. A clone that is not a context yet is registered with today's
// beside layout.
type setupModel struct {
	ctx    context.Context
	input  textinput.Model
	known  []string // names of the registered contexts, for the prompt
	err    string
	chosen config.Context
	done   bool
}

// RunSetup prompts for a clone, or a registered context's name, starting
// from suggestion (empty for none). It returns the context to open, and false
// when the user quit instead.
func RunSetup(ctx context.Context, suggestion string, progOpts ...tea.ProgramOption) (config.Context, bool, error) {
	in := textinput.New()
	in.Prompt = ""
	in.Placeholder = "~/code/my-project"
	st := textinput.DefaultStyles(true)
	st.Focused.Text = stBold
	in.SetStyles(st)
	home, _ := os.UserHomeDir()
	in.SetValue(tildify(suggestion, home))
	in.CursorEnd()
	in.Focus()

	// dv warned about any context it left out before set-up opened.
	registered, _, err := config.Contexts(ctx)
	if err != nil {
		return config.Context{}, false, err
	}
	m := &setupModel{ctx: ctx, input: in}
	for _, known := range registered {
		m.known = append(m.known, known.Name())
	}

	if _, err := tea.NewProgram(m, append([]tea.ProgramOption{tea.WithContext(ctx)}, progOpts...)...).Run(); err != nil {
		return config.Context{}, false, err
	}
	return m.chosen, m.done, nil
}

func (m *setupModel) Init() tea.Cmd { return textinput.Blink }

func (m *setupModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.PasteMsg:
		text, _, _ := strings.Cut(strings.TrimSpace(msg.Content), "\n")
		msg.Content = text
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	case tea.KeyPressMsg:
		switch k := msg.String(); {
		case k == "ctrl+c", keys.Is(k, keymap.TextCancel):
			return m, tea.Quit
		case keys.Is(k, keymap.TextSubmit):
			chosen, err := m.choose(strings.TrimSpace(m.input.Value()))
			if err != nil {
				m.err = err.Error()
				return m, nil
			}
			m.chosen, m.done = chosen, true
			return m, tea.Quit
		}
		m.err = ""
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

// choose resolves what was typed: a context's name or a path inside one opens
// that context, and a clone that is not a context yet becomes one.
func (m *setupModel) choose(typed string) (config.Context, error) {
	if typed == "" {
		return config.Context{}, errors.New("type the path of a clone")
	}
	location, _, err := config.Select(m.ctx, typed)
	if err != nil {
		return config.Context{}, err
	}
	switch place := location.(type) {
	case config.InContext:
		return place.Context, nil
	case config.InRepository:
		return config.Register(m.ctx, config.Beside(place.Main))
	default:
		return config.Context{}, fmt.Errorf("%s is not inside a git clone", typed)
	}
}

func (m *setupModel) View() tea.View {
	lines := []string{
		"",
		"  " + stBold.Render("dv"),
		"",
		"  Which git clone should dv manage? Any worktree of it works.",
		"  " + stMuted.Render("dv registers it as a context, with its worktrees in a pool beside it."),
	}
	if len(m.known) > 0 {
		lines = append(lines, "  "+stMuted.Render("Or type a context's name: "+strings.Join(m.known, ", ")))
	}
	lines = append(lines, "", "  "+stMuted.Render("path ")+m.input.View(), "")
	if m.err != "" {
		lines = append(lines, "  "+stErr.Render(m.err), "")
	}
	lines = append(lines, "  "+keys.Key(keymap.TextSubmit)+" "+stMuted.Render("open")+"   "+keys.Key(keymap.TextCancel)+" "+stMuted.Render("quit"))
	return tea.NewView(strings.Join(lines, "\n"))
}
