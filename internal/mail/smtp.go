package mail

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/kvxa/go-getmail/internal/oauth"
)

const (
	smtpDialTimeout    = 30 * time.Second
	smtpMessageTimeout = 2 * time.Minute
)

// SMTPDialFunc dials and authenticates an SMTP client session.
type SMTPDialFunc func(ctx context.Context, srv *SMTPConn) (*smtp.Client, net.Conn, error)

// SMTPConn holds configuration for an account's outgoing SMTP server.
type SMTPConn struct {
	Server      string
	Username    string
	Password    string
	Provider    string
	OAuth       oauth.Params
	From        string
	TLSMode     string
	RewriteFrom bool

	account  *Account
	tokensrc oauth2.TokenSource
}

func (s *SMTPConn) effectiveOAuthParams() oauth.Params {
	p := s.OAuth
	if p.Provider == "" {
		p.Provider = s.Provider
	}
	if p.Username == "" {
		p.Username = s.Username
	}
	return p
}

func (s *SMTPConn) resolveTokenSource(ctx context.Context) (oauth2.TokenSource, error) {
	if s.tokensrc != nil {
		return s.tokensrc, nil
	}
	params := s.effectiveOAuthParams()
	if s.account != nil {
		ts, err := s.account.sharedTokenSource(ctx, params)
		if err != nil {
			return nil, err
		}
		s.tokensrc = ts
		return ts, nil
	}
	ts, err := oauth.NewManagedTokenSource(ctx, params)
	if err != nil {
		return nil, err
	}
	s.tokensrc = ts
	return ts, nil
}

type smtpSession struct {
	conn        net.Conn
	client      *smtp.Client
	senderEmail string
	fromHeader  string
	rewriteFrom bool
	account     *Account
}

func defaultDialAndAuthSMTP(ctx context.Context, s *SMTPConn) (*smtp.Client, net.Conn, error) {
	host, port, err := net.SplitHostPort(s.Server)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid SMTP server %q: %w", s.Server, err)
	}

	mode := strings.ToLower(strings.TrimSpace(s.TLSMode))
	if mode == "" || mode == "auto" {
		if port == "465" {
			mode = "tls"
		} else {
			mode = "starttls"
		}
	}

	dialer := &net.Dialer{Timeout: smtpDialTimeout}
	rawConn, err := dialer.DialContext(ctx, "tcp", s.Server)
	if err != nil {
		return nil, nil, err
	}
	_ = rawConn.SetDeadline(time.Now().Add(smtpDialTimeout))

	var conn net.Conn = rawConn
	if mode == "tls" {
		tlsConn := tls.Client(rawConn, &tls.Config{
			ServerName: host,
			MinVersion: tls.VersionTLS12,
		})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = rawConn.Close()
			return nil, nil, err
		}
		conn = tlsConn
	}

	c, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}

	if mode == "starttls" {
		ok, _ := c.Extension("STARTTLS")
		if !ok {
			_ = c.Close()
			return nil, nil, fmt.Errorf("SMTP server %s does not advertise STARTTLS", s.Server)
		}
		if err := c.StartTLS(&tls.Config{
			ServerName: host,
			MinVersion: tls.VersionTLS12,
		}); err != nil {
			_ = c.Quit()
			_ = conn.Close()
			return nil, nil, err
		}
	}

	if err := authenticateSMTP(ctx, c, host, mode, s); err != nil {
		_ = c.Quit()
		_ = conn.Close()
		return nil, nil, err
	}

	_ = conn.SetDeadline(time.Time{})
	return c, conn, nil
}

func authenticateSMTP(ctx context.Context, c *smtp.Client, host, mode string, s *SMTPConn) error {
	params := s.effectiveOAuthParams()
	if strings.TrimSpace(params.Provider) != "" {
		ts, err := s.resolveTokenSource(ctx)
		if err != nil {
			return err
		}
		tok, err := ts.Token()
		if err != nil {
			return err
		}
		if err := c.Auth(&smtpXOAuth2Auth{
			username:    s.Username,
			accessToken: tok.AccessToken,
		}); err != nil {
			if managed, ok := ts.(*oauth.ManagedTokenSource); ok {
				managed.InvalidateAccessToken(tok.AccessToken)
			}
			return err
		}
		return nil
	}

	if s.Username == "" || s.Password == "" {
		return nil
	}

	hasAuth, mechs := c.Extension("AUTH")
	if !hasAuth && mode == "none" {
		return nil
	}
	if hasAuth && supportsLoginOnly(mechs) {
		return c.Auth(&smtpLoginAuth{
			username: s.Username,
			password: s.Password,
		})
	}
	return c.Auth(smtp.PlainAuth("", s.Username, s.Password, host))
}

