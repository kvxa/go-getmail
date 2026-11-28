package filter

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"mime"
	"net/mail"
	"net/textproto"
	"regexp"
	"slices"
	"strings"

	imap "github.com/emersion/go-imap"
	"golang.org/x/text/encoding/ianaindex"
)

// Action represents the disposition decision for a message.
type Action string

const (
	ActionForward Action = "forward"
	ActionSkip    Action = "skip"
	ActionArchive Action = "archive"
	ActionDelete  Action = "delete"
)

// NormalizeAction maps user-friendly action aliases onto canonical actions.
func NormalizeAction(raw string) (Action, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "forward", "keep":
		return ActionForward, nil
	case "skip", "ignore":
		return ActionSkip, nil
	case "archive", "move":
		return ActionArchive, nil
	case "delete", "drop", "discard":
		return ActionDelete, nil
	default:
		return "", fmt.Errorf("unknown filter action %q (valid: forward, skip, archive, delete)", raw)
	}
}

// SourceAction represents how a source message is handled after a forward action succeeds.
type SourceAction string

const (
	SourceActionDefault SourceAction = ""
	SourceActionKeep    SourceAction = "keep"
	SourceActionArchive SourceAction = "archive"
	SourceActionDelete  SourceAction = "delete"
)

// NormalizeSourceAction maps user-friendly post-forward source disposition aliases onto canonical values.
func NormalizeSourceAction(raw string) (SourceAction, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return SourceActionDefault, nil
	case "keep", "retain", "skip":
		return SourceActionKeep, nil
	case "archive", "move":
		return SourceActionArchive, nil
	case "delete", "drop", "discard":
		return SourceActionDelete, nil
	default:
		return "", fmt.Errorf("unknown SourceAction %q (valid: keep, archive, delete)", raw)
	}
}

// NormalizeRecipients validates, extracts, and deduplicates RFC 5322 recipient email addresses.
func NormalizeRecipients(rawAddrs []string) ([]string, error) {
	if len(rawAddrs) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(rawAddrs))
	seen := make(map[string]struct{}, len(rawAddrs))
	for _, raw := range rawAddrs {
		if strings.ContainsAny(raw, "\r\n") {
			return nil, fmt.Errorf("recipient %q contains invalid newline characters", raw)
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return nil, fmt.Errorf("recipient address cannot be empty")
		}
		parsed, err := mail.ParseAddress(trimmed)
		if err != nil || parsed.Address == "" {
			return nil, fmt.Errorf("invalid recipient email address %q", raw)
		}
		at := strings.LastIndexByte(parsed.Address, '@')
		if at <= 0 || at == len(parsed.Address)-1 {
			return nil, fmt.Errorf("invalid recipient email address %q", raw)
		}
		key := strings.ToLower(parsed.Address)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, parsed.Address)
	}
	return out, nil
}

// FilterConfig defines client-side declarative routing and filtering rules.
type FilterConfig struct {
	DefaultAction         string
	DefaultTargetMailbox  string
	DefaultForwardTo      []string
	DefaultSourceAction   string
	DefaultArchiveMailbox string
	Rules                 []RuleConfig
}

// IsEmpty reports whether no client-side rules or non-default actions exist.
func (f *FilterConfig) IsEmpty() bool {
	if f == nil {
		return true
	}
	return len(f.Rules) == 0 &&
		strings.TrimSpace(f.DefaultAction) == "" &&
		strings.TrimSpace(f.DefaultTargetMailbox) == "" &&
		len(f.DefaultForwardTo) == 0 &&
		strings.TrimSpace(f.DefaultSourceAction) == "" &&
		strings.TrimSpace(f.DefaultArchiveMailbox) == ""
}

// RuleConfig represents a single ordered rule evaluated against message metadata.
type RuleConfig struct {
	Name           string
	Match          MatchConfig
	Action         string
	TargetMailbox  string
	ForwardTo      []string
	SourceAction   string
	ArchiveMailbox string
}

// MatchConfig specifies conditions for a rule. Within a single MatchConfig,
// all populated fields must match (logical AND). Use Any, All, and Not for
// boolean composition.
type MatchConfig struct {
	From           string
	FromRegex      string
	To             string
	ToRegex        string
	Cc             string
	Recipient      string
	RecipientRegex string
	Subject        string
	SubjectRegex   string
	Headers        map[string]string
	HeadersRegex   map[string]string
	HasFlags       []string
	NotFlags       []string
	Larger         uint32
	Smaller        uint32

	All []MatchConfig
	Any []MatchConfig
	Not *MatchConfig
}

