//go:build ignore

// Render both icon sizes with the same SVG engine as the panel.
package main

import (
	"image/png"
	"log"
	"os"

	"github.com/egoist/mygo/ui"
)

func main() {
	render("AppIcon", 1024)
	render("status", 36)
}

func render(name string, size int) {
	data, err := os.ReadFile("assets/" + name + ".svg")
	if err != nil {
		log.Fatal(err)
	}
	icon := ui.MustParseSVG(data)
	img := ui.Render(func(c *ui.Context) {
		c.Root().Background(ui.Transparent)
		ui.Image(c, icon).Fill()
	}, size, size, 1)
	out, err := os.Create("assets/" + name + ".png")
	if err != nil {
		log.Fatal(err)
	}
	if err := png.Encode(out, img); err != nil {
		log.Fatal(err)
	}
	if err := out.Close(); err != nil {
		log.Fatal(err)
	}
}
