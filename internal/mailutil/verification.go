package mailutil

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	verificationLabelPattern     = regexp.MustCompile(`(?is)(?:验证码|校验码|动态码|安全码|登录码|confirm(?:ation)?\s+code|auth(?:entication)?\s+code|verification\s+code|security\s+code|one[- ]time\s+(?:password|code)|passcode|otp)`)
	verificationCandidatePattern = regexp.MustCompile(`^[^0-9]{0,40}([0-9]{3,4}[- ][0-9]{3,4}|[0-9]{4,8})`)
)

// FindVerificationCode returns a likely 4-8 digit verification code only when
// it appears near an explicit verification-code label.
func FindVerificationCode(subject, body string) string {
	text := subject + "\n" + body
	labelMatches := verificationLabelPattern.FindAllStringIndex(text, -1)
	for _, span := range labelMatches {
		rest := text[span[1]:]
		loc := verificationCandidatePattern.FindStringSubmatchIndex(rest)
		if len(loc) < 4 {
			continue
		}
		rawCode := rest[loc[2]:loc[3]]
		afterIdx := loc[3]
		if afterIdx < len(rest) {
			next := rest[afterIdx]
			// Reject 9+ digit sequences (e.g. order IDs or timestamps) and date/multi-part sequences like 2026-12-03.
			if next >= '0' && next <= '9' {
				continue
			}
			if (next == '-' || next == '/' || next == '.' || (next == ' ' && strings.ContainsAny(rawCode, "- "))) &&
				afterIdx+1 < len(rest) && unicode.IsDigit(rune(rest[afterIdx+1])) {
				continue
			}
		}
		normalized := strings.NewReplacer("-", "", " ", "").Replace(rawCode)
		if len(normalized) >= 4 && len(normalized) <= 8 {
			return normalized
		}
	}
	return ""
}
