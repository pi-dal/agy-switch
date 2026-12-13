//go:build darwin

package main

import (
	_ "embed"

	"github.com/egoist/mygo/ui"
)

//go:embed assets/status.svg
var mark []byte
var fishIcon = ui.MustParseSVG(mark)

// The blue ink is used for actions, the vermilion stamp marks the active login.
func stationery(c *ui.Context) *ui.Theme {
	t := *c.Theme()
	if t.Dark {
		t.Background = ui.Hex("#21292e")
		t.Surface = ui.Hex("#2b353b")
		t.SurfaceHover = ui.Hex("#32424c")
		t.Selection = ui.Hex("#3b3230")
		t.Border = ui.Hex("#4c5555")
		t.Text, t.TextMuted = ui.Hex("#faf3df"), ui.Hex("#c6c3b6")
		t.Accent = ui.Hex("#a4c8dd")
		t.Success, t.Warning, t.Danger = ui.Hex("#92b99d"), ui.Hex("#e4b263"), ui.Hex("#ff9478")
	} else {
		t.Background = ui.Hex("#f7f2e6")
		t.Surface = ui.Hex("#fffdf6")
		t.SurfaceHover = ui.Hex("#f1f6f4")
		t.Selection = ui.Hex("#fff7eb")
		t.Border = ui.Hex("#ded9c9")
		t.Text, t.TextMuted = ui.Hex("#243749"), ui.Hex("#64635b")
		t.Accent = ui.Hex("#335b75")
		t.Success, t.Warning, t.Danger = ui.Hex("#59866e"), ui.Hex("#c78a32"), ui.Hex("#b23e2a")
	}
	t.Focus, t.AccentText = t.Accent, t.Background
	c.SetTheme(&t)
	return &t
}

func gridPaper(p *ui.Painter, r ui.Rect) {
	ink := p.Theme().Accent
	ink.A = 23
	for x := r.X + 7; x < r.X+r.W; x += 14 {
		p.Line(x, r.Y, x, r.Y+r.H, .5, ink)
	}
	for y := r.Y + 7; y < r.Y+r.H; y += 14 {
		p.Line(r.X, y, r.X+r.W, y, .5, ink)
	}
}

func dottedRule(p *ui.Painter, r ui.Rect) {
	for x := r.X; x < r.X+r.W-2; x += 4 {
		p.Line(x, r.Y-6, x+1.5, r.Y-6, .8, p.Theme().Border)
	}
}
