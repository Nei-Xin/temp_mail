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

func (s *Server) DeliverLocal(local, envelopeFrom string, raw []byte) error {
	norm := mailutil.NormalizeLocal(local)
	if norm == "" {
		return fmt.Errorf("invalid recipient local-part")
	}
	created := s.store.CreateAddress(norm)
	return s.deliverToLocals([]string{created}, envelopeFrom, raw)
}

func (s *Server) deliverToLocals(locals []string, envelopeFrom string, raw []byte) error {
	parsed, _ := mailutil.ParseMessage(raw)
	subj := parsed.Headers["Subject"]
	from := envelopeFrom
	if headerFrom := parsed.Headers["From"]; headerFrom != "" {
		from = headerFrom
	}
	plainText := parsed.PlainText()
	snippet := mailutil.ExtractSnippet(plainText, 160)
	code := mailutil.FindVerificationCode(subj, plainText)
	hasHTML := strings.TrimSpace(parsed.HTML) != ""
	attachmentCount := len(parsed.Attachments)

	for _, local := range locals {
		deliveryAddress := local
		if s.domain != "" {
			deliveryAddress = fmt.Sprintf("%s@%s", local, s.domain)
		}
		saved, saveErr := s.store.Save(local, storage.Message{
			Address:          deliveryAddress,
			From:             from,
			ForwardedFrom:    mailutil.ForwardedFrom(raw, deliveryAddress),
			Subject:          subj,
			Snippet:          snippet,
			VerificationCode: code,
			HasHTML:          hasHTML,
			AttachmentCount:  attachmentCount,
			Text:             plainText,
			Raw:              raw,
		})
		if saveErr != nil {
			return saveErr
		}
		if s.notifier != nil {
			s.notifier.Notify(saved)
		}
	}
	return nil
}

type Server struct {
	srv          *smtp.Server
	store        storage.Store
	notifier     MessageNotifier
	lnMu         sync.Mutex
	ln           net.Listener
	domain       string
	open         atomic.Bool
	dataMu       sync.Mutex
	shuttingDown bool
	wg           sync.WaitGroup
}

type MessageNotifier interface {
	Notify(storage.Message)
}

func NewServer(store storage.Store, domain string, notifiers ...MessageNotifier) *Server {
	var notifier MessageNotifier
	if len(notifiers) > 0 {
		notifier = notifiers[0]
	}
	srvWrapper := &Server{
		store:    store,
		notifier: notifier,
		domain:   domain,
	}
	be := &backend{
		server:   srvWrapper,
		store:    store,
		domain:   strings.ToLower(strings.TrimSpace(domain)),
		notifier: notifier,
	}
	s := smtp.NewServer(be)
	s.Domain = domain
	s.ReadTimeout = 30 * time.Second
	s.WriteTimeout = 30 * time.Second
	s.MaxMessageBytes = defaultMaxMessageBytes
	s.MaxRecipients = defaultMaxRecipients
	s.AllowInsecureAuth = true
	srvWrapper.srv = s
	return srvWrapper
}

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

	err := s.srv.Serve(ln)
	if err != nil && !s.open.Load() {
		return nil
	}
	return err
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

func (s *Server) SetTLSConfig(cfg *tls.Config) {
	s.srv.TLSConfig = cfg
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

type backend struct {
	server   *Server
	store    storage.Store
	domain   string
	notifier MessageNotifier
}

func (b *backend) NewSession(_ *smtp.Conn) (smtp.Session, error) {
	return &session{
		server:   b.server,
		store:    b.store,
		domain:   b.domain,
		notifier: b.notifier,
	}, nil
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

func (s *session) Mail(from string, _ *smtp.MailOptions) error {
	s.from = from
	s.rcptLocals = nil
	return nil
}

func (s *session) Rcpt(to string, _ *smtp.RcptOptions) error {
	addrStr, err := parseRecipientAddress(to)
	if err != nil {
		return err
	}
	parts := strings.SplitN(addrStr, "@", 2)
	if len(parts) == 2 {
		dom := strings.ToLower(strings.TrimSpace(parts[1]))
		if s.domain != "" && dom != strings.ToLower(s.domain) {
			return fmt.Errorf("recipient domain not accepted: %s", dom)
		}
	}
	local := mailutil.NormalizeLocal(parts[0])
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
		bare := strings.Trim(clean, "<> \t\r\n")
		if bare != "" {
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

	buf := new(bytes.Buffer)
	if _, err := io.Copy(buf, io.LimitReader(r, defaultMaxMessageBytes+1)); err != nil {
		return err
	}
	if buf.Len() > defaultMaxMessageBytes {
		return fmt.Errorf("message exceeds maximum size (%d bytes)", defaultMaxMessageBytes)
	}
	raw := buf.Bytes()
	if s.server != nil {
		return s.server.deliverToLocals(s.rcptLocals, s.from, raw)
	}
	tempSrv := &Server{store: s.store, notifier: s.notifier, domain: s.domain}
	return tempSrv.deliverToLocals(s.rcptLocals, s.from, raw)
}

func (s *session) Reset() {
	s.from = ""
	s.rcptLocals = nil
}

func (s *session) Logout() error { return nil }
