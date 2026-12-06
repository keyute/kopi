package tui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/color"
	"os"
	"path/filepath"

	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v2/styles"

	"github.com/keyute/kopi/internal/config"
)

// theme maps semantic roles to colours; call sites use roles, never hex.
type theme struct {
	accent, success, error, warning, muted, dim, text, userMessageBg, userCommandBg color.Color
	// heading, link and code colour assistant markdown, and heading and link
	// also the header art; codeTheme names the Chroma style for fenced code.
	heading, link, code color.Color
	codeTheme           string
	// codeFormatter is the Chroma formatter for fenced code: terminal16m for
	// hex colours, terminal16 to follow the terminal's palette.
	codeFormatter string
	// frame colours a dialog's rules.
	frame color.Color
}

func mocha() theme {
	return theme{
		accent:        lipgloss.Color("#cba6f7"),
		success:       lipgloss.Color("#a6e3a1"),
		error:         lipgloss.Color("#f38ba8"),
		warning:       lipgloss.Color("#f9e2af"),
		muted:         lipgloss.Color("#a6adc8"),
		dim:           lipgloss.Color("#6c7086"),
		text:          lipgloss.Color("#cdd6f4"),
		userMessageBg: lipgloss.Color("#313244"),
		userCommandBg: lipgloss.Color("#402f42"),
		heading:       lipgloss.Color("#fab387"),
		link:          lipgloss.Color("#89b4fa"),
		code:          lipgloss.Color("#94e2d5"),
		codeTheme:     "catppuccin-mocha",
		codeFormatter: "terminal16m",
		frame:         lipgloss.Color("#89b4fa"),
	}
}

func latte() theme {
	return theme{
		accent:        lipgloss.Color("#8839ef"),
		success:       lipgloss.Color("#40a02b"),
		error:         lipgloss.Color("#d20f39"),
		warning:       lipgloss.Color("#df8e1d"),
		muted:         lipgloss.Color("#6c6f85"),
		dim:           lipgloss.Color("#9ca0b0"),
		text:          lipgloss.Color("#4c4f69"),
		userMessageBg: lipgloss.Color("#ccd0da"),
		userCommandBg: lipgloss.Color("#ecd6de"),
		heading:       lipgloss.Color("#fe640b"),
		link:          lipgloss.Color("#1e66f5"),
		code:          lipgloss.Color("#179299"),
		codeTheme:     "catppuccin-latte",
		codeFormatter: "terminal16m",
		frame:         lipgloss.Color("#1e66f5"),
	}
}

// hexColors are a hex theme's colours, one per role.
type hexColors struct {
	accent, success, err, warning, muted, dim, text, userBg, userCmdBg, heading, link, code, frame string
}

// hexTheme builds a hex theme from its Chroma style and its colours.
func hexTheme(codeTheme string, c hexColors) theme {
	return theme{
		accent: lipgloss.Color(c.accent), success: lipgloss.Color(c.success), error: lipgloss.Color(c.err),
		warning: lipgloss.Color(c.warning), muted: lipgloss.Color(c.muted), dim: lipgloss.Color(c.dim),
		text: lipgloss.Color(c.text), userMessageBg: lipgloss.Color(c.userBg), userCommandBg: lipgloss.Color(c.userCmdBg),
		heading: lipgloss.Color(c.heading), link: lipgloss.Color(c.link), code: lipgloss.Color(c.code),
		codeTheme: codeTheme, codeFormatter: "terminal16m", frame: lipgloss.Color(c.frame),
	}
}

// ansiTheme maps roles to the terminal's own palette, so the user's terminal
// colours decide the look; text is the terminal default.
func ansiTheme(codeTheme, muted, dim, userBg string) theme {
	return theme{
		accent: lipgloss.Color("5"), success: lipgloss.Color("2"), error: lipgloss.Color("1"),
		warning: lipgloss.Color("3"), muted: lipgloss.Color(muted), dim: lipgloss.Color(dim),
		text: lipgloss.NoColor{}, userMessageBg: lipgloss.Color(userBg), userCommandBg: lipgloss.Color(userBg),
		heading: lipgloss.Color("3"), link: lipgloss.Color("4"), code: lipgloss.Color("6"),
		codeTheme: codeTheme, codeFormatter: "terminal16", frame: lipgloss.Color("4"),
	}
}

