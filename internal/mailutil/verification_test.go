package mailutil

import "testing"

func TestFindVerificationCode(t *testing.T) {
	tests := []struct {
		name    string
		subject string
		body    string
		want    string
	}{
		{name: "Chinese", subject: "您的验证码", body: "123456，请在三分钟内使用", want: "123456"},
		{name: "English", body: "Your verification code is 482901", want: "482901"},
		{name: "OTP", body: "OTP: 7788", want: "7788"},
		{name: "Unlabelled number", body: "Order 123456 has shipped", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FindVerificationCode(tt.subject, tt.body); got != tt.want {
				t.Fatalf("FindVerificationCode() = %q, want %q", got, tt.want)
			}
		})
	}
}
