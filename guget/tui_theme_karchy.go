package main

import (
	"errors"
	"fmt"
	"image/color"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/toml"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// karchyColors are the keys guget reads of a karchy theme's colors.toml.
type karchyColors struct {
	Background string `toml:"background"`
	Foreground string `toml:"foreground"`
	Muted      string `toml:"muted"`
	Accent     string `toml:"accent"`
	Green      string `toml:"green"`
	Yellow     string `toml:"yellow"`
	Red        string `toml:"red"`
	Magenta    string `toml:"magenta"`
	Cyan       string `toml:"cyan"`
}

// karchyDefault is nulifyer, karchy's own theme, for a computer without
// karchy.
var karchyDefault = karchyColors{
	Background: "#202020",
	Foreground: "#ddc7a1",
	Muted:      "#746a62",
	Accent:     "#d8a657",
	Green:      "#a9b665",
	Yellow:     "#d8a657",
	Red:        "#ea6962",
	Magenta:    "#d3869b",
	Cyan:       "#89b482",
}

// karchyTheme is the theme applied on this computer by `karchy theme set`,
// or karchyDefault where there is none.
func karchyTheme() Theme {
	fallback, _ := karchyDefault.theme()
	home, err := os.UserHomeDir()
	if err != nil {
		return fallback
	}
	path := filepath.Join(home, ".local", "state", "karchy", "current", "theme", "colors.toml")
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fallback
	}
	var colors karchyColors
	if err == nil {
		err = toml.Decode(data, &colors)
	}
	var theme Theme
	if err == nil {
		theme, err = colors.theme()
	}
	if err != nil {
		logging.Warn("Cannot read the karchy theme, using its default colors: %s: %v", path, err)
		return fallback
	}
	return theme
}

func (c karchyColors) theme() (Theme, error) {
	var err error
	parse := func(key, value string) color.Color {
		parsed := style.Color(value)
		if _, ok := parsed.(style.NoColor); ok && err == nil {
			err = fmt.Errorf("%s is %q, not a color such as #d8a657", key, value)
		}
		return parsed
	}
	t := Theme{
		Background: parse("background", c.Background),
		Text:       parse("foreground", c.Foreground),
		Muted:      parse("muted", c.Muted),
		Accent:     parse("accent", c.Accent),
		Green:      parse("green", c.Green),
		Yellow:     parse("yellow", c.Yellow),
		Red:        parse("red", c.Red),
		Purple:     parse("magenta", c.Magenta),
		Cyan:       parse("cyan", c.Cyan),
	}
	if err != nil {
		return Theme{}, err
	}
	// A karchy theme has no key for these two on every theme.
	t.Subtle = style.Mix(t.Text, t.Background, 25)
	t.Border = style.Mix(t.Background, t.Text, 30)
	return t, nil
}
