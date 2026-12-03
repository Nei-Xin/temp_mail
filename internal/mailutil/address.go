package mailutil

import "strings"

// NormalizeLocal canonicalizes a mailbox local-part for consistent storage and HTTP lookup.
// It strips surrounding whitespace and '@', lowercases, drops any domain or '+tag' suffix,
// keeps only [a-z0-9._-], and rejects all-dot path-traversal segments such as "." or "..".
func NormalizeLocal(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.Trim(s, "@ \t\r\n")
	if i := strings.IndexByte(s, '@'); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '.' || ch == '_' {
			b.WriteByte(ch)
		}
	}
	cleaned := b.String()
	if strings.Trim(cleaned, ".") == "" {
		return ""
	}
	return cleaned
}

// HasCRLF reports whether s contains CR or LF characters that could enable header injection.
func HasCRLF(s string) bool {
	return strings.ContainsAny(s, "\r\n")
}

// SanitizeHeaderValue removes CR/LF/NUL characters and trims surrounding whitespace.
func SanitizeHeaderValue(v string) string {
	v = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "\x00", "").Replace(v)
	return strings.TrimSpace(v)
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

// ExtractSnippet collapses whitespace in text to single spaces and truncates to maxRunes.
func ExtractSnippet(text string, maxRunes int) string {
	normalized := strings.Join(strings.Fields(text), " ")
	return TruncateRunes(normalized, maxRunes)
}