func supportsLoginOnly(mechs string) bool {
	var hasPlain, hasLogin bool
	for _, field := range strings.Fields(mechs) {
		switch strings.ToUpper(field) {
		case "PLAIN":
			hasPlain = true
		case "LOGIN":
			hasLogin = true
		}
	}
	return hasLogin && !hasPlain
}

type smtpXOAuth2Auth struct {
	username    string
	accessToken string
}

func (a *smtpXOAuth2Auth) Start(_ *smtp.ServerInfo) (string, []byte, error) {
	resp := fmt.Sprintf("user=%s\x01auth=Bearer %s\x01\x01", a.username, a.accessToken)
	return "XOAUTH2", []byte(resp), nil
}

func (a *smtpXOAuth2Auth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return []byte{}, nil
	}
	return nil, nil
}

type smtpLoginAuth struct {
	username string
	password string
	step     int
}

func (a *smtpLoginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS && !isLocalhostServer(server.Name) {
		return "", nil, errors.New("unencrypted connection")
	}
	a.step = 0
	return "LOGIN", nil, nil
}

func (a *smtpLoginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	prompt := strings.ToLower(strings.TrimSpace(string(fromServer)))
	switch {
	case strings.Contains(prompt, "username") || a.step == 0:
		a.step = 1
		return []byte(a.username), nil
	case strings.Contains(prompt, "password") || a.step == 1:
		a.step = 2
		return []byte(a.password), nil
	default:
		return nil, fmt.Errorf("unexpected SMTP AUTH LOGIN challenge %q", string(fromServer))
	}
}

func isLocalhostServer(name string) bool {
	return name == "localhost" || name == "127.0.0.1" || name == "::1"
}

func (s *SMTPConn) openClient() (*smtp.Client, net.Conn, error) {
	dial := defaultDialAndAuthSMTP
	if s.account != nil && s.account.smtpDialFn != nil {
		dial = s.account.smtpDialFn
	}
	ctx := context.Background()
	if s.account != nil && s.account.ctx != nil {
		ctx = s.account.ctx
	}
	return dial(ctx, s)
}

// SetTokenSource overrides the OAuth2 TokenSource used by s.
func (s *SMTPConn) SetTokenSource(ts oauth2.TokenSource) {
	s.tokensrc = ts
}