var builtinThemes = map[string]func() theme{
	"catppuccin-mocha": mocha,
	"catppuccin-latte": latte,
	// Catppuccin: mauve, green, red, yellow, subtext0, overlay0, text, surface0, peach, blue, teal.
	"catppuccin-frappe": func() theme {
		return hexTheme("catppuccin-frappe", hexColors{
			accent: "#ca9ee6", success: "#a6d189", err: "#e78284", warning: "#e5c890",
			muted: "#a5adce", dim: "#737994", text: "#c6d0f5",
			userBg: "#414559", userCmdBg: "#554c5e", heading: "#ef9f76",
			link: "#8caaee", code: "#81c8be", frame: "#8caaee",
		})
	},
	"catppuccin-macchiato": func() theme {
		return hexTheme("catppuccin-macchiato", hexColors{
			accent: "#c6a0f6", success: "#a6da95", err: "#ed8796", warning: "#eed49f",
			muted: "#a5adcb", dim: "#6e738d", text: "#cad3f5",
			userBg: "#363a4f", userCmdBg: "#4c4358", heading: "#f5a97f",
			link: "#8aadf4", code: "#8bd5ca", frame: "#8aadf4",
		})
	},
	// Gruvbox: bg1, fg, fg4/gray, red, green, yellow, purple, aqua, orange, blue.
	"gruvbox-dark": func() theme {
		return hexTheme("gruvbox", hexColors{
			accent: "#d3869b", success: "#b8bb26", err: "#fb4934", warning: "#fabd2f",
			muted: "#a89984", dim: "#928374", text: "#ebdbb2",
			userBg: "#3c3836", userCmdBg: "#533a36", heading: "#fe8019",
			link: "#83a598", code: "#8ec07c", frame: "#83a598",
		})
	},
	"gruvbox-light": func() theme {
		return hexTheme("gruvbox-light", hexColors{
			accent: "#8f3f71", success: "#79740e", err: "#9d0006", warning: "#b57614",
			muted: "#7c6f64", dim: "#928374", text: "#3c3836",
			userBg: "#ebdbb2", userCmdBg: "#e2c19d", heading: "#af3a03",
			link: "#076678", code: "#427b58", frame: "#076678",
		})
	},
	// Tokyo Night: purple, green, red, yellow, fg_dark, comment, fg, bg_highlight, orange, blue, cyan.
	"tokyonight-night": func() theme {
		return hexTheme("tokyonight-night", hexColors{
			accent: "#bb9af7", success: "#9ece6a", err: "#f7768e", warning: "#e0af68",
			muted: "#a9b1d6", dim: "#565f89", text: "#c0caf5",
			userBg: "#292e42", userCmdBg: "#42374b", heading: "#ff9e64",
			link: "#7aa2f7", code: "#7dcfff", frame: "#7aa2f7",
		})
	},
	"tokyonight-day": func() theme {
		return hexTheme("tokyonight-day", hexColors{
			accent: "#9854f1", success: "#587539", err: "#f52a65", warning: "#8c6c3e",
			muted: "#6172b0", dim: "#848cb5", text: "#3760bf",
			userBg: "#c4c8da", userCmdBg: "#cab5cc", heading: "#b15c00",
			link: "#2e7de9", code: "#007197", frame: "#2e7de9",
		})
	},
	// Rosé Pine: iris, foam/pine, love, gold, subtle, muted, text, overlay, rose.
	"rose-pine": func() theme {
		return hexTheme("rose-pine", hexColors{
			accent: "#c4a7e7", success: "#9ccfd8", err: "#eb6f92", warning: "#f6c177",
			muted: "#908caa", dim: "#6e6a86", text: "#e0def4",
			userBg: "#26233a", userCmdBg: "#3e2c45", heading: "#ebbcba",
			link: "#9ccfd8", code: "#31748f", frame: "#9ccfd8",
		})
	},
	"rose-pine-dawn": func() theme {
		return hexTheme("rose-pine-dawn", hexColors{
			accent: "#907aa9", success: "#286983", err: "#b4637a", warning: "#ea9d34",
			muted: "#797593", dim: "#9893a5", text: "#575279",
			userBg: "#f2e9e1", userCmdBg: "#ebd9d5", heading: "#d7827e",
			link: "#286983", code: "#56949f", frame: "#286983",
		})
	},
	// Solarized: violet, green, red, yellow, base1/base01, base01/base1, base0/base00, base02/base2, orange, blue, cyan.
	"solarized-dark": func() theme {
		return hexTheme("solarized-dark", hexColors{
			accent: "#6c71c4", success: "#859900", err: "#dc322f", warning: "#b58900",
			muted: "#93a1a1", dim: "#586e75", text: "#839496",
			userBg: "#073642", userCmdBg: "#213640", heading: "#cb4b16",
			link: "#268bd2", code: "#2aa198", frame: "#268bd2",
		})
	},
	"solarized-light": func() theme {
		return hexTheme("solarized-light", hexColors{
			accent: "#6c71c4", success: "#859900", err: "#dc322f", warning: "#b58900",
			muted: "#586e75", dim: "#93a1a1", text: "#657b83",
			userBg: "#eee8d5", userCmdBg: "#ecd2c1", heading: "#cb4b16",
			link: "#268bd2", code: "#2aa198", frame: "#268bd2",
		})
	},
	// Dracula has no subtext shade, so muted is a lightened comment colour.
	"dracula": func() theme {
		return hexTheme("dracula", hexColors{
			accent: "#bd93f9", success: "#50fa7b", err: "#ff5555", warning: "#f1fa8c",
			muted: "#9aa5ce", dim: "#6272a4", text: "#f8f8f2",
			userBg: "#44475a", userCmdBg: "#5a4959", heading: "#ffb86c",
			link: "#8be9fd", code: "#ff79c6", frame: "#8be9fd",
		})
	},
	"ansi-dark":  func() theme { return ansiTheme("native", "7", "8", "0") },
	"ansi-light": func() theme { return ansiTheme("xcode", "0", "8", "7") },
}

