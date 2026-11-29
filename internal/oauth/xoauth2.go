package oauth

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/emersion/go-sasl"
)

// XOAuth2Mechanism is the SASL mechanism name for OAuth 2.0 bearer authentication.
const XOAuth2Mechanism = "XOAUTH2"

// XOAuth2Error represents the JSON error payload sent by IMAP/SMTP servers on XOAUTH2 failure.
type XOAuth2Error struct {
	Status  string `json:"status"`
	Schemes string `json:"schemes"`
	Scope   string `json:"scope"`
	Raw     string `json:"-"`
}

func (e *XOAuth2Error) Error() string {
	if e.Status != "" {
		if e.Scope != "" {
			return fmt.Sprintf("XOAUTH2 authentication error (status=%s scope=%s)", e.Status, e.Scope)
		}
		return fmt.Sprintf("XOAUTH2 authentication error (status=%s)", e.Status)
	}
	return fmt.Sprintf("XOAUTH2 authentication error: %s", e.Raw)
}

// XOAuth2Client implements sasl.Client for IMAP AUTHENTICATE XOAUTH2.
type XOAuth2Client struct {
	username    string
	accessToken string
	step        int
	challenge   []byte
}

// NewXOAuth2Client constructs a sasl.Client that authenticates username with an OAuth2 bearer accessToken.
func NewXOAuth2Client(username, accessToken string) *XOAuth2Client {
	return &XOAuth2Client{
		username:    username,
		accessToken: accessToken,
	}
}

var _ sasl.Client = (*XOAuth2Client)(nil)

// Start returns the XOAUTH2 mechanism name and initial client response.
func (c *XOAuth2Client) Start() (mech string, ir []byte, err error) {
	c.step = 0
	c.challenge = nil
	ir = []byte("user=" + c.username + "\x01auth=Bearer " + c.accessToken + "\x01\x01")
	return XOAuth2Mechanism, ir, nil
}

// Next acknowledges a server error continuation with an empty response per the XOAUTH2 specification
// so the server finishes the command with a final NO response.
func (c *XOAuth2Client) Next(challenge []byte) ([]byte, error) {
	if c.step == 0 {
		c.step = 1
		c.challenge = append([]byte(nil), challenge...)
		return []byte{}, nil
	}
	if err := c.ServerError(); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("unexpected XOAUTH2 continuation challenge")
}

// ServerError returns the parsed XOAuth2Error if the server sent an error continuation challenge.
func (c *XOAuth2Client) ServerError() error {
	if len(c.challenge) == 0 {
		return nil
	}
	raw := strings.TrimSpace(string(c.challenge))
	parsed := &XOAuth2Error{Raw: raw}
	_ = json.Unmarshal(c.challenge, parsed)
	return parsed
}

// WrapAuthError enriches an IMAP/SMTP authentication error with any XOAUTH2 challenge details.
func (c *XOAuth2Client) WrapAuthError(err error) error {
	if err == nil {
		return nil
	}
	if srvErr := c.ServerError(); srvErr != nil {
		return fmt.Errorf("%w (%v)", err, srvErr)
	}
	return err
}