// Probe dials, authenticates, and quits an SMTP session using ctx.
func (s *SMTPConn) Probe(ctx context.Context) error {
	dial := defaultDialAndAuthSMTP
	if s.account != nil && s.account.smtpDialFn != nil {
		dial = s.account.smtpDialFn
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c, conn, err := dial(ctx, s)
	if err != nil {
		return err
	}
	quitErr := c.Quit()
	_ = conn.Close()
	return quitErr
}

func (s *SMTPConn) probe() error {
	ctx := context.Background()
	if s.account != nil && s.account.ctx != nil {
		ctx = s.account.ctx
	}
	return s.Probe(ctx)
}

func (s *SMTPConn) openSession() (*smtpSession, error) {
	fromSpec := strings.TrimSpace(s.From)
	if fromSpec == "" {
		fromSpec = strings.TrimSpace(s.Username)
	}
	parsedFrom, err := mail.ParseAddress(fromSpec)
	if err != nil || parsedFrom.Address == "" {
		return nil, fmt.Errorf("invalid SMTP From address %q", fromSpec)
	}
	fromHeader := parsedFrom.Address
	if parsedFrom.Name != "" {
		fromHeader = parsedFrom.String()
	}

	c, conn, err := s.openClient()
	if err != nil {
		return nil, err
	}
	return &smtpSession{
		conn:        conn,
		client:      c,
		senderEmail: parsedFrom.Address,
		fromHeader:  fromHeader,
		rewriteFrom: s.RewriteFrom,
		account:     s.account,
	}, nil
}

func (ss *smtpSession) close() error {
	if ss == nil || ss.client == nil {
		return nil
	}
	if ss.conn != nil {
		_ = ss.conn.SetDeadline(time.Now().Add(10 * time.Second))
	}
	err := ss.client.Quit()
	if ss.conn != nil {
		_ = ss.conn.Close()
	}
	ss.client = nil
	ss.conn = nil
	return err
}

// forwardMessage sends rawMsg to recipients using Gmail-style raw auto-forwarding.
// Returns loopSuppressed=true when every recipient was skipped to prevent a forwarding loop.
func (ss *smtpSession) forwardMessage(uid uint32, rawMsg []byte, recipients []string, now time.Time) (loopSuppressed bool, err error) {
	payload, activeRcpts, err := PrepareSMTPForward(rawMsg, ForwardBuildOptions{
		SenderEmail: ss.senderEmail,
		FromHeader:  ss.fromHeader,
		Recipients:  recipients,
		RewriteFrom: ss.rewriteFrom,
		Now:         now,
	})
	if err != nil {
		return false, err
	}
	if len(activeRcpts) == 0 {
		if ss.account != nil {
			ss.account.log().Warnf("Skipping SMTP forward for message %d: all recipients (%s) suppressed by loop protection", uid, strings.Join(recipients, ", "))
		}
		return true, nil
	}

	if ss.conn != nil {
		_ = ss.conn.SetDeadline(time.Now().Add(smtpMessageTimeout))
		defer func() { _ = ss.conn.SetDeadline(time.Time{}) }()
	}

	if ss.account != nil {
		ss.account.log().Infof("Forwarding message %d via SMTP to %s", uid, strings.Join(activeRcpts, ", "))
	}

	if err := ss.client.Mail(ss.senderEmail); err != nil {
		return false, err
	}
	for _, rcpt := range activeRcpts {
		if err := ss.client.Rcpt(rcpt); err != nil {
			_ = ss.client.Reset()
			return false, err
		}
	}
	wc, err := ss.client.Data()
	if err != nil {
		_ = ss.client.Reset()
		return false, err
	}
	if _, err := wc.Write(payload); err != nil {
		_ = wc.Close()
		return false, err
	}
	if err := wc.Close(); err != nil {
		return false, err
	}
	return false, nil
}

// ForwardBuildOptions controls how an outgoing auto-forwarded RFC 5322 message is constructed.
type ForwardBuildOptions struct {
	SenderEmail string
	FromHeader  string
	Recipients  []string
	RewriteFrom bool
	Now         time.Time
}

// PrepareSMTPForward filters out looping recipients and builds the outgoing RFC 5322 message.
// When RewriteFrom is false (default), original headers and MIME body are preserved byte-for-byte
// with Resent-* and X-Forwarded-* headers prepended at the top, matching Gmail's native auto-forwarding.
func PrepareSMTPForward(rawMsg []byte, opts ForwardBuildOptions) (payload []byte, activeRecipients []string, err error) {
	senderEmail := strings.TrimSpace(opts.SenderEmail)
	if senderEmail == "" {
		return nil, nil, errors.New("missing SMTP sender email")
	}
	fromHeader := strings.TrimSpace(opts.FromHeader)
	if fromHeader == "" {
		fromHeader = senderEmail
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}

	rawHeaderBlock, rawBodyBlock, hasBodySep := splitRawHeaderAndBody(rawMsg)
	parsedHeaders := parseMIMEHeaderLoose(rawHeaderBlock)

	activeRecipients = filterLoopSafeRecipients(parsedHeaders, senderEmail, opts.Recipients)
	if len(activeRecipients) == 0 {
		return nil, nil, nil
	}

	var top bytes.Buffer
	writeHeaderLine(&top, "Resent-Date", now.UTC().Format(time.RFC1123Z))
	writeHeaderLine(&top, "Resent-From", fromHeader)
	writeHeaderLine(&top, "Resent-To", strings.Join(activeRecipients, ", "))
	writeHeaderLine(&top, "Resent-Message-ID", generateResentMessageID(senderEmail, now))
	for _, rcpt := range activeRecipients {
		writeHeaderLine(&top, "X-Forwarded-To", rcpt)
		writeHeaderLine(&top, "X-Forwarded-For", senderEmail+" "+rcpt)
	}
	if len(parsedHeaders.Values("Auto-Submitted")) == 0 {
		writeHeaderLine(&top, "Auto-Submitted", "auto-forwarded")
	}

	if !opts.RewriteFrom {
		if len(bytes.TrimSpace(rawMsg)) == 0 {
			top.WriteString("\r\n")
			return top.Bytes(), activeRecipients, nil
		}
		out := make([]byte, 0, top.Len()+len(rawMsg))
		out = append(out, top.Bytes()...)
		out = append(out, rawMsg...)
		return out, activeRecipients, nil
	}

	rewrittenHeaders := rewriteHeaderBlockFrom(rawHeaderBlock, parsedHeaders, senderEmail)
	out := make([]byte, 0, top.Len()+len(rewrittenHeaders)+4+len(rawBodyBlock))
	out = append(out, top.Bytes()...)
	out = append(out, rewrittenHeaders...)
	if hasBodySep || len(rawBodyBlock) > 0 {
		out = append(out, '\r', '\n')
		out = append(out, rawBodyBlock...)
	} else {
		out = append(out, '\r', '\n')
	}
	return out, activeRecipients, nil
}

func writeHeaderLine(buf *bytes.Buffer, key, value string) {
	clean := strings.ReplaceAll(strings.ReplaceAll(value, "\r", ""), "\n", " ")
	buf.WriteString(key)
	buf.WriteString(": ")
	buf.WriteString(clean)
	buf.WriteString("\r\n")
}

func generateResentMessageID(senderEmail string, now time.Time) string {
	domain := "localhost"
	if at := strings.LastIndexByte(senderEmail, '@'); at >= 0 && at+1 < len(senderEmail) {
		domain = senderEmail[at+1:]
	}
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	return fmt.Sprintf("<%d.%s@%s>", now.UnixNano(), hex.EncodeToString(rnd[:]), domain)
}

func splitRawHeaderAndBody(raw []byte) (headerBlock, bodyBlock []byte, hasSep bool) {
	if bytes.HasPrefix(raw, []byte("\r\n")) {
		return nil, raw[2:], true
	}
	if bytes.HasPrefix(raw, []byte("\n")) {
		return nil, raw[1:], true
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\r' && i+3 < len(raw) && raw[i+1] == '\n' && raw[i+2] == '\r' && raw[i+3] == '\n' {
			return raw[:i+2], raw[i+4:], true
		}
		if raw[i] == '\n' && i+1 < len(raw) && raw[i+1] == '\n' {
			return raw[:i+1], raw[i+2:], true
		}
	}
	return raw, nil, false
}