// IsEmpty reports whether no matching predicates were configured.
func (m *MatchConfig) IsEmpty() bool {
	if m == nil {
		return true
	}
	return m.From == "" &&
		m.FromRegex == "" &&
		m.To == "" &&
		m.ToRegex == "" &&
		m.Cc == "" &&
		m.Recipient == "" &&
		m.RecipientRegex == "" &&
		m.Subject == "" &&
		m.SubjectRegex == "" &&
		len(m.Headers) == 0 &&
		len(m.HeadersRegex) == 0 &&
		len(m.HasFlags) == 0 &&
		len(m.NotFlags) == 0 &&
		m.Larger == 0 &&
		m.Smaller == 0 &&
		len(m.All) == 0 &&
		len(m.Any) == 0 &&
		m.Not == nil
}

// MessageMeta holds decoded message header and metadata fields used for rule evaluation.
type MessageMeta struct {
	UID     uint32
	Size    uint32
	Flags   []string
	Headers textproto.MIMEHeader
}

var mimeHeaderDecoder = &mime.WordDecoder{
	CharsetReader: func(charset string, input io.Reader) (io.Reader, error) {
		if strings.EqualFold(charset, "utf-8") || strings.EqualFold(charset, "us-ascii") {
			return input, nil
		}
		enc, err := ianaindex.MIME.Encoding(charset)
		if err != nil || enc == nil {
			enc, err = ianaindex.IANA.Encoding(charset)
		}
		if err != nil || enc == nil {
			return nil, fmt.Errorf("unsupported charset %q", charset)
		}
		return enc.NewDecoder().Reader(input), nil
	},
}

// DecodeMIMEHeader decodes RFC 2047 encoded-words (UTF-8, GBK, GB18030, Big5, ISO-8859-1, etc.).
func DecodeMIMEHeader(raw string) string {
	if !strings.Contains(raw, "=?") {
		return strings.TrimSpace(raw)
	}
	decoded, err := mimeHeaderDecoder.DecodeHeader(raw)
	if err != nil {
		return strings.TrimSpace(raw)
	}
	return strings.TrimSpace(decoded)
}

// ParseMessageMeta parses raw RFC 5322 header bytes, flags, and size into MessageMeta.
func ParseMessageMeta(uid, size uint32, flags []string, rawHeader []byte) MessageMeta {
	canonicalFlags := make([]string, 0, len(flags))
	for _, f := range flags {
		canonicalFlags = append(canonicalFlags, imap.CanonicalFlag(f))
	}

	headers := make(textproto.MIMEHeader)
	if len(rawHeader) > 0 {
		normalized := ensureTrailingHeaderCRLF(rawHeader)
		tp := textproto.NewReader(bufio.NewReader(bytes.NewReader(normalized)))
		if parsed, err := tp.ReadMIMEHeader(); err == nil {
			for k, vals := range parsed {
				ck := textproto.CanonicalMIMEHeaderKey(k)
				decodedVals := make([]string, len(vals))
				for i, v := range vals {
					decodedVals[i] = DecodeMIMEHeader(v)
				}
				headers[ck] = decodedVals
			}
		}
	}

	return MessageMeta{
		UID:     uid,
		Size:    size,
		Flags:   canonicalFlags,
		Headers: headers,
	}
}

func ensureTrailingHeaderCRLF(raw []byte) []byte {
	if bytes.HasSuffix(raw, []byte("\r\n\r\n")) || bytes.HasSuffix(raw, []byte("\n\n")) {
		return raw
	}
	out := make([]byte, 0, len(raw)+4)
	out = append(out, raw...)
	if !bytes.HasSuffix(out, []byte("\n")) {
		out = append(out, '\r', '\n')
	}
	out = append(out, '\r', '\n')
	return out
}

// HeaderValues returns all decoded values for a header key.
func (m MessageMeta) HeaderValues(key string) []string {
	if m.Headers == nil {
		return nil
	}
	return m.Headers.Values(textproto.CanonicalMIMEHeaderKey(key))
}

// Decision describes the outcome of evaluating a MessageMeta against an Engine.
type Decision struct {
	Action         Action
	RuleName       string
	TargetMailbox  string
	ForwardTo      []string
	SourceAction   SourceAction
	ArchiveMailbox string
}

// Engine is a pre-compiled, goroutine-safe rule evaluator.
type Engine struct {
	defaultAction         Action
	defaultTargetMailbox  string
	defaultForwardTo      []string
	defaultSourceAction   SourceAction
	defaultArchiveMailbox string
	rules                 []compiledRule
}

