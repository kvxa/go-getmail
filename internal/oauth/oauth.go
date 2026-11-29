package oauth

import (
	"fmt"
	"net/http"
	"strings"

	"golang.org/x/oauth2"
)

const (
	// ProviderMicrosoft identifies Microsoft Personal (Outlook/Hotmail/Live) and Microsoft 365 accounts.
	ProviderMicrosoft = "microsoft"

	// ThunderbirdClientID is Mozilla Thunderbird's public OAuth2 application ID registered on Microsoft Entra ID.
	ThunderbirdClientID = "9e5f94bc-e8a4-4e73-b8be-63364c29d753"

	// DefaultMicrosoftTenant supports both personal Microsoft accounts and organizational Entra ID tenants.
	DefaultMicrosoftTenant = "common"

	FlowLocalhost = "localhost"
	FlowDevice    = "device"
	FlowAuthCode  = "authcode"
)

// DefaultMicrosoftScopes grants offline refresh tokens plus IMAP and SMTP XOAUTH2 access.
var DefaultMicrosoftScopes = []string{
	"offline_access",
	"https://outlook.office.com/IMAP.AccessAsUser.All",
	"https://outlook.office.com/SMTP.Send",
}

// Params holds OAuth2 provider settings and token persistence coordinates for a mail endpoint.
type Params struct {
	Provider     string
	Username     string
	ClientID     string
	ClientSecret string
	Tenant       string
	RefreshToken string
	TokenFile    string
	Scopes       []string

	// Optional overrides primarily used by tests or custom OAuth2 deployments.
	AuthURL       string
	DeviceAuthURL string
	TokenURL      string
	RedirectURL   string
	HTTPClient    *http.Client
}

// NormalizeProvider maps supported provider names and aliases onto canonical identifiers.
func NormalizeProvider(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "", nil
	case "microsoft", "outlook", "office365":
		return ProviderMicrosoft, nil
	default:
		return "", fmt.Errorf("unsupported OAuth2 Provider %q (supported: microsoft)", raw)
	}
}

// NormalizeFlow maps CLI OAuth2 authorization flow names onto canonical values.
func NormalizeFlow(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "localhost", "localhostauthcode":
		return FlowLocalhost, nil
	case "device", "devicecode":
		return FlowDevice, nil
	case "authcode", "oob", "nativeclient":
		return FlowAuthCode, nil
	default:
		return "", fmt.Errorf("unsupported OAuth2 flow %q (valid: localhost, device, authcode)", raw)
	}
}

// NativeClientRedirectURL returns Microsoft's standard out-of-band redirect URI for desktop/CLI apps.
func NativeClientRedirectURL(tenant string) string {
	t := strings.TrimSpace(tenant)
	if t == "" {
		t = DefaultMicrosoftTenant
	}
	return fmt.Sprintf("https://login.microsoftonline.com/%s/oauth2/nativeclient", t)
}

func validateTenant(tenant string) error {
	if strings.ContainsAny(tenant, "/\\?# \t\r\n") {
		return fmt.Errorf("invalid OAuth2 Tenant %q", tenant)
	}
	return nil
}

// ResolveParams normalizes provider defaults and validates OAuth2 endpoint parameters.
func ResolveParams(p Params) (Params, error) {
	provider, err := NormalizeProvider(p.Provider)
	if err != nil {
		return Params{}, err
	}
	if provider == "" {
		return Params{}, fmt.Errorf("OAuth2 Provider is required")
	}

	resolved := p
	resolved.Provider = provider
	resolved.Username = strings.TrimSpace(p.Username)
	resolved.ClientID = strings.TrimSpace(p.ClientID)
	resolved.Tenant = strings.TrimSpace(p.Tenant)
	resolved.RefreshToken = strings.TrimSpace(p.RefreshToken)
	resolved.TokenFile = strings.TrimSpace(p.TokenFile)

	if resolved.ClientID == "" {
		resolved.ClientID = ThunderbirdClientID
	}
	if resolved.Tenant == "" {
		resolved.Tenant = DefaultMicrosoftTenant
	}
	if err := validateTenant(resolved.Tenant); err != nil {
		return Params{}, err
	}

	var scopes []string
	for _, s := range p.Scopes {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			scopes = append(scopes, trimmed)
		}
	}
	if len(scopes) == 0 {
		scopes = append([]string(nil), DefaultMicrosoftScopes...)
	}
	resolved.Scopes = scopes

	baseURL := "https://login.microsoftonline.com/" + resolved.Tenant + "/oauth2/v2.0"
	if strings.TrimSpace(resolved.AuthURL) == "" {
		resolved.AuthURL = baseURL + "/authorize"
	}
	if strings.TrimSpace(resolved.DeviceAuthURL) == "" {
		resolved.DeviceAuthURL = baseURL + "/devicecode"
	}
	if strings.TrimSpace(resolved.TokenURL) == "" {
		resolved.TokenURL = baseURL + "/token"
	}

	return resolved, nil
}

// BuildConfig builds an oauth2.Config and normalized Params from p.
func BuildConfig(p Params) (*oauth2.Config, Params, error) {
	resolved, err := ResolveParams(p)
	if err != nil {
		return nil, Params{}, err
	}

	conf := &oauth2.Config{
		ClientID:     resolved.ClientID,
		ClientSecret: resolved.ClientSecret,
		Scopes:       append([]string(nil), resolved.Scopes...),
		RedirectURL:  resolved.RedirectURL,
		Endpoint: oauth2.Endpoint{
			AuthURL:       resolved.AuthURL,
			DeviceAuthURL: resolved.DeviceAuthURL,
			TokenURL:      resolved.TokenURL,
			AuthStyle:     oauth2.AuthStyleInParams,
		},
	}
	return conf, resolved, nil
}

// CacheKey returns a collision-free key for sharing a ManagedTokenSource across IMAP and SMTP sessions.
func (p Params) CacheKey() string {
	resolved, err := ResolveParams(p)
	if err != nil {
		return strings.Join([]string{
			strings.ToLower(strings.TrimSpace(p.Provider)),
			strings.ToLower(strings.TrimSpace(p.Username)),
			strings.TrimSpace(p.TokenFile),
			strings.TrimSpace(p.RefreshToken),
		}, "\x00")
	}
	return strings.Join([]string{
		resolved.Provider,
		strings.ToLower(resolved.Tenant),
		resolved.ClientID,
		strings.ToLower(resolved.Username),
		resolved.TokenFile,
		resolved.RefreshToken,
		strings.Join(resolved.Scopes, " "),
	}, "\x00")
}
