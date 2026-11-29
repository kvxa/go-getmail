package oauth

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// AuthorizeOptions configures interactive CLI OAuth2 authorization.
type AuthorizeOptions struct {
	Flow       string
	In         io.Reader
	Out        io.Writer
	ListenAddr string

	// Optional hooks for automated tests.
	OnAuthURL    func(authURL string)
	OnDeviceCode func(resp *oauth2.DeviceAuthResponse)
}

// Authorize runs an interactive OAuth2 flow (localhost PKCE, device code, or manual authcode PKCE)
// and returns the obtained token pair.
func Authorize(ctx context.Context, p Params, opts AuthorizeOptions) (*oauth2.Token, error) {
	flow, err := NormalizeFlow(opts.Flow)
	if err != nil {
		return nil, err
	}

	conf, resolved, err := BuildConfig(p)
	if err != nil {
		return nil, err
	}

	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	if resolved.HTTPClient != nil {
		ctx = context.WithValue(ctx, oauth2.HTTPClient, resolved.HTTPClient)
	}

	switch flow {
	case FlowDevice:
		return authorizeDevice(ctx, conf, out, opts.OnDeviceCode)
	case FlowAuthCode:
		in := opts.In
		if in == nil {
			in = os.Stdin
		}
		return authorizeManualAuthCode(ctx, conf, resolved, in, out, opts.OnAuthURL)
	case FlowLocalhost:
		return authorizeLocalhost(ctx, conf, resolved, opts.ListenAddr, opts.In, out, opts.OnAuthURL)
	default:
		return nil, fmt.Errorf("unsupported OAuth2 flow %q", flow)
	}
}

func authorizeDevice(
	ctx context.Context,
	conf *oauth2.Config,
	out io.Writer,
	onDeviceCode func(*oauth2.DeviceAuthResponse),
) (*oauth2.Token, error) {
	da, err := conf.DeviceAuth(ctx)
	if err != nil {
		return nil, fmt.Errorf("request device code: %w", err)
	}

	if da.VerificationURIComplete != "" {
		_, _ = fmt.Fprintf(out, "Open the following URL to authorize:\n  %s\n\nOr visit %s and enter code: %s\nWaiting for authorization...\n",
			da.VerificationURIComplete, da.VerificationURI, da.UserCode)
	} else {
		_, _ = fmt.Fprintf(out, "Visit %s and enter code: %s\nWaiting for authorization...\n",
			da.VerificationURI, da.UserCode)
	}

	if onDeviceCode != nil {
		onDeviceCode(da)
	}

	tok, err := conf.DeviceAccessToken(ctx, da)
	if err != nil {
		return nil, fmt.Errorf("exchange device code: %w", err)
	}
	return tok, nil
}

func authorizeManualAuthCode(
	ctx context.Context,
	conf *oauth2.Config,
	resolved Params,
	in io.Reader,
	out io.Writer,
	onAuthURL func(string),
) (*oauth2.Token, error) {
	state, err := randomState()
	if err != nil {
		return nil, err
	}
	verifier := oauth2.GenerateVerifier()

	confCopy := *conf
	if strings.TrimSpace(confCopy.RedirectURL) == "" {
		confCopy.RedirectURL = NativeClientRedirectURL(resolved.Tenant)
	}

	authURL := confCopy.AuthCodeURL(state, buildAuthCodeOptions(verifier, resolved.Username)...)
	_, _ = fmt.Fprintf(out, "Open the following URL in your browser and sign in:\n\n%s\n\nPaste the redirected URL (or authorization code) and press Enter:\n> ", authURL)
	if onAuthURL != nil {
		onAuthURL(authURL)
	}

	line, err := readLineContext(ctx, in)
	if err != nil {
		return nil, err
	}
	code, err := ParseAuthCallbackInput(line, state)
	if err != nil {
		return nil, err
	}

	_, _ = fmt.Fprintln(out, "\nExchanging authorization code for token...")
	tok, err := confCopy.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, fmt.Errorf("exchange authorization code: %w", err)
	}
	return tok, nil
}

type authResult struct {
	code string
	err  error
}

