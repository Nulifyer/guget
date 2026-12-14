package main

import (
	"encoding/json"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	style "github.com/nulifyer/guget/internal/ui/style"
)

// themeHome gives the test a home directory whose applied karchy theme is
// colors, or none when colors is "".
func themeHome(t *testing.T, colors string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if colors == "" {
		return
	}
	dir := filepath.Join(home, ".local", "state", "karchy", "current", "theme")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "colors.toml"), []byte(colors), 0o644); err != nil {
		t.Fatal(err)
	}
}

func checkReadable(t *testing.T, theme Theme) {
	t.Helper()
	for name, c := range map[string]color.Color{
		"Text": theme.Text, "Subtle": theme.Subtle, "Muted": theme.Muted, "Accent": theme.Accent,
		"Green": theme.Green, "Yellow": theme.Yellow, "Red": theme.Red, "Purple": theme.Purple, "Cyan": theme.Cyan,
	} {
		if got := style.Contrast(c, theme.Background); got < minTextContrast {
			t.Errorf("%s %v has contrast %.2f, want at least %v", name, c, got, minTextContrast)
		}
	}
	if got := style.Contrast(theme.Border, theme.Background); got < minBorderContrast {
		t.Errorf("Border has contrast %.2f, want at least %v", got, minBorderContrast)
	}
}

func TestEveryThemeIsReadable(t *testing.T) {
	themeHome(t, "")
	for _, name := range validThemeNames {
		t.Run(name, func(t *testing.T) {
			if _, ok := themes[name]; !ok && name != "auto" && name != "karchy" {
				t.Fatal("no palette")
			}
			checkReadable(t, resolveTheme(name))
		})
	}
}

const lightKarchyColors = `# comment
mode = "light"
accent = "#205ea6"
muted = "#b7b5ac"
background = "#fffcf0"
foreground = "#100f0f"
red = "#d14d41"
yellow = "#d0a215"
green = "#879a39"
cyan = "#3aa99f"
blue = "#205ea6"
magenta = "#ce5d97"
`

func TestKarchyThemeFollowsTheAppliedTheme(t *testing.T) {
	themeHome(t, lightKarchyColors)
	theme := resolveTheme("karchy")
	if theme.Background != style.Color("#fffcf0") || theme.Text != style.Color("#100f0f") || theme.Accent != style.Color("#205ea6") {
		t.Fatalf("theme = %+v, want the applied theme's colors", theme)
	}
	checkReadable(t, theme)
}

func TestKarchyThemeWithoutAUsableAppliedTheme(t *testing.T) {
	for name, colors := range map[string]string{
		"none applied": "",
		"missing key":  strings.Replace(lightKarchyColors, "accent", "other", 1),
		"not a color":  strings.Replace(lightKarchyColors, "#205ea6", "blue", 1),
		"not TOML":     "accent = ",
	} {
		t.Run(name, func(t *testing.T) {
			themeHome(t, colors)
			if theme := resolveTheme("karchy"); theme.Accent != style.Color("#d8a657") || theme.Background != style.Color("#202020") {
				t.Fatalf("theme = %+v, want karchy's default colors", theme)
			}
		})
	}
}

// The VS Code extension lists the themes in its settings schema.
func TestExtensionOffersEveryTheme(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "vscode-guget", "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Contributes struct {
			Configuration struct {
				Properties map[string]struct{ Enum []string }
			}
		}
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if got := manifest.Contributes.Configuration.Properties["guget.theme"].Enum; !slices.Equal(got, validThemeNames) {
		t.Fatalf("extension themes = %v, want %v", got, validThemeNames)
	}
}