// Themes are the dark and light themes a session draws with; build them with
// LoadThemes.
type Themes struct{ dark, light theme }

// themeFile is a custom theme: a built-in theme with some roles and the
// code style replaced.
type themeFile struct {
	Base      string            `json:"base"`
	Colors    map[string]string `json:"colors"`
	CodeTheme string            `json:"codeTheme"`
}

// LoadThemes resolves the dark and light theme names: a built-in name is the
// built-in, any other is dir/<name>.json.
func LoadThemes(dir, dark, light string) (Themes, error) {
	d, err := loadTheme(dir, dark)
	if err != nil {
		return Themes{}, fmt.Errorf("failed to load theme %q: %w", dark, err)
	}
	l, err := loadTheme(dir, light)
	if err != nil {
		return Themes{}, fmt.Errorf("failed to load theme %q: %w", light, err)
	}
	return Themes{dark: d, light: l}, nil
}

func loadTheme(dir, name string) (theme, error) {
	if b, ok := builtinThemes[name]; ok {
		return b(), nil
	}
	path := filepath.Join(dir, name+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		return theme{}, fmt.Errorf("failed to read %s: %w", path, err)
	}
	var f themeFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return theme{}, fmt.Errorf("failed to parse %s: %w", path, err)
	}
	build, ok := builtinThemes[f.Base]
	if !ok {
		return theme{}, fmt.Errorf("%s: unknown base %q", path, f.Base)
	}
	th := build()
	roles := th.roles()
	for role, value := range f.Colors {
		slot, ok := roles[role]
		if !ok {
			return theme{}, fmt.Errorf("%s: unknown colour role %q", path, role)
		}
		if err := config.ValidLiteralColor(value); err != nil {
			return theme{}, fmt.Errorf("%s: colour %q: %w", path, role, err)
		}
		*slot = lipgloss.Color(value)
	}
	if f.CodeTheme != "" {
		if _, ok := styles.Registry[f.CodeTheme]; !ok {
			return theme{}, fmt.Errorf("%s: unknown codeTheme %q", path, f.CodeTheme)
		}
		th.codeTheme = f.CodeTheme
	}
	return th, nil
}

// roles addresses each colour role by its config.ThemeRoles name.
func (t *theme) roles() map[string]*color.Color {
	return map[string]*color.Color{
		"accent": &t.accent, "success": &t.success, "error": &t.error, "warning": &t.warning,
		"muted": &t.muted, "dim": &t.dim, "text": &t.text, "userMessageBg": &t.userMessageBg, "userCommandBg": &t.userCommandBg,
		"heading": &t.heading, "link": &t.link, "code": &t.code, "frame": &t.frame,
	}
}

func fg(c color.Color) lipgloss.Style { return lipgloss.NewStyle().Foreground(c) }