func parseMIMEHeaderLoose(rawHeaderBlock []byte) textproto.MIMEHeader {
	headers := make(textproto.MIMEHeader)
	if len(bytes.TrimSpace(rawHeaderBlock)) == 0 {
		return headers
	}
	buf := make([]byte, 0, len(rawHeaderBlock)+4)
	buf = append(buf, rawHeaderBlock...)
	if !bytes.HasSuffix(buf, []byte("\n")) {
		buf = append(buf, '\r', '\n')
	}
	buf = append(buf, '\r', '\n')
	tp := textproto.NewReader(bufio.NewReader(bytes.NewReader(buf)))
	if parsed, err := tp.ReadMIMEHeader(); err == nil {
		return parsed
	}
	return headers
}

func filterLoopSafeRecipients(headers textproto.MIMEHeader, senderEmail string, recipients []string) []string {
	alreadySeen := make(map[string]struct{})
	alreadySeen[strings.ToLower(senderEmail)] = struct{}{}

	for _, key := range []string{"X-Forwarded-To", "X-Forwarded-For", "X-Loop"} {
		for _, val := range headers.Values(key) {
			for _, token := range strings.FieldsFunc(val, func(r rune) bool {
				return r == ' ' || r == '\t' || r == ',' || r == ';' || r == '<' || r == '>'
			}) {
				if strings.Contains(token, "@") {
					alreadySeen[strings.ToLower(token)] = struct{}{}
				}
			}
		}
	}

	safe := make([]string, 0, len(recipients))
	for _, rcpt := range recipients {
		if _, loop := alreadySeen[strings.ToLower(strings.TrimSpace(rcpt))]; loop {
			continue
		}
		safe = append(safe, rcpt)
	}
	return safe
}