type compiledRule struct {
	name           string
	matcher        compiledMatcher
	action         Action
	targetMailbox  string
	forwardTo      []string
	sourceAction   SourceAction
	archiveMailbox string
}

type compiledMatcher struct {
	from           string
	fromRegex      *regexp.Regexp
	to             string
	toRegex        *regexp.Regexp
	cc             string
	recipient      string
	recipientRegex *regexp.Regexp
	subject        string
	subjectRegex   *regexp.Regexp
	headers        map[string]string
	headersRegex   map[string]*regexp.Regexp
	hasFlags       []string
	notFlags       []string
	larger         uint32
	smaller        uint32

	all []compiledMatcher
	any []compiledMatcher
	not *compiledMatcher
}

// NewEngine validates and compiles a FilterConfig. Returns (nil, nil) if cfg is empty.
func NewEngine(cfg *FilterConfig) (*Engine, error) {
	if cfg.IsEmpty() {
		return nil, nil
	}

	defaultAction, err := NormalizeAction(cfg.DefaultAction)
	if err != nil {
		return nil, fmt.Errorf("filter DefaultAction: %w", err)
	}
	defaultForwardTo, err := NormalizeRecipients(cfg.DefaultForwardTo)
	if err != nil {
		return nil, fmt.Errorf("filter DefaultForwardTo: %w", err)
	}
	defaultSourceAction, err := NormalizeSourceAction(cfg.DefaultSourceAction)
	if err != nil {
		return nil, fmt.Errorf("filter DefaultSourceAction: %w", err)
	}
	defaultTargetMailbox := strings.TrimSpace(cfg.DefaultTargetMailbox)
	defaultArchiveMailbox := strings.TrimSpace(cfg.DefaultArchiveMailbox)

	compiled := make([]compiledRule, 0, len(cfg.Rules))
	for i, r := range cfg.Rules {
		name := strings.TrimSpace(r.Name)
		if name == "" {
			name = fmt.Sprintf("rule-%d", i+1)
		}
		if r.Match.IsEmpty() {
			return nil, fmt.Errorf("filter rule %q: Match cannot be empty", name)
		}
		action, err := NormalizeAction(r.Action)
		if err != nil {
			return nil, fmt.Errorf("filter rule %q: %w", name, err)
		}
		forwardTo, err := NormalizeRecipients(r.ForwardTo)
		if err != nil {
			return nil, fmt.Errorf("filter rule %q ForwardTo: %w", name, err)
		}
		sourceAction, err := NormalizeSourceAction(r.SourceAction)
		if err != nil {
			return nil, fmt.Errorf("filter rule %q: %w", name, err)
		}
		targetMailbox := strings.TrimSpace(r.TargetMailbox)
		archiveMailbox := strings.TrimSpace(r.ArchiveMailbox)

		if action != ActionForward {
			if len(forwardTo) > 0 {
				return nil, fmt.Errorf("filter rule %q: ForwardTo is only valid when Action is forward", name)
			}
			if sourceAction != SourceActionDefault {
				return nil, fmt.Errorf("filter rule %q: SourceAction is only valid when Action is forward", name)
			}
		} else {
			if targetMailbox == "" && len(forwardTo) == 0 {
				targetMailbox = defaultTargetMailbox
				forwardTo = slices.Clone(defaultForwardTo)
			}
			if sourceAction == SourceActionDefault {
				sourceAction = defaultSourceAction
			}
		}
		if archiveMailbox == "" {
			archiveMailbox = defaultArchiveMailbox
		}

		matcher, err := compileMatcher(r.Match)
		if err != nil {
			return nil, fmt.Errorf("filter rule %q: %w", name, err)
		}
		compiled = append(compiled, compiledRule{
			name:           name,
			matcher:        matcher,
			action:         action,
			targetMailbox:  targetMailbox,
			forwardTo:      forwardTo,
			sourceAction:   sourceAction,
			archiveMailbox: archiveMailbox,
		})
	}

	return &Engine{
		defaultAction:         defaultAction,
		defaultTargetMailbox:  defaultTargetMailbox,
		defaultForwardTo:      defaultForwardTo,
		defaultSourceAction:   defaultSourceAction,
		defaultArchiveMailbox: defaultArchiveMailbox,
		rules:                 compiled,
	}, nil
}