func authorizeLocalhost(
	ctx context.Context,
	conf *oauth2.Config,
	resolved Params,
	listenAddr string,
	in io.Reader,
	out io.Writer,
	onAuthURL func(string),
) (*oauth2.Token, error) {
	if strings.TrimSpace(listenAddr) == "" {
		listenAddr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen on loopback redirect %s: %w", listenAddr, err)
	}
	defer func() { _ = ln.Close() }()

	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		return nil, fmt.Errorf("unexpected listener address type %T", ln.Addr())
	}

	state, err := randomState()
	if err != nil {
		return nil, err
	}
	verifier := oauth2.GenerateVerifier()

	confCopy := *conf
	confCopy.RedirectURL = fmt.Sprintf("http://127.0.0.1:%d", tcpAddr.Port)

	resCh := make(chan authResult, 2)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/favicon.ico" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		if q.Get("code") == "" && q.Get("error") == "" {
			http.Error(w, "Waiting for OAuth2 authorization callback.", http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")

		code, cbErr := validateCallbackQuery(q, state)
		if cbErr != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, "<!doctype html><html><body><h3>Authorization failed</h3><p>%s</p></body></html>",
				html.EscapeString(cbErr.Error()))
			select {
			case resCh <- authResult{err: cbErr}:
			default:
			}
			return
		}

		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "<!doctype html><html><body><h3>Authorization completed</h3><p>You can close this tab and return to go-getmail.</p></body></html>")
		select {
		case resCh <- authResult{code: code}:
		default:
		}
	})

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	authURL := confCopy.AuthCodeURL(state, buildAuthCodeOptions(verifier, resolved.Username)...)
	_, _ = fmt.Fprintf(
		out,
		"Open the following URL in your browser and sign in:\n\n%s\n\nWaiting for callback on %s (if authorizing from a remote browser, paste the final redirected URL here and press Enter)...\n",
		authURL,
		confCopy.RedirectURL,
	)

	if in != nil {
		go func() {
			line, readErr := readLine(in)
			if readErr != nil || strings.TrimSpace(line) == "" {
				return
			}
			code, parseErr := ParseAuthCallbackInput(line, state)
			select {
			case resCh <- authResult{code: code, err: parseErr}:
			default:
			}
		}()
	}

	if onAuthURL != nil {
		onAuthURL(authURL)
	}

	var code string
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-resCh:
		if res.err != nil {
			return nil, res.err
		}
		code = res.code
	}

	_, _ = fmt.Fprintln(out, "\nExchanging authorization code for token...")
	tok, err := confCopy.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, fmt.Errorf("exchange authorization code: %w", err)
	}
	return tok, nil
}

// ParseAuthCallbackInput extracts an authorization code from either a full redirect URL or a raw code string.
func ParseAuthCallbackInput(raw, expectedState string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("empty authorization callback input")
	}

	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") || strings.Contains(trimmed, "?code=") || strings.Contains(trimmed, "&code=") || strings.Contains(trimmed, "error=") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return "", fmt.Errorf("invalid callback URL: %w", err)
		}
		return validateCallbackQuery(u.Query(), expectedState)
	}

	return trimmed, nil
}

func validateCallbackQuery(q url.Values, expectedState string) (string, error) {
	if errCode := strings.TrimSpace(q.Get("error")); errCode != "" {
		desc := strings.TrimSpace(q.Get("error_description"))
		if desc != "" {
			return "", fmt.Errorf("OAuth2 authorization error %q: %s", errCode, desc)
		}
		return "", fmt.Errorf("OAuth2 authorization error %q", errCode)
	}

	if expectedState != "" {
		gotState := q.Get("state")
		if gotState == "" || subtle.ConstantTimeCompare([]byte(gotState), []byte(expectedState)) != 1 {
			return "", errors.New("OAuth2 state mismatch in callback URL")
		}
	}

	code := strings.TrimSpace(q.Get("code"))
	if code == "" {
		return "", errors.New("callback URL does not contain an authorization code")
	}
	return code, nil
}

func buildAuthCodeOptions(verifier, loginHint string) []oauth2.AuthCodeOption {
	opts := []oauth2.AuthCodeOption{
		oauth2.S256ChallengeOption(verifier),
	}
	if trimmed := strings.TrimSpace(loginHint); trimmed != "" {
		opts = append(opts, oauth2.SetAuthURLParam("login_hint", trimmed))
	}
	return opts
}

func randomState() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func readLine(r io.Reader) (string, error) {
	br := bufio.NewReader(r)
	line, err := br.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func readLineContext(ctx context.Context, r io.Reader) (string, error) {
	type result struct {
		line string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := readLine(r)
		ch <- result{line: line, err: err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case res := <-ch:
		return res.line, res.err
	}
}
