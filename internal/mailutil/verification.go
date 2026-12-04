package mailutil

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	verificationLabelRe = regexp.MustCompile(`(?is)(?:验证码|校验码|动态码|安全码|登录码|confirm(?:ation)?\s+code|auth(?:entication)?\s+code|verification\s+code|security\s+code|one[- ]time\s+(?:password|code)|passcode|otp)`)
	verificationCandRe  = regexp.MustCompile(`^[^0-9]{0,40}([0-9]{3,4}[- ][0-9]{3,4}|[0-9]{4,8})`)
)

// FindVerificationCode returns a likely 4-8 digit verification code near an explicit label.
func FindVerificationCode(subject, body string) string {
	text := subject + "\n" + body
	for _, span := range verificationLabelRe.FindAllStringIndex(text, -1) {
		rest := text[span[1]:]
		loc := verificationCandRe.FindStringSubmatchIndex(rest)
		if len(loc) < 4 {
			continue
		}
		rawCode, afterIdx := rest[loc[2]:loc[3]], loc[3]
		if afterIdx < len(rest) {
			next := rest[afterIdx]
			if next >= '0' && next <= '9' {
				continue
			}
			if (next == '-' || next == '/' || next == '.' || (next == ' ' && strings.ContainsAny(rawCode, "- "))) &&
				afterIdx+1 < len(rest) && unicode.IsDigit(rune(rest[afterIdx+1])) {
				continue
			}
		}
		if code := strings.NewReplacer("-", "", " ", "").Replace(rawCode); len(code) >= 4 && len(code) <= 8 {
			return code
		}
	}
	return ""
}