// NeedsSMTP reports whether any forward path in the Engine delivers via SMTP.
func (e *Engine) NeedsSMTP() bool {
	if e == nil {
		return false
	}
	if e.defaultAction == ActionForward && len(e.defaultForwardTo) > 0 {
		return true
	}
	for _, r := range e.rules {
		if r.action == ActionForward && len(r.forwardTo) > 0 {
			return true
		}
	}
	return false
}

// NeedsTargetIMAP reports whether any forward path in the Engine delivers to Target.IMAP.
func (e *Engine) NeedsTargetIMAP() bool {
	if e == nil {
		return true
	}
	if e.defaultAction == ActionForward && (e.defaultTargetMailbox != "" || len(e.defaultForwardTo) == 0) {
		return true
	}
	for _, r := range e.rules {
		if r.action == ActionForward && (r.targetMailbox != "" || len(r.forwardTo) == 0) {
			return true
		}
	}
	return false
}

func compileMatcher(cfg MatchConfig) (compiledMatcher, error) {
	if cfg.IsEmpty() {
		return compiledMatcher{}, fmt.Errorf("empty match block")
	}
	if cfg.Larger > 0 && cfg.Smaller > 0 && cfg.Larger >= cfg.Smaller {
		return compiledMatcher{}, fmt.Errorf("Larger (%d) must be less than Smaller (%d)", cfg.Larger, cfg.Smaller)
	}

	var m compiledMatcher
	m.from = strings.ToLower(cfg.From)
	m.to = strings.ToLower(cfg.To)
	m.cc = strings.ToLower(cfg.Cc)
	m.recipient = strings.ToLower(cfg.Recipient)
	m.subject = strings.ToLower(cfg.Subject)
	m.larger = cfg.Larger
	m.smaller = cfg.Smaller

	var err error
	if cfg.FromRegex != "" {
		if m.fromRegex, err = regexp.Compile(cfg.FromRegex); err != nil {
			return m, fmt.Errorf("invalid FromRegex %q: %w", cfg.FromRegex, err)
		}
	}
	if cfg.ToRegex != "" {
		if m.toRegex, err = regexp.Compile(cfg.ToRegex); err != nil {
			return m, fmt.Errorf("invalid ToRegex %q: %w", cfg.ToRegex, err)
		}
	}
	if cfg.RecipientRegex != "" {
		if m.recipientRegex, err = regexp.Compile(cfg.RecipientRegex); err != nil {
			return m, fmt.Errorf("invalid RecipientRegex %q: %w", cfg.RecipientRegex, err)
		}
	}
	if cfg.SubjectRegex != "" {
		if m.subjectRegex, err = regexp.Compile(cfg.SubjectRegex); err != nil {
			return m, fmt.Errorf("invalid SubjectRegex %q: %w", cfg.SubjectRegex, err)
		}
	}

	if len(cfg.Headers) > 0 {
		m.headers = make(map[string]string, len(cfg.Headers))
		for k, v := range cfg.Headers {
			key := textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(k))
			if key == "" {
				return m, fmt.Errorf("empty header key in Headers")
			}
			m.headers[key] = strings.ToLower(v)
		}
	}
	if len(cfg.HeadersRegex) > 0 {
		m.headersRegex = make(map[string]*regexp.Regexp, len(cfg.HeadersRegex))
		for k, pattern := range cfg.HeadersRegex {
			key := textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(k))
			if key == "" {
				return m, fmt.Errorf("empty header key in HeadersRegex")
			}
			re, err := regexp.Compile(pattern)
			if err != nil {
				return m, fmt.Errorf("invalid HeadersRegex[%s] %q: %w", key, pattern, err)
			}
			m.headersRegex[key] = re
		}
	}

	for _, f := range cfg.HasFlags {
		if trimmed := strings.TrimSpace(f); trimmed != "" {
			m.hasFlags = append(m.hasFlags, imap.CanonicalFlag(trimmed))
		}
	}
	for _, f := range cfg.NotFlags {
		if trimmed := strings.TrimSpace(f); trimmed != "" {
			m.notFlags = append(m.notFlags, imap.CanonicalFlag(trimmed))
		}
	}

	for _, sub := range cfg.All {
		cm, err := compileMatcher(sub)
		if err != nil {
			return m, err
		}
		m.all = append(m.all, cm)
	}
	for _, sub := range cfg.Any {
		cm, err := compileMatcher(sub)
		if err != nil {
			return m, err
		}
		m.any = append(m.any, cm)
	}
	if cfg.Not != nil {
		cm, err := compileMatcher(*cfg.Not)
		if err != nil {
			return m, err
		}
		m.not = &cm
	}

	return m, nil
}

