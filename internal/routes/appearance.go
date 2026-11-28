package routes

import (
	"regexp"
	"strings"
)

var themeNames = []string{
	"default", "nord", "dracula", "monokai", "solarized", "catppuccin", "tokyo-night",
	"one-dark", "github", "gruvbox", "night-owl", "rose-pine", "ayu", "ristretto", "light",
}

var themeAliases = map[string]string{
	"auto": "default", "monokai_pro": "monokai", "monokai-pro": "monokai",
	"solarized_dark": "solarized", "solarized-dark": "solarized", "solarized_light": "solarized",
	"github_dark": "github", "github-dark": "github", "github_light": "github",
	"system": "default", "dark": "default-dark",
}

var tintNames = map[string]string{
	"black": "black", "silver": "silver", "gray": "gray", "white": "white", "maroon": "maroon",
	"red": "red", "purple": "purple", "fuchsia": "fuchsia", "green": "green", "lime": "lime",
	"olive": "olive", "yellow": "yellow", "navy": "navy", "blue": "blue", "teal": "teal",
	"aqua": "aqua", "orange": "orange", "pink": "pink", "transparent": "transparent",
}

var hexTint = regexp.MustCompile(`(?i)^#?([0-9a-f]{3}|[0-9a-f]{6})$`)

func availableThemeNames() []string {
	out := make([]string, 0, len(themeNames))
	for _, name := range themeNames {
		out = append(out, "• `"+name+"`")
	}
	return out
}

func resolveTheme(input string) (string, bool) {
	value := strings.ToLower(strings.TrimSpace(input))
	if alias, ok := themeAliases[value]; ok {
		value = alias
	}
	for _, name := range themeNames {
		if value == name {
			return name, true
		}
	}
	return "", false
}

func isTintClear(input string) bool {
	switch strings.ToLower(strings.TrimSpace(input)) {
	case "off", "clear", "none", "reset", "default":
		return true
	default:
		return false
	}
}

func normaliseTint(input string) (string, bool) {
	value := strings.TrimSpace(input)
	lower := strings.ToLower(value)
	if color, ok := tintNames[lower]; ok {
		return color, true
	}
	match := hexTint.FindStringSubmatch(value)
	if len(match) != 2 {
		return "", false
	}
	digits := strings.ToLower(match[1])
	if len(digits) == 3 {
		digits = string([]byte{digits[0], digits[0], digits[1], digits[1], digits[2], digits[2]})
	}
	return "#" + digits, true
}
