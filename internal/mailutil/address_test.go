package mailutil

import "testing"

func TestNormalizeLocal(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"Alice+newsletter@Example.COM", "alice"},
		{"  Bob.Smith_01@domain.org  ", "bob.smith_01"},
		{"@simple", "simple"},
		{"+onlytag", ""},
		{".", ""},
		{"..", ""},
		{"...", ""},
		{"a!b$c", "abc"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := NormalizeLocal(tt.in); got != tt.want {
			t.Errorf("NormalizeLocal(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestHeaderSanitizeAndCRLF(t *testing.T) {
	if !HasCRLF("hello\r\nBcc: evil@example.com") {
		t.Fatal("expected CRLF detection")
	}
	if HasCRLF("normal subject") {
		t.Fatal("unexpected CRLF detection")
	}
	got := SanitizeHeaderValue("  Subject\r\nBcc: evil@example.com\x00  ")
	if got != "Subject Bcc: evil@example.com" {
		t.Fatalf("SanitizeHeaderValue = %q", got)
	}
}

func TestTruncateAndExtractSnippet(t *testing.T) {
	if got := TruncateRunes("hello world", 8); got != "hello..." {
		t.Fatalf("TruncateRunes = %q", got)
	}
	if got := ExtractSnippet("  Hello \n\t  world   from \r\n Go  ", 20); got != "Hello world from Go" {
		t.Fatalf("ExtractSnippet = %q", got)
	}
}
