package smtpclient

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"temp_mail/internal/mailutil"
)

func TestBuildMessageQuotedPrintableAndUTF8Subject(t *testing.T) {
	c := NewClient("example.com")
	raw, err := c.buildMessage(builtMessageInput{
		fromHeader: "sender@example.com",
		toHeaders:  []string{"recv@remote.org"},
		subject:    "测试中文标题 = 100%",
		body:       "链接: https://example.com/?a=1&b=2\n你好世界",
		html:       `<p style="color:red">点击 <a href="https://example.com/?x=1">这里</a></p>`,
	})
	if err != nil {
		t.Fatal(err)
	}

	parsed, err := mailutil.ParseMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Headers["Subject"] != "测试中文标题 = 100%" {
		t.Fatalf("Subject = %q", parsed.Headers["Subject"])
	}
	if !strings.Contains(parsed.Text, "https://example.com/?a=1&b=2") || !strings.Contains(parsed.Text, "你好世界") {
		t.Fatalf("Text round-trip failed: %q", parsed.Text)
	}
	if !strings.Contains(parsed.HTML, `<a href="https://example.com/?x=1">`) {
		t.Fatalf("HTML round-trip failed: %q", parsed.HTML)
	}
}

func TestSendRejectsHeaderInjection(t *testing.T) {
	c := NewClient("example.com")
	if err := c.Send(Message{
		From:    "a@example.com\r\nBcc: evil@attacker.com",
		To:      []string{"b@other.com"},
		Subject: "Test",
		Body:    "Hi",
	}); err == nil {
		t.Fatal("expected CRLF in From to be rejected")
	}

	if err := c.Send(Message{
		From:    "a@example.com",
		To:      []string{"b@other.com\r\nBcc: evil@attacker.com"},
		Subject: "Test",
		Body:    "Hi",
	}); err == nil {
		t.Fatal("expected CRLF in To to be rejected")
	}
}

