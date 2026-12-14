package style

import (
	"image/color"
	"math"
)

// Contrast is the WCAG contrast ratio of two colors, from 1 (the same) to 21
// (black on white).
func Contrast(a, b color.Color) float64 {
	la, lb := luminance(a), luminance(b)
	return (max(la, lb) + 0.05) / (min(la, lb) + 0.05)
}

func luminance(c color.Color) float64 {
	r, g, b, _ := c.RGBA()
	linear := func(v uint32) float64 {
		s := float64(v>>8) / 255
		if s <= 0.04045 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*linear(r) + 0.7152*linear(g) + 0.0722*linear(b)
}

// Mix is the color percent of the way from one color to another.
func Mix(from, to color.Color, percent int) color.Color {
	r1, g1, b1, _ := from.RGBA()
	r2, g2, b2, _ := to.RGBA()
	channel := func(a, b uint32) uint8 {
		return uint8((int(a>>8)*(100-percent) + int(b>>8)*percent + 50) / 100)
	}
	return color.RGBA{channel(r1, r2), channel(g1, g2), channel(b1, b2), 255}
}

// Readable is c, made lighter on a dark background or darker on a light one
// only as far as it takes to reach ratio against it, which keeps its hue. A
// color that reaches it already is returned as it is. Black or white reaches
// at least 4.5 on any background.
func Readable(c, background color.Color, ratio float64) color.Color {
	var limit color.Color = color.RGBA{255, 255, 255, 255}
	if black := (color.RGBA{0, 0, 0, 255}); Contrast(black, background) > Contrast(limit, background) {
		limit = black
	}
	for percent := 0; percent < 100; percent++ {
		mixed := c
		if percent > 0 {
			mixed = Mix(c, limit, percent)
		}
		if Contrast(mixed, background) >= ratio {
			return mixed
		}
	}
	return limit
}
