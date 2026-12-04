package mailutil

import "strings"

// NormalizeLocal canonicalizes a mailbox local-part for consistent storage and HTTP lookup.
func NormalizeLocal(raw string) string {
	s := strings.Trim(strings.ToLower(strings.TrimSpace(raw)), "@ \t\r\n")
	if i := strings.IndexByte(s, '@'); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	cleaned := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '.' || r == '_' {
			return r
		}
		return -1
	}, s)
	if strings.Trim(cleaned, ".") == "" {
		return ""
	}
	return cleaned
}

// HasCRLF reports whether s contains CR or LF characters.
func HasCRLF(s string) bool { return strings.ContainsAny(s, "\r\n") }

// SanitizeHeaderValue removes CR/LF/NUL characters and trims surrounding whitespace.
func SanitizeHeaderValue(v string) string {
	return strings.TrimSpace(strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "\x00", "").Replace(v))
}

// TruncateRunes limits s to at most max runes, appending "..." when truncated and max > 3.
func TruncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max <= 3 {
		return string(runes[:max])
	}
	return string(runes[:max-3]) + "..."
}

// ExtractSnippet collapses whitespace to single spaces and truncates to maxRunes.
func ExtractSnippet(text string, maxRunes int) string {
	return TruncateRunes(strings.Join(strings.Fields(text), " "), maxRunes)
}
