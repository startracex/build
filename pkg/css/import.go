package css

import "strings"

// InlineImport wraps the text an @import pulls in with the at-rules its condition asks for:
// layer, then supports, then media, outermost first, the way the cascade reads them.
func InlineImport(text, condition string) string {
	open, count := importWrappers(condition)
	if count == 0 {
		return text
	}
	var out strings.Builder
	for _, at := range open {
		out.WriteString(at)
		out.WriteString("\n")
	}
	out.WriteString(text)
	if !strings.HasSuffix(text, "\n") {
		out.WriteString("\n")
	}
	out.WriteString(strings.Repeat("}\n", count))
	return out.String()
}

// importWrappers turns an @import condition into the at-rules that reproduce it, outermost first.
func importWrappers(condition string) ([]string, int) {
	var open []string
	rest := strings.TrimSpace(condition)
	if inner, tail, ok := takeCall(rest, "layer"); ok {
		open = append(open, "@layer "+inner+" {")
		rest = strings.TrimSpace(tail)
	}
	if inner, tail, ok := takeCall(rest, "supports"); ok {
		if !strings.HasPrefix(inner, "(") {
			inner = "(" + inner + ")"
		}
		open = append(open, "@supports "+inner+" {")
		rest = strings.TrimSpace(tail)
	}
	if rest != "" {
		open = append(open, "@media "+rest+" {")
	}
	return open, len(open)
}

// takeCall splits "name(inner) rest" into its parenthesized body and what follows.
func takeCall(s, name string) (string, string, bool) {
	if len(s) < len(name)+1 || !strings.EqualFold(s[:len(name)], name) || s[len(name)] != '(' {
		return "", s, false
	}
	depth := 0
	for i := len(name); i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return strings.TrimSpace(s[len(name)+1 : i]), s[i+1:], true
			}
		}
	}
	return "", s, false
}

// StripCharset drops @charset rules, which are only valid at the very start of a stylesheet,
// so inlined text can be placed where the rule would no longer be valid.
func StripCharset(text string) string {
	for {
		trimmed := strings.TrimLeft(text, " \t\r\n\f")
		if !strings.HasPrefix(strings.ToLower(trimmed), "@charset") {
			return text
		}
		_, after, ok := strings.Cut(trimmed, ";")
		if !ok {
			return text
		}
		text = after
	}
}
