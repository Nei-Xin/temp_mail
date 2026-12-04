package smtpserver

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	stdmail "net/mail"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"temp_mail/internal/mailutil"
	"temp_mail/internal/storage"

	"github.com/emersion/go-smtp"
)

const (
	defaultMaxMessageBytes = 20 * 1024 * 1024
	defaultMaxRecipients   = 20
)

type MessageNotifier interface {
	Notify(storage.Message)
}

type Server struct {
	srv          *smtp.Server
	store        storage.Store
	notifier     MessageNotifier
	domain       string
	lnMu         sync.Mutex
	ln           net.Listener
	open         atomic.Bool
	dataMu       sync.Mutex
	shuttingDown bool
	wg           sync.WaitGroup
}

func NewServer(store storage.Store, domain string, notifiers ...MessageNotifier) *Server {
	var notifier MessageNotifier
	if len(notifiers) > 0 {
		notifier = notifiers[0]
	}
	srv := &Server{store: store, notifier: notifier, domain: domain}
	s := smtp.NewServer(srv)
	s.Domain = domain
	s.ReadTimeout = 30 * time.Second
	s.WriteTimeout = 30 * time.Second
	s.MaxMessageBytes = defaultMaxMessageBytes
	s.MaxRecipients = defaultMaxRecipients
	s.AllowInsecureAuth = true
	srv.srv = s
	return srv
}

func (s *Server) NewSession(_ *smtp.Conn) (smtp.Session, error) {
	return &session{server: s, store: s.store, domain: strings.ToLower(strings.TrimSpace(s.domain)), notifier: s.notifier}, nil
}

func (s *Server) SetTLSConfig(cfg *tls.Config) { s.srv.TLSConfig = cfg }

func (s *Server) ListenAndServe(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return s.Serve(ln)
}

func (s *Server) Serve(ln net.Listener) error {
	s.lnMu.Lock()
	s.ln = ln
	s.open.Store(true)
	s.lnMu.Unlock()
	if err := s.srv.Serve(ln); err != nil && s.open.Load() {
		return err
	}
	return nil
}

func (s *Server) Shutdown() error {
	s.dataMu.Lock()
	s.shuttingDown = true
	s.dataMu.Unlock()
	if s.open.Swap(false) {
		s.lnMu.Lock()
		ln := s.ln
		s.lnMu.Unlock()
		if ln != nil {
			_ = ln.Close()
		}
		_ = s.srv.Close()
	}
	s.wg.Wait()
	return nil
}

func (s *Server) DeliverLocal(local, envelopeFrom string, raw []byte) error {
	norm := mailutil.NormalizeLocal(local)
	if norm == "" {
		return fmt.Errorf("invalid recipient local-part")
	}
	return s.deliverToLocals([]string{s.store.CreateAddress(norm)}, envelopeFrom, raw)
}

func (s *Server) deliverToLocals(locals []string, envelopeFrom string, raw []byte) error {
	parsed, _ := mailutil.ParseMessage(raw)
	subj, from := parsed.Headers["Subject"], envelopeFrom
	if parsed.Headers["From"] != "" {
		from = parsed.Headers["From"]
	}
	plainText := parsed.PlainText()
	snippet := mailutil.ExtractSnippet(plainText, 160)
	code := mailutil.FindVerificationCode(subj, plainText)
	hasHTML := strings.TrimSpace(parsed.HTML) != ""

	for _, local := range locals {
		addr := local
		if s.domain != "" {
			addr = local + "@" + s.domain
		}
		saved, err := s.store.Save(local, storage.Message{
			Address: addr, From: from, ForwardedFrom: mailutil.ForwardedFrom(raw, addr),
			Subject: subj, Snippet: snippet, VerificationCode: code,
			HasHTML: hasHTML, AttachmentCount: len(parsed.Attachments),
			Text: plainText, Raw: raw,
		})
		if err != nil {
			return err
		}
		if s.notifier != nil {
			s.notifier.Notify(saved)
		}
	}
	return nil
}

func (s *Server) trackDataStart() bool {
	if s == nil {
		return true
	}
	s.dataMu.Lock()
	defer s.dataMu.Unlock()
	if s.shuttingDown {
		return false
	}
	s.wg.Add(1)
	return true
}

func (s *Server) trackDataDone() {
	if s != nil {
		s.wg.Done()
	}
}

type session struct {
	server     *Server
	store      storage.Store
	domain     string
	from       string
	rcptLocals []string
	notifier   MessageNotifier
}

func (s *session) AuthPlain(_, _ string) error { return nil }
func (s *session) Logout() error               { return nil }
func (s *session) Mail(from string, _ *smtp.MailOptions) error {
	s.from, s.rcptLocals = from, nil
	return nil
}
func (s *session) Reset() { s.from, s.rcptLocals = "", nil }

func (s *session) Rcpt(to string, _ *smtp.RcptOptions) error {
	addrStr, err := parseRecipientAddress(to)
	if err != nil {
		return err
	}
	localPart, dom, hasAt := strings.Cut(addrStr, "@")
	if hasAt {
		if dom = strings.ToLower(strings.TrimSpace(dom)); s.domain != "" && dom != strings.ToLower(s.domain) {
			return fmt.Errorf("recipient domain not accepted: %s", dom)
		}
	}
	local := mailutil.NormalizeLocal(localPart)
	if local == "" {
		return fmt.Errorf("invalid recipient local-part")
	}
	created := s.store.CreateAddress(local)
	for _, existing := range s.rcptLocals {
		if existing == created {
			return nil
		}
	}
	if len(s.rcptLocals) >= defaultMaxRecipients {
		return fmt.Errorf("too many recipients")
	}
	s.rcptLocals = append(s.rcptLocals, created)
	return nil
}

func parseRecipientAddress(to string) (string, error) {
	clean := strings.TrimSpace(to)
	if parsed, err := stdmail.ParseAddress(clean); err == nil {
		return parsed.Address, nil
	} else if !strings.Contains(clean, "@") {
		if bare := strings.Trim(clean, "<> \t\r\n"); bare != "" {
			return bare, nil
		}
		return "", err
	} else {
		return "", err
	}
}

func (s *session) Data(r io.Reader) error {
	if len(s.rcptLocals) == 0 {
		return fmt.Errorf("no valid recipients")
	}
	if !s.server.trackDataStart() {
		return fmt.Errorf("server is shutting down")
	}
	defer s.server.trackDataDone()

	var buf bytes.Buffer
	if _, err := io.Copy(&buf, io.LimitReader(r, defaultMaxMessageBytes+1)); err != nil {
		return err
	}
	if buf.Len() > defaultMaxMessageBytes {
		return fmt.Errorf("message exceeds maximum size (%d bytes)", defaultMaxMessageBytes)
	}
	srv := s.server
	if srv == nil {
		srv = &Server{store: s.store, notifier: s.notifier, domain: s.domain}
	}
	return srv.deliverToLocals(s.rcptLocals, s.from, buf.Bytes())
}
