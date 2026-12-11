package runview

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
)

var (
	jsonKey    = lipgloss.NewStyle().Foreground(lipgloss.Color("4"))
	jsonString = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	jsonNumber = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	jsonLit    = lipgloss.NewStyle().Foreground(lipgloss.Color("5"))
)

// highlight renders a decoded JSON value as indented, coloured JSON. Each
// line after the first starts with prefix.
func highlight(v any, prefix string) string {
	var b strings.Builder
	writeJSON(&b, v, prefix)
	return b.String()
}

func writeJSON(b *strings.Builder, v any, indent string) {
	inner := indent + "  "
	switch v := v.(type) {
	case map[string]any:
		if len(v) == 0 {
			b.WriteString(faint.Render("{}"))
			return
		}
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		b.WriteString(faint.Render("{") + "\n")
		for i, k := range keys {
			b.WriteString(inner + jsonKey.Render(quote(k)) + faint.Render(": "))
			writeJSON(b, v[k], inner)
			if i < len(keys)-1 {
				b.WriteString(faint.Render(","))
			}
			b.WriteString("\n")
		}
		b.WriteString(indent + faint.Render("}"))
	case []any:
		if len(v) == 0 {
			b.WriteString(faint.Render("[]"))
			return
		}
		b.WriteString(faint.Render("[") + "\n")
		for i, e := range v {
			b.WriteString(inner)
			writeJSON(b, e, inner)
			if i < len(v)-1 {
				b.WriteString(faint.Render(","))
			}
			b.WriteString("\n")
		}
		b.WriteString(indent + faint.Render("]"))
	case string:
		b.WriteString(jsonString.Render(quote(v)))
	case bool, nil:
		b.WriteString(jsonLit.Render(literal(v)))
	default:
		data, _ := json.Marshal(v)
		b.WriteString(jsonNumber.Render(string(data)))
	}
}

func literal(v any) string {
	if v == nil {
		return "null"
	}
	return fmt.Sprint(v)
}

func quote(s string) string {
	data, _ := json.Marshal(s)
	return string(data)
}
