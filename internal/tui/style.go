package tui

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lucasb-eyer/go-colorful"
)

// The palette is deliberately minimal: the terminal's default foreground for
// content, gray for secondary text and borders, and color only where it
// carries meaning (red for uncommitted changes and errors, yellow for
// warnings, green for what set-up adds, and in the preview green and red for
// lines added and removed and yellow for commit hashes, as git colors them).
// Colors are ANSI indices so they follow the terminal's theme.
var (
	colMuted = lipgloss.Color("8")
	colWarn  = lipgloss.Color("3")
	colErr   = lipgloss.Color("1")
	colAdd   = lipgloss.Color("2")
)

var (
	plain   = lipgloss.NewStyle()
	stBold  = lipgloss.NewStyle().Bold(true)
	stMuted = lipgloss.NewStyle().Foreground(colMuted)
	stWarn  = lipgloss.NewStyle().Foreground(colWarn)
	stErr   = lipgloss.NewStyle().Foreground(colErr)
	stKey   = plain
	stAdd   = lipgloss.NewStyle().Foreground(colAdd)
	stDel   = lipgloss.NewStyle().Foreground(colErr)
	stHash  = lipgloss.NewStyle().Foreground(colWarn)
)

// The selected entry is the one flourish in an otherwise monochrome
// interface: a gradient that drifts right on a loop. The colors form a
// periodic wave, so the loop has no seam. Most palettes are a wave over a
// narrow band of hues, from OKLCH at constant lightness and chroma, which
// keeps every step equally bright; lightness and chroma stay low so the
// selection reads as a tint rather than neon. Silver is a wave of lightness
// in near-gray instead, with a narrow sheen. Every palette takes its
// lightness from the terminal's background, so it reads on light terminals
// as well as dark ones.
const (
	gradientPeriod = 28.0 // cells per full wave
	gradientSpeed  = 10.0 // cells per second the wave travels right
	gradientSteps  = 96   // precomputed colors per wave

	// lightOnLight is every hue palette's lightness on a light background.
	lightOnLight = 0.52
	// A sheen's lightness runs from its trough to its crest: up toward white
	// on a dark background, down toward black on a light one.
	sheenDarkTrough, sheenDarkCrest   = 0.64, 0.98
	sheenLightTrough, sheenLightCrest = 0.56, 0.14
)

// palette is one wave of colors for the selection gradient.
type palette struct {
	hue, swing float64 // hue varies ±swing degrees around hue
	lightness  float64 // on a dark background
	chroma     float64
	sheen      bool // a wave of lightness in near-gray rather than of hues
	still      bool // no color and no motion
}

var palettes = map[string]palette{
	"tide":   {hue: 215, swing: 32, lightness: 0.74, chroma: 0.085}, // teal to blue
	"ember":  {hue: 50, swing: 28, lightness: 0.74, chroma: 0.095},  // coral to amber
	"orchid": {hue: 302, swing: 52, lightness: 0.70, chroma: 0.10},  // rose to violet
	"silver": {hue: 250, chroma: 0.006, sheen: true},                // gray to white, or to black on light
	"mono":   {still: true},
}

// color is the palette's color at u, a fraction of the way along its wave.
func (p palette) color(u float64, darkBackground bool) colorful.Color {
	wave := math.Cos(2 * math.Pi * u)
	if p.sheen {
		height := (1 + wave) / 2
		peak := height * height * height // narrows the bright part to a glint
		trough, crest := sheenDarkTrough, sheenDarkCrest
		if !darkBackground {
			trough, crest = sheenLightTrough, sheenLightCrest
		}
		return colorful.OkLch(trough+(crest-trough)*peak, p.chroma, p.hue).Clamped()
	}
	lightness := p.lightness
	if !darkBackground {
		lightness = lightOnLight
	}
	hue := p.hue + p.swing*wave
	return colorful.OkLch(lightness, p.chroma, math.Mod(hue+360, 360)).Clamped()
}

var (
	gradientStyles []lipgloss.Style // one bold style per step of the wave
	gradientStill  bool
	// gradientShift is how far (in cells) the wave has traveled. The app
	// advances it on each animation frame; views read it while rendering,
	// on the same goroutine.
	gradientShift float64
)

