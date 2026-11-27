package filter

import (
	"fmt"
	"net/textproto"
	"slices"
	"strings"
	"time"

	imap "github.com/emersion/go-imap"
)

// SearchConfig defines optional server-side IMAP SEARCH pre-filtering criteria.
// When configured, only messages matching these criteria on the source IMAP
// server enter the client-side YAML rule pipeline.
type SearchConfig struct {
	Unseen       bool
	Seen         bool
	Flagged      bool
	Unflagged    bool
	Answered     bool
	Unanswered   bool
	From         string
	To           string
	Cc           string
	Bcc          string
	Subject      string
	Body         []string
	Text         []string
	Header       map[string]string
	WithFlags    []string
	WithoutFlags []string
	Larger       uint32
	Smaller      uint32
	Since        string
	Before       string
	SinceAge     string
}

// IsEmpty reports whether no custom IMAP SEARCH criteria were set.
func (s *SearchConfig) IsEmpty() bool {
	if s == nil {
		return true
	}
	return !s.Unseen &&
		!s.Seen &&
		!s.Flagged &&
		!s.Unflagged &&
		!s.Answered &&
		!s.Unanswered &&
		s.From == "" &&
		s.To == "" &&
		s.Cc == "" &&
		s.Bcc == "" &&
		s.Subject == "" &&
		len(s.Body) == 0 &&
		len(s.Text) == 0 &&
		len(s.Header) == 0 &&
		len(s.WithFlags) == 0 &&
		len(s.WithoutFlags) == 0 &&
		s.Larger == 0 &&
		s.Smaller == 0 &&
		s.Since == "" &&
		s.Before == "" &&
		s.SinceAge == ""
}

// Validate checks conflicting flags, size bounds, and date/duration syntax.
func (s *SearchConfig) Validate() error {
	if s == nil {
		return nil
	}
	if s.Unseen && s.Seen {
		return fmt.Errorf("search: Unseen and Seen cannot both be true")
	}
	if s.Flagged && s.Unflagged {
		return fmt.Errorf("search: Flagged and Unflagged cannot both be true")
	}
	if s.Answered && s.Unanswered {
		return fmt.Errorf("search: Answered and Unanswered cannot both be true")
	}
	if s.Larger > 0 && s.Smaller > 0 && s.Larger >= s.Smaller {
		return fmt.Errorf("search: Larger (%d) must be less than Smaller (%d)", s.Larger, s.Smaller)
	}
	if s.Since != "" && s.SinceAge != "" {
		return fmt.Errorf("search: Since and SinceAge cannot both be set")
	}
	if s.Since != "" {
		if _, err := parseSearchDate(s.Since); err != nil {
			return fmt.Errorf("search: invalid Since %q: %w", s.Since, err)
		}
	}
	if s.Before != "" {
		if _, err := parseSearchDate(s.Before); err != nil {
			return fmt.Errorf("search: invalid Before %q: %w", s.Before, err)
		}
	}
	if s.SinceAge != "" {
		d, err := time.ParseDuration(s.SinceAge)
		if err != nil || d <= 0 {
			return fmt.Errorf("search: invalid SinceAge %q (expected positive duration like 24h or 168h)", s.SinceAge)
		}
	}
	return nil
}

// BuildCriteria constructs an *imap.SearchCriteria for server-side UidSearch.
// Non-deleted messages (UNDELETED) are enforced by default unless explicitly
// requested in WithFlags.
func (s *SearchConfig) BuildCriteria(now time.Time) (*imap.SearchCriteria, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}

	c := imap.NewSearchCriteria()
	if c.Header == nil {
		c.Header = make(textproto.MIMEHeader)
	}

	if s != nil {
		if s.Unseen {
			addUniqueFlag(&c.WithoutFlags, imap.SeenFlag)
		}
		if s.Seen {
			addUniqueFlag(&c.WithFlags, imap.SeenFlag)
		}
		if s.Flagged {
			addUniqueFlag(&c.WithFlags, imap.FlaggedFlag)
		}
		if s.Unflagged {
			addUniqueFlag(&c.WithoutFlags, imap.FlaggedFlag)
		}
		if s.Answered {
			addUniqueFlag(&c.WithFlags, imap.AnsweredFlag)
		}
		if s.Unanswered {
			addUniqueFlag(&c.WithoutFlags, imap.AnsweredFlag)
		}
		for _, f := range s.WithFlags {
			if trimmed := strings.TrimSpace(f); trimmed != "" {
				addUniqueFlag(&c.WithFlags, imap.CanonicalFlag(trimmed))
			}
		}
		for _, f := range s.WithoutFlags {
			if trimmed := strings.TrimSpace(f); trimmed != "" {
				addUniqueFlag(&c.WithoutFlags, imap.CanonicalFlag(trimmed))
			}
		}

		if s.From != "" {
			c.Header.Add("From", s.From)
		}
		if s.To != "" {
			c.Header.Add("To", s.To)
		}
		if s.Cc != "" {
			c.Header.Add("Cc", s.Cc)
		}
		if s.Bcc != "" {
			c.Header.Add("Bcc", s.Bcc)
		}
		if s.Subject != "" {
			c.Header.Add("Subject", s.Subject)
		}
		for k, v := range s.Header {
			key := strings.TrimSpace(k)
			if key != "" {
				c.Header.Add(key, v)
			}
		}

		for _, b := range s.Body {
			if b != "" {
				c.Body = append(c.Body, b)
			}
		}
		for _, t := range s.Text {
			if t != "" {
				c.Text = append(c.Text, t)
			}
		}

		c.Larger = s.Larger
		c.Smaller = s.Smaller

		if s.Since != "" {
			t, err := parseSearchDate(s.Since)
			if err != nil {
				return nil, err
			}
			c.Since = t
		} else if s.SinceAge != "" {
			d, err := time.ParseDuration(s.SinceAge)
			if err != nil {
				return nil, err
			}
			c.Since = now.Add(-d)
		}
		if s.Before != "" {
			t, err := parseSearchDate(s.Before)
			if err != nil {
				return nil, err
			}
			c.Before = t
		}
	}

	if !slices.Contains(c.WithFlags, imap.DeletedFlag) {
		addUniqueFlag(&c.WithoutFlags, imap.DeletedFlag)
	}

	return c, nil
}

func addUniqueFlag(dst *[]string, flag string) {
	if !slices.Contains(*dst, flag) {
		*dst = append(*dst, flag)
	}
}

func parseSearchDate(raw string) (time.Time, error) {
	layouts := []string{
		"2006-01-02",
		time.RFC3339,
		"02-Jan-2006",
	}
	trimmed := strings.TrimSpace(raw)
	for _, layout := range layouts {
		if t, err := time.Parse(layout, trimmed); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("expected YYYY-MM-DD or RFC3339 date")
}