// Evaluate runs rules in order and returns the first matching rule's Decision,
// or the configured default Decision if no rule matches.
func (e *Engine) Evaluate(meta MessageMeta) Decision {
	if e == nil {
		return Decision{Action: ActionForward, RuleName: "default"}
	}
	for _, r := range e.rules {
		if r.matcher.matches(meta) {
			return Decision{
				Action:         r.action,
				RuleName:       r.name,
				TargetMailbox:  r.targetMailbox,
				ForwardTo:      slices.Clone(r.forwardTo),
				SourceAction:   r.sourceAction,
				ArchiveMailbox: r.archiveMailbox,
			}
		}
	}
	return Decision{
		Action:         e.defaultAction,
		RuleName:       "default",
		TargetMailbox:  e.defaultTargetMailbox,
		ForwardTo:      slices.Clone(e.defaultForwardTo),
		SourceAction:   e.defaultSourceAction,
		ArchiveMailbox: e.defaultArchiveMailbox,
	}
}

var recipientHeaderKeys = []string{
	"To",
	"Cc",
	"Bcc",
	"Delivered-To",
	"X-Original-To",
	"Envelope-To",
}

func (m *compiledMatcher) matches(meta MessageMeta) bool {
	if m.from != "" && !headerContainsFold(meta.HeaderValues("From"), m.from) {
		return false
	}
	if m.fromRegex != nil && !headerMatchesRegex(meta.HeaderValues("From"), m.fromRegex) {
		return false
	}
	if m.to != "" && !headerContainsFold(meta.HeaderValues("To"), m.to) {
		return false
	}
	if m.toRegex != nil && !headerMatchesRegex(meta.HeaderValues("To"), m.toRegex) {
		return false
	}
	if m.cc != "" && !headerContainsFold(meta.HeaderValues("Cc"), m.cc) {
		return false
	}
	if m.recipient != "" && !multiHeaderContainsFold(meta, recipientHeaderKeys, m.recipient) {
		return false
	}
	if m.recipientRegex != nil && !multiHeaderMatchesRegex(meta, recipientHeaderKeys, m.recipientRegex) {
		return false
	}
	if m.subject != "" && !headerContainsFold(meta.HeaderValues("Subject"), m.subject) {
		return false
	}
	if m.subjectRegex != nil && !headerMatchesRegex(meta.HeaderValues("Subject"), m.subjectRegex) {
		return false
	}

	for key, wantSub := range m.headers {
		vals := meta.HeaderValues(key)
		if len(vals) == 0 {
			return false
		}
		if wantSub != "" && !headerContainsFold(vals, wantSub) {
			return false
		}
	}
	for key, re := range m.headersRegex {
		if !headerMatchesRegex(meta.HeaderValues(key), re) {
			return false
		}
	}

	for _, f := range m.hasFlags {
		if !slices.Contains(meta.Flags, f) {
			return false
		}
	}
	for _, f := range m.notFlags {
		if slices.Contains(meta.Flags, f) {
			return false
		}
	}

	if m.larger > 0 && meta.Size <= m.larger {
		return false
	}
	if m.smaller > 0 && meta.Size >= m.smaller {
		return false
	}

	for i := range m.all {
		if !m.all[i].matches(meta) {
			return false
		}
	}
	if len(m.any) > 0 {
		anyMatched := false
		for i := range m.any {
			if m.any[i].matches(meta) {
				anyMatched = true
				break
			}
		}
		if !anyMatched {
			return false
		}
	}
	if m.not != nil && m.not.matches(meta) {
		return false
	}

	return true
}

func headerContainsFold(values []string, lowerNeedle string) bool {
	for _, v := range values {
		if strings.Contains(strings.ToLower(v), lowerNeedle) {
			return true
		}
	}
	return false
}

func headerMatchesRegex(values []string, re *regexp.Regexp) bool {
	for _, v := range values {
		if re.MatchString(v) {
			return true
		}
	}
	return false
}

func multiHeaderContainsFold(meta MessageMeta, keys []string, lowerNeedle string) bool {
	for _, k := range keys {
		if headerContainsFold(meta.HeaderValues(k), lowerNeedle) {
			return true
		}
	}
	return false
}

func multiHeaderMatchesRegex(meta MessageMeta, keys []string, re *regexp.Regexp) bool {
	for _, k := range keys {
		if headerMatchesRegex(meta.HeaderValues(k), re) {
			return true
		}
	}
	return false
}