func init() { setPalette("tide", true) }

// setPalette switches the selection gradient, falling back to tide, with the
// lightness that suits the terminal's background.
func setPalette(name string, darkBackground bool) {
	p, ok := palettes[name]
	if !ok {
		p = palettes["tide"]
	}
	gradientStill = p.still
	gradientStyles = make([]lipgloss.Style, gradientSteps)
	for i := range gradientStyles {
		if p.still {
			gradientStyles[i] = stBold
			continue
		}
		u := float64(i) / gradientSteps
		gradientStyles[i] = lipgloss.NewStyle().Bold(true).Foreground(p.color(u, darkBackground))
	}
}

func gradientAt(x int) lipgloss.Style {
	u := (float64(x) - gradientShift) / gradientPeriod
	u -= math.Floor(u)
	return gradientStyles[int(u*gradientSteps)%gradientSteps]
}

// rainbow renders text with the moving gradient.
func rainbow(text string) string {
	if gradientStill {
		return stBold.Render(text)
	}
	var b strings.Builder
	for i, r := range []rune(text) {
		if r == ' ' {
			b.WriteRune(r)
			continue
		}
		b.WriteString(gradientAt(i + 2).Render(string(r)))
	}
	return b.String()
}

// selMarker points at the selected row in the gradient's current color.
func selMarker() string { return gradientAt(0).Render("›") }

// width is the display width of s, ignoring escape sequences.
func width(s string) int { return ansi.StringWidth(s) }

// truncate cuts s to w cells, ending with an ellipsis when it had to cut.
func truncate(s string, w int) string {
	if w <= 0 {
		return ""
	}
	return ansi.Truncate(s, w, "…")
}

// pad truncates or right-pads s to exactly w cells.
func pad(s string, w int) string {
	s = truncate(s, w)
	if n := w - width(s); n > 0 {
		s += strings.Repeat(" ", n)
	}
	return s
}

// spread places left and right on one line of width w, truncating left first.
func spread(left, right string, w int) string {
	rw := width(right)
	if rw >= w {
		return truncate(right, w)
	}
	return pad(left, w-rw-1) + " " + right
}

// spreadOrLeft is spread when left and right both fit whole with a gap, and
// otherwise left alone, fitted to w: what left says outranks right.
func spreadOrLeft(left, right string, w int) string {
	const gap = 2
	if width(left)+gap+width(right) > w {
		return pad(left, w)
	}
	return spread(left, right, w)
}

// panel lays out a screen section of exactly w×h cells without a border,
// inside a two-cell gutter: a title and a blank row (omitted when title is
// empty), the body, and a blank last row. Body lines past the space are
// clipped.
func panel(title string, body []string, w, h int, focused bool) string {
	if w < 4 || h < 2 {
		return ""
	}
	inner := w - 4
	ts := stMuted
	if focused {
		ts = stBold
	}
	lines := make([]string, 0, h)
	rows := h - 1
	if title != "" {
		lines = append(lines, "  "+pad(ts.Render(truncate(title, inner)), inner)+"  ", strings.Repeat(" ", w))
		rows -= 2
	}
	for i := 0; i < rows; i++ {
		line := ""
		if i < len(body) {
			line = body[i]
		}
		lines = append(lines, "  "+pad(line, inner)+"  ")
	}
	lines = append(lines, strings.Repeat(" ", w))
	return strings.Join(lines, "\n")
}

// Forms share one layout: a lowercase label column, then the value. Notes
// under a form start at the value column.
const labelW = 10 // same column as branch names on the home screen

var formIndent = strings.Repeat(" ", labelW)

// field renders one form row; the focused field's label is not dimmed.
func field(label string, focused bool, value string) string {
	st := stMuted
	if focused {
		st = plain
	}
	return st.Render(pad(label, labelW)) + value
}

// note renders text under a form, wrapped and aligned to the value column.
func note(text string, w int, st lipgloss.Style) []string {
	var out []string
	for _, l := range wrap(text, w-labelW) {
		out = append(out, formIndent+st.Render(l))
	}
	return out
}

