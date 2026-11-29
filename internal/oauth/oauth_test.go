package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func TestResolveParamsDefaultsAndCustomTenant(t *testing.T) {
	for _, alias := range []string{"microsoft", "Outlook", "OFFICE365"} {
		resolved, err := ResolveParams(Params{
			Provider: alias,
			Username: " user@outlook.com ",
		})
		if err != nil {
			t.Fatalf("ResolveParams(%q): %v", alias, err)
		}
		if resolved.Provider != ProviderMicrosoft {
			t.Fatalf("Provider=%q want %q", resolved.Provider, ProviderMicrosoft)
		}
		if resolved.ClientID != ThunderbirdClientID {
			t.Fatalf("ClientID=%q want %q", resolved.ClientID, ThunderbirdClientID)
		}
		if resolved.Tenant != DefaultMicrosoftTenant {
			t.Fatalf("Tenant=%q want %q", resolved.Tenant, DefaultMicrosoftTenant)
		}
		if len(resolved.Scopes) != 3 {
			t.Fatalf("Scopes=%v want 3 default scopes", resolved.Scopes)
		}
		if resolved.TokenURL != "https://login.microsoftonline.com/common/oauth2/v2.0/token" {
			t.Fatalf("TokenURL=%q", resolved.TokenURL)
		}
	}

	corp, err := ResolveParams(Params{
		Provider: "microsoft",
		Username: "alice@corp.example.com",
		ClientID: "custom-client-id",
		Tenant:   "contoso.onmicrosoft.com",
		Scopes:   []string{"offline_access", "https://outlook.office.com/IMAP.AccessAsUser.All"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if corp.ClientID != "custom-client-id" || corp.Tenant != "contoso.onmicrosoft.com" {
		t.Fatalf("unexpected corp params: %+v", corp)
	}
	if corp.AuthURL != "https://login.microsoftonline.com/contoso.onmicrosoft.com/oauth2/v2.0/authorize" {
		t.Fatalf("unexpected corp AuthURL: %s", corp.AuthURL)
	}

	if _, err := ResolveParams(Params{Provider: "unknown"}); err == nil {
		t.Fatal("expected unsupported provider error")
	}
	if _, err := ResolveParams(Params{Provider: "microsoft", Tenant: "bad/tenant"}); err == nil {
		t.Fatal("expected invalid tenant error")
	}
}

func TestAuthorizeLocalhostFlowWithPKCE(t *testing.T) {
	var sawVerifier atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/token" {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if r.Form.Get("client_id") != ThunderbirdClientID {
			t.Errorf("client_id=%q want %q", r.Form.Get("client_id"), ThunderbirdClientID)
		}
		if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") != "code-from-localhost" {
			t.Errorf("unexpected token form: %v", r.Form)
		}
		if r.Form.Get("code_verifier") != "" {
			sawVerifier.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"acc-local","token_type":"Bearer","refresh_token":"ref-local","expires_in":3600}`)
	}))
	defer srv.Close()

	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tok, err := Authorize(ctx, Params{
		Provider:   "microsoft",
		Username:   "user@outlook.com",
		AuthURL:    srv.URL + "/authorize",
		TokenURL:   srv.URL + "/token",
		HTTPClient: srv.Client(),
	}, AuthorizeOptions{
		Flow: FlowLocalhost,
		Out:  &out,
		OnAuthURL: func(authURL string) {
			u, err := url.Parse(authURL)
			if err != nil {
				t.Errorf("parse authURL: %v", err)
				return
			}
			q := u.Query()
			if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
				t.Errorf("missing PKCE challenge in %s", authURL)
			}
			if q.Get("login_hint") != "user@outlook.com" {
				t.Errorf("login_hint=%q", q.Get("login_hint"))
			}
			redirectURI := q.Get("redirect_uri")
			state := q.Get("state")

			go func() {
				// Simulate browser favicon probe first; listener must ignore it and stay open.
				_, _ = http.Get(redirectURI + "/favicon.ico")
				cb := redirectURI + "/?code=code-from-localhost&state=" + url.QueryEscape(state)
				resp, err := http.Get(cb)
				if err == nil {
					_ = resp.Body.Close()
				}
			}()
		},
	})
	if err != nil {
		t.Fatalf("Authorize localhost failed: %v", err)
	}
	if !sawVerifier.Load() {
		t.Fatal("expected code_verifier in token exchange")
	}
	if tok.AccessToken != "acc-local" || tok.RefreshToken != "ref-local" {
		t.Fatalf("unexpected token: %+v", tok)
	}
}

func TestAuthorizeManualAuthCodeAndDeviceFlows(t *testing.T) {
	var devicePolls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/devicecode":
			_, _ = io.WriteString(w, `{"device_code":"dev-123","user_code":"ABCD-EFGH","verification_uri":"https://login.microsoft.com/device","expires_in":900,"interval":1}`)
		case "/token":
			switch r.Form.Get("grant_type") {
			case "authorization_code":
				_, _ = io.WriteString(w, `{"access_token":"acc-manual","token_type":"Bearer","refresh_token":"ref-manual","expires_in":3600}`)
			case "urn:ietf:params:oauth:grant-type:device_code":
				if devicePolls.Add(1) == 1 {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"error":"authorization_pending"}`)
					return
				}
				_, _ = io.WriteString(w, `{"access_token":"acc-device","token_type":"Bearer","refresh_token":"ref-device","expires_in":3600}`)
			default:
				http.Error(w, "bad grant_type", http.StatusBadRequest)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Run("authcode flow with pasted nativeclient redirect URL", func(t *testing.T) {
		pr, pw := io.Pipe()
		var out bytes.Buffer
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		tok, err := Authorize(ctx, Params{
			Provider:   "microsoft",
			Username:   "corp@contoso.com",
			AuthURL:    srv.URL + "/authorize",
			TokenURL:   srv.URL + "/token",
			HTTPClient: srv.Client(),
		}, AuthorizeOptions{
			Flow: "authcode",
			In:   pr,
			Out:  &out,
			OnAuthURL: func(authURL string) {
				u, _ := url.Parse(authURL)
				state := u.Query().Get("state")
				redirectURI := u.Query().Get("redirect_uri")
				go func() {
					_, _ = io.WriteString(pw, redirectURI+"?code=manual-code&state="+url.QueryEscape(state)+"\n")
					_ = pw.Close()
				}()
			},
		})
		if err != nil {
			t.Fatalf("Authorize authcode failed: %v", err)
		}
		if tok.AccessToken != "acc-manual" || tok.RefreshToken != "ref-manual" {
			t.Fatalf("unexpected token: %+v", tok)
		}
	})

	t.Run("device flow polls until authorized", func(t *testing.T) {
		var out bytes.Buffer
		var gotUserCode string
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		tok, err := Authorize(ctx, Params{
			Provider:      "microsoft",
			Username:      "headless@outlook.com",
			DeviceAuthURL: srv.URL + "/devicecode",
			TokenURL:      srv.URL + "/token",
			HTTPClient:    srv.Client(),
		}, AuthorizeOptions{
			Flow: "device",
			Out:  &out,
			OnDeviceCode: func(da *oauth2.DeviceAuthResponse) {
				gotUserCode = da.UserCode
			},
		})
		if err != nil {
			t.Fatalf("Authorize device failed: %v", err)
		}
		if gotUserCode != "ABCD-EFGH" || !strings.Contains(out.String(), "ABCD-EFGH") {
			t.Fatalf("device user code not surfaced: got=%q out=%s", gotUserCode, out.String())
		}
		if tok.AccessToken != "acc-device" || tok.RefreshToken != "ref-device" {
			t.Fatalf("unexpected device token: %+v", tok)
		}
	})
}