func TestSendLocalDeliverShortCircuit(t *testing.T) {
	var gotLocal, gotFrom string
	var gotRaw []byte
	c := NewClient("example.com", WithLocalDeliver(func(local, from string, raw []byte) error {
		gotLocal = local
		gotFrom = from
		gotRaw = raw
		return nil
	}))

	err := c.Send(Message{
		From:    "alice@example.com",
		To:      []string{"Bob@EXAMPLE.COM"},
		Subject: "Loopback",
		Body:    "Direct local delivery",
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotLocal != "Bob" && strings.ToLower(gotLocal) != "bob" {
		t.Fatalf("gotLocal = %q", gotLocal)
	}
	if gotFrom != "alice@example.com" || !strings.Contains(string(gotRaw), "Direct local delivery") {
		t.Fatalf("unexpected local deliver args: from=%q raw=%q", gotFrom, string(gotRaw))
	}
}

func TestSendViaRelayWithAuthAndBrokenSTARTTLSFallback(t *testing.T) {
	// Mock SMTP server supporting AUTH PLAIN
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var mu sync.Mutex
	var gotAuth, gotData string
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		rw := bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
		writeLine := func(s string) {
			_, _ = rw.WriteString(s + "\r\n")
			_ = rw.Flush()
		}
		writeLine("220 mock.relay ESMTP")
		for {
			line, err := rw.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			upper := strings.ToUpper(line)
			switch {
			case strings.HasPrefix(upper, "EHLO") || strings.HasPrefix(upper, "HELO"):
				writeLine("250-mock.relay")
				writeLine("250 AUTH PLAIN")
			case strings.HasPrefix(upper, "AUTH PLAIN"):
				mu.Lock()
				gotAuth = line
				mu.Unlock()
				writeLine("235 Authentication succeeded")
			case strings.HasPrefix(upper, "MAIL FROM:"):
				writeLine("250 OK")
			case strings.HasPrefix(upper, "RCPT TO:"):
				writeLine("250 OK")
			case upper == "DATA":
				writeLine("354 End data with <CR><LF>.<CR><LF>")
				var sb strings.Builder
				for {
					dline, derr := rw.ReadString('\n')
					if derr != nil {
						return
					}
					if strings.TrimRight(dline, "\r\n") == "." {
						break
					}
					sb.WriteString(dline)
				}
				mu.Lock()
				gotData = sb.String()
				mu.Unlock()
				writeLine("250 Queued")
			case upper == "QUIT":
				writeLine("221 Bye")
				return
			default:
				writeLine("250 OK")
			}
		}
	}()

	host, port, _ := net.SplitHostPort(ln.Addr().String())
	c := NewClient("example.com",
		WithRelay(RelayConfig{Host: host, Port: port, Username: "user1", Password: "secret"}),
		WithTimeouts(2*time.Second, 2*time.Second),
	)
	if !c.RelayEnabled() {
		t.Fatal("expected RelayEnabled true")
	}

	if err := c.Send(Message{
		From:    "me@example.com",
		To:      []string{"you@external.org"},
		Subject: "Via Relay",
		Body:    "Hello relay",
	}); err != nil {
		t.Fatal(err)
	}
	<-done

	mu.Lock()
	defer mu.Unlock()
	if gotAuth == "" {
		t.Fatal("expected AUTH PLAIN to be sent")
	}
	if !strings.Contains(gotData, "Subject: Via Relay") || !strings.Contains(gotData, "Hello relay") {
		t.Fatalf("unexpected DATA: %q", gotData)
	}

	// Test opportunistic STARTTLS failure reconnects over plaintext in direct mode
	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln2.Close()

	connCount := 0
	var gotPlainData string
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		for i := 0; i < 2; i++ {
			conn, err := ln2.Accept()
			if err != nil {
				return
			}
			connCount++
			attempt := connCount
			func() {
				defer conn.Close()
				rw := bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
				writeLine := func(s string) {
					_, _ = rw.WriteString(s + "\r\n")
					_ = rw.Flush()
				}
				writeLine("220 mock.mx ESMTP")
				for {
					line, err := rw.ReadString('\n')
					if err != nil {
						return
					}
					line = strings.TrimRight(line, "\r\n")
					upper := strings.ToUpper(line)
					switch {
					case strings.HasPrefix(upper, "EHLO") || strings.HasPrefix(upper, "HELO"):
						writeLine("250-mock.mx")
						writeLine("250 STARTTLS")
					case upper == "STARTTLS":
						if attempt == 1 {
							writeLine("454 TLS temporarily unavailable")
							return
						}
					case strings.HasPrefix(upper, "MAIL FROM:") || strings.HasPrefix(upper, "RCPT TO:"):
						writeLine("250 OK")
					case upper == "DATA":
						writeLine("354 Go ahead")
						var sb strings.Builder
						for {
							dline, derr := rw.ReadString('\n')
							if derr != nil {
								return
							}
							if strings.TrimRight(dline, "\r\n") == "." {
								break
							}
							sb.WriteString(dline)
						}
						gotPlainData = sb.String()
						writeLine("250 OK")
					case upper == "QUIT":
						writeLine("221 Bye")
						return
					default:
						writeLine("250 OK")
					}
				}
			}()
		}
	}()

	host2, port2, _ := net.SplitHostPort(ln2.Addr().String())
	c2 := NewClient("example.com", WithTimeouts(2*time.Second, 2*time.Second))
	err = c2.sendToHost(host2, port2, "a@example.com", []string{"b@other.org"}, []byte(fmt.Sprintf("Subject: Fallback\r\n\r\nBody")))
	if err != nil {
		t.Fatalf("expected plaintext fallback to succeed, got %v", err)
	}
	<-done2
	if connCount != 2 || !strings.Contains(gotPlainData, "Fallback") {
		t.Fatalf("expected 2 connections and delivered body, connCount=%d data=%q", connCount, gotPlainData)
	}
}