// rule is a horizontal separator for inside panels.
func rule(w int) string { return stMuted.Render(strings.Repeat("─", max(w, 0))) }

// hint is one key/description pair in the footer. A hint without a key is a
// label, drawn in bold.
type hint struct{ key, desc string }

// rankedHint is a hint on a row that drops hints when it is too narrow: the
// highest rank first, and of equal ranks the later one. A negative rank never
// drops.
type rankedHint struct {
	hint
	rank int
}

// fitHints drops ranked hints until the rest fit in w cells.
func fitHints(ranked []rankedHint, w int) []hint {
	kept := slices.Clone(ranked)
	for hintsWidth(kept) > w {
		drop := -1
		for i, candidate := range kept {
			if candidate.rank >= 0 && (drop < 0 || candidate.rank >= kept[drop].rank) {
				drop = i
			}
		}
		if drop < 0 {
			break
		}
		kept = slices.Delete(kept, drop, drop+1)
	}
	hints := make([]hint, len(kept))
	for i, kept := range kept {
		hints[i] = kept.hint
	}
	return hints
}

// hintSeparator is the space between two hints on the row.
const hintSeparator = "   "

func hintsWidth(ranked []rankedHint) int {
	total := 0
	for i, candidate := range ranked {
		if i > 0 {
			total += width(hintSeparator)
		}
		total += width(renderHint(candidate.hint))
	}
	return total
}

func renderHint(h hint) string {
	if h.key == "" {
		return stBold.Render(h.desc)
	}
	return stKey.Render(h.key) + " " + stMuted.Render(h.desc)
}

func renderHints(hs []hint, w int) string {
	line := ""
	for i, h := range hs {
		next := line
		if i > 0 {
			next += hintSeparator
		}
		next += renderHint(h)
		if width(next)+4 > w {
			break
		}
		line = next
	}
	return "  " + line
}

// clock formats t for a detail line: 15:04 today, Mon 15:04 this week,
// Jan 2 otherwise.
func clock(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	now := time.Now()
	switch {
	case t.YearDay() == now.YearDay() && t.Year() == now.Year():
		return t.Format("15:04")
	case now.Sub(t) < 6*24*time.Hour:
		return t.Format("Mon 15:04")
	case t.Year() == now.Year():
		return t.Format("Jan 2")
	default:
		return t.Format("Jan 2 2006")
	}
}

// ago formats the time since t compactly: 45s, 12m, 3h, 5d, 3w, 4mo, 2y.
func ago(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 14*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%dw", int(d.Hours()/24/7))
	case d < 365*24*time.Hour:
		return fmt.Sprintf("%dmo", int(d.Hours()/24/30))
	default:
		return fmt.Sprintf("%dy", int(d.Hours()/24/365))
	}
}

// duration formats an elapsed time for the exec screen: 850ms, 12.3s, 4m05s.
func duration(d time.Duration) string {
	switch {
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	default:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
}

// plural returns "1 file" / "3 files".
func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// tildify abbreviates the home directory in a path.
func tildify(p, home string) string {
	if home != "" && (p == home || strings.HasPrefix(p, home+"/")) {
		return "~" + p[len(home):]
	}
	return p
}

// tildifyWithin shortens every path under home in text to start with ~.
func tildifyWithin(text, home string) string {
	if home == "" {
		return text
	}
	return strings.ReplaceAll(text, home+"/", "~/")
}

// wrap breaks s into lines of at most w cells, between words where it can
// and inside a word longer than a line, such as a long path. It never breaks
// at a hyphen, which ansi always would, since a flag such as
// --remove-section split across lines reads as two words.
func wrap(s string, w int) []string {
	if w <= 0 {
		return nil
	}
	held := strings.ReplaceAll(s, "-", nonBreakingHyphen)
	return strings.Split(strings.ReplaceAll(ansi.Wrap(held, w, ""), nonBreakingHyphen, "-"), "\n")
}

// nonBreakingHyphen holds a hyphen together with its word while wrapping.
const nonBreakingHyphen = "\u2011"

// center places block (multi-line) in the middle of a w×h area.
func center(block string, w, h int) string {
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, block)
}
