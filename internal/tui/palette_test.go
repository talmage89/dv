package tui

import (
	"image/color"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/testrepo"
)

func TestPalettesFollowTheTerminalsBackground(t *testing.T) {
	silver := palettes["silver"]
	darkPeak, lightPeak := silver.color(0, true), silver.color(0, false)
	darkLightness, _, _ := darkPeak.OkLch()
	lightLightness, _, _ := lightPeak.OkLch()
	if darkLightness < 0.9 || lightLightness > 0.2 {
		t.Errorf("silver peaks at lightness %.2f on dark and %.2f on light; want near white and near black", darkLightness, lightLightness)
	}
	for name, p := range palettes {
		if p.still || p.sheen {
			continue
		}
		onLight, _, _ := p.color(0.3, false).OkLch()
		onDark, _, _ := p.color(0.3, true).OkLch()
		if onLight >= onDark {
			t.Errorf("%s is no darker on a light background: %.2f against %.2f", name, onLight, onDark)
		}
	}

	testrepo.New(t, 1)
	a := newTestApp(t)
	a.Update(tea.BackgroundColorMsg{Color: color.White})
	if a.darkBackground {
		t.Error("a white background should count as light")
	}
}
