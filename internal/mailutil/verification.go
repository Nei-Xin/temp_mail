package mailutil

import "regexp"

var verificationCodePattern = regexp.MustCompile(`(?is)(?:验证码|校验码|动态码|verification\s+code|security\s+code|one[- ]time\s+(?:password|code)|otp)[^0-9]{0,40}([0-9]{4,8})`)

// FindVerificationCode returns a likely 4-8 digit verification code only when
// it appears near an explicit verification-code label.
func FindVerificationCode(subject, body string) string {
	match := verificationCodePattern.FindStringSubmatch(subject + "\n" + body)
	if len(match) < 2 {
		return ""
	}
	return match[1]
}