func TestManagedTokenSourcePersistenceRotationAndReload(t *testing.T) {
	var refreshCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		call := refreshCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.Form.Get("refresh_token") {
		case "seed-rt":
			_, _ = io.WriteString(w, `{"access_token":"at-1","token_type":"Bearer","refresh_token":"rotated-rt-1","expires_in":3600}`)
		case "rotated-rt-1":
			_, _ = io.WriteString(w, `{"access_token":"at-2","token_type":"Bearer","refresh_token":"rotated-rt-2","expires_in":3600}`)
		case "fresh-disk-rt":
			_, _ = io.WriteString(w, `{"access_token":"at-from-disk","token_type":"Bearer","refresh_token":"fresh-disk-rt-2","expires_in":3600}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant", "call": call})
		}
	}))
	defer srv.Close()

	tokenPath := filepath.Join(t.TempDir(), "tokens", "outlook.json")
	params := Params{
		Provider:     "microsoft",
		Username:     "user@outlook.com",
		RefreshToken: "seed-rt",
		TokenFile:    tokenPath,
		TokenURL:     srv.URL + "/token",
		HTTPClient:   srv.Client(),
	}

	ts, err := NewManagedTokenSource(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}

	// First call uses seed RefreshToken and persists rotated token to TokenFile (0600).
	tok1, err := ts.Token()
	if err != nil {
		t.Fatalf("first Token(): %v", err)
	}
	if tok1.AccessToken != "at-1" || tok1.RefreshToken != "rotated-rt-1" {
		t.Fatalf("unexpected tok1: %+v", tok1)
	}

	info, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatalf("stat TokenFile: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("TokenFile perm=%o want 0600", perm)
	}

	// Cached access token is reused without extra HTTP calls.
	tokCached, err := ts.Token()
	if err != nil || tokCached.AccessToken != "at-1" || refreshCalls.Load() != 1 {
		t.Fatalf("expected cached token reuse, calls=%d tok=%+v err=%v", refreshCalls.Load(), tokCached, err)
	}

	// InvalidateAccessToken forces immediate refresh using rotated-rt-1.
	ts.InvalidateAccessToken("at-1")
	tok2, err := ts.Token()
	if err != nil {
		t.Fatalf("Token() after invalidate: %v", err)
	}
	if tok2.AccessToken != "at-2" || tok2.RefreshToken != "rotated-rt-2" {
		t.Fatalf("unexpected tok2: %+v", tok2)
	}

	// Simulate rotated-rt-2 becoming revoked while operator writes a new TokenFile via 'go-getmail auth'.
	if err := SaveTokenFile(tokenPath, params, &oauth2.Token{RefreshToken: "fresh-disk-rt"}); err != nil {
		t.Fatal(err)
	}
	ts.InvalidateAccessToken("at-2")
	tokRecovered, err := ts.Token()
	if err != nil {
		t.Fatalf("expected seamless recovery from updated TokenFile, got: %v", err)
	}
	if tokRecovered.AccessToken != "at-from-disk" {
		t.Fatalf("got AccessToken=%q want at-from-disk", tokRecovered.AccessToken)
	}
}

func TestXOAuth2ClientProtocol(t *testing.T) {
	c := NewXOAuth2Client("user@outlook.com", "ya29.tok")
	mech, ir, err := c.Start()
	if err != nil {
		t.Fatal(err)
	}
	if mech != "XOAUTH2" || string(ir) != "user=user@outlook.com\x01auth=Bearer ya29.tok\x01\x01" {
		t.Fatalf("unexpected Start: mech=%q ir=%q", mech, string(ir))
	}

	resp, err := c.Next([]byte(`{"status":"401","schemes":"Bearer","scope":"https://outlook.office.com/IMAP.AccessAsUser.All"}`))
	if err != nil || len(resp) != 0 {
		t.Fatalf("first Next should ack with empty slice, got resp=%q err=%v", resp, err)
	}
	wrapped := c.WrapAuthError(os.ErrPermission)
	if !strings.Contains(wrapped.Error(), "status=401") {
		t.Fatalf("expected wrapped XOAUTH2 status details, got: %v", wrapped)
	}
}