func rewriteHeaderBlockFrom(rawHeaderBlock []byte, parsed textproto.MIMEHeader, senderEmail string) []byte {
	lines := splitHeaderFields(rawHeaderBlock)

	origFromVals := parsed.Values("From")
	if len(origFromVals) == 0 {
		origFromVals = extractHeaderFieldValues(lines, "From")
	}
	rawOrigFrom := ""
	if len(origFromVals) > 0 {
		rawOrigFrom = strings.TrimSpace(origFromVals[0])
	}

	origReplyToVals := parsed.Values("Reply-To")
	if len(origReplyToVals) == 0 {
		origReplyToVals = extractHeaderFieldValues(lines, "Reply-To")
	}

	rewrittenFrom := buildRewrittenFromValue(rawOrigFrom, senderEmail)

	var out bytes.Buffer
	if rawOrigFrom != "" {
		writeHeaderLine(&out, "X-Original-From", rawOrigFrom)
	}
	for _, rawReplyTo := range origReplyToVals {
		if trimmed := strings.TrimSpace(rawReplyTo); trimmed != "" {
			writeHeaderLine(&out, "X-Original-Reply-To", trimmed)
		}
	}

	// Walk unfolded header fields while preserving non-From/Reply-To raw header lines intact.
	replacedFrom := false
	for _, field := range lines {
		colon := bytes.IndexByte(field, ':')
		if colon > 0 {
			name := strings.TrimSpace(string(field[:colon]))
			if strings.EqualFold(name, "From") {
				if !replacedFrom {
					writeHeaderLine(&out, "From", rewrittenFrom)
					replacedFrom = true
				}
				continue
			}
			if strings.EqualFold(name, "Reply-To") {
				continue
			}
		}
		out.Write(field)
		if !bytes.HasSuffix(field, []byte("\n")) {
			out.WriteString("\r\n")
		}
	}
	if !replacedFrom {
		writeHeaderLine(&out, "From", rewrittenFrom)
	}
	return out.Bytes()
}

func extractHeaderFieldValues(fields [][]byte, headerName string) []string {
	var vals []string
	for _, field := range fields {
		colon := bytes.IndexByte(field, ':')
		if colon <= 0 {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(string(field[:colon])), headerName) {
			continue
		}
		rawVal := strings.ReplaceAll(string(field[colon+1:]), "\r", "")
		var parts []string
		for _, line := range strings.Split(rawVal, "\n") {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				parts = append(parts, trimmed)
			}
		}
		if joined := strings.Join(parts, " "); joined != "" {
			vals = append(vals, joined)
		}
	}
	return vals
}

func buildRewrittenFromValue(rawOrigFrom, senderEmail string) string {
	if rawOrigFrom == "" {
		return senderEmail
	}
	if addr, err := mail.ParseAddress(rawOrigFrom); err == nil && addr != nil {
		label := strings.TrimSpace(addr.Name)
		if label != "" && !strings.EqualFold(addr.Address, senderEmail) {
			label = fmt.Sprintf("%s (%s)", label, addr.Address)
		} else if label == "" {
			label = addr.Address
		}
		return (&mail.Address{Name: label, Address: senderEmail}).String()
	}
	encoded := mime.QEncoding.Encode("utf-8", rawOrigFrom)
	return fmt.Sprintf("%s <%s>", encoded, senderEmail)
}

func splitHeaderFields(rawHeaderBlock []byte) [][]byte {
	if len(rawHeaderBlock) == 0 {
		return nil
	}
	var fields [][]byte
	start := 0
	for i := 0; i < len(rawHeaderBlock); i++ {
		if rawHeaderBlock[i] == '\n' {
			next := i + 1
			// Continuation line (RFC 5322 header folding) starts with space or tab.
			if next < len(rawHeaderBlock) && (rawHeaderBlock[next] == ' ' || rawHeaderBlock[next] == '\t') {
				continue
			}
			fields = append(fields, rawHeaderBlock[start:next])
			start = next
		}
	}
	if start < len(rawHeaderBlock) {
		fields = append(fields, rawHeaderBlock[start:])
	}
	return fields
}
