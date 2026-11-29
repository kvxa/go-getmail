package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"

	"golang.org/x/oauth2"

	"github.com/kvxa/go-getmail/internal/config"
	"github.com/kvxa/go-getmail/internal/mail"
	"github.com/kvxa/go-getmail/internal/oauth"
)

const (
	defaultOutlookIMAPServer = "outlook.office365.com:993"
	defaultOutlookSMTPServer = "smtp.office365.com:587"
)

type authTarget struct {
	label      string
	params     oauth.Params
	imapServer string
	imapBox    string
	smtpServer string
	smtpTLS    string
}

func printMainUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  go-getmail [config.yaml]
  go-getmail auth [flags] [config.yaml]

Commands:
  auth    Obtain and save OAuth2 tokens (Microsoft Outlook / Microsoft 365)
  help    Show this help message
`)
}

type authOverrides struct {
	httpClient *http.Client
	authURL    string
	deviceURL  string
	tokenURL   string
}

func runAuth(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	return runAuthWithOverrides(ctx, args, stdin, stdout, stderr, authOverrides{})
}

func runAuthWithOverrides(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout, stderr io.Writer,
	ov authOverrides,
) error {
	fs := flag.NewFlagSet("go-getmail auth", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		flow              = fs.String("flow", oauth.FlowLocalhost, "OAuth2 flow: localhost | device | authcode")
		accountFilter     = fs.String("account", "", "Only authorize the named account from config file")
		provider          = fs.String("provider", oauth.ProviderMicrosoft, "OAuth2 provider in standalone -email mode")
		email             = fs.String("email", "", "Email address for standalone authorization without a config file")
		clientID          = fs.String("client-id", "", "Optional OAuth2 Client ID override (defaults to Thunderbird Client ID)")
		clientSecret      = fs.String("client-secret", "", "Optional OAuth2 Client Secret")
		tenant            = fs.String("tenant", "", "Optional Microsoft Entra tenant ID or domain (defaults to common)")
		tokenFile         = fs.String("token-file", "", "Path to write OAuth2 token JSON file (0600)")
		listenAddr        = fs.String("listen", "127.0.0.1:0", "Loopback listen address for -flow localhost")
		printRefreshToken = fs.Bool("print-refresh-token", false, "Print the refresh_token to stdout")
		testConn          = fs.Bool("test", false, "Verify IMAP/SMTP XOAUTH2 login after obtaining token")
	)

	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage:")
		_, _ = fmt.Fprintln(stderr, "  go-getmail auth [flags] [config.yaml]")
		_, _ = fmt.Fprintln(stderr, "  go-getmail auth -email user@outlook.com [flags]")
		_, _ = fmt.Fprintln(stderr, "\nFlags:")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	normalizedFlow, err := oauth.NormalizeFlow(*flow)
	if err != nil {
		return err
	}

	var targets []authTarget
	if strings.TrimSpace(*email) != "" {
		if fs.NArg() > 0 {
			return errors.New("cannot combine -email with a positional config file path")
		}
		params, err := oauth.ResolveParams(oauth.Params{
			Provider:      *provider,
			Username:      *email,
			ClientID:      *clientID,
			ClientSecret:  *clientSecret,
			Tenant:        *tenant,
			TokenFile:     *tokenFile,
			AuthURL:       ov.authURL,
			DeviceAuthURL: ov.deviceURL,
			TokenURL:      ov.tokenURL,
			HTTPClient:    ov.httpClient,
		})
		if err != nil {
			return err
		}
		targets = append(targets, authTarget{
			label:      params.Username,
			params:     params,
			imapServer: defaultOutlookIMAPServer,
			imapBox:    "INBOX",
			smtpServer: defaultOutlookSMTPServer,
			smtpTLS:    "starttls",
		})
	} else {
		cfgPath := ""
		if fs.NArg() > 0 {
			cfgPath = fs.Arg(0)
		}
		cfg, err := config.LoadForAuth(cfgPath)
		if err != nil {
			return err
		}
		targets, err = collectConfigAuthTargets(cfg, strings.TrimSpace(*accountFilter), strings.TrimSpace(*tokenFile), ov)
		if err != nil {
			return err
		}
	}

	for i, target := range targets {
		if i > 0 {
			_, _ = fmt.Fprintln(stdout)
		}
		_, _ = fmt.Fprintf(stdout, "=== Authorizing %s (%s) ===\n", target.label, target.params.Username)

		tok, err := oauth.Authorize(ctx, target.params, oauth.AuthorizeOptions{
			Flow:       normalizedFlow,
			In:         stdin,
			Out:        stdout,
			ListenAddr: *listenAddr,
		})
		if err != nil {
			return fmt.Errorf("%s: %w", target.label, err)
		}

		const divider = "------------------------------------------------------------"
		_, _ = fmt.Fprintf(stdout, "\n%s\nAuthorization succeeded for %s\n", divider, target.params.Username)

		if target.params.TokenFile != "" {
			if err := oauth.SaveTokenFile(target.params.TokenFile, target.params, tok); err != nil {
				return fmt.Errorf("%s: %w", target.label, err)
			}
			_, _ = fmt.Fprintf(stdout, "\nSaved OAuth2 token to:\n  %s\n", target.params.TokenFile)
		}

		if *printRefreshToken || target.params.TokenFile == "" {
			_, _ = fmt.Fprintf(stdout, "\nRefreshToken:\n\n%s\n", tok.RefreshToken)
		}

		_, _ = fmt.Fprintf(stdout, "\n%s\n", divider)

		if *testConn {
			_, _ = fmt.Fprintln(stdout)
			if err := probeAuthorizedEndpoints(ctx, target, tok, stdout); err != nil {
				return fmt.Errorf("%s connection test failed: %w", target.label, err)
			}
		}
	}

	return nil
}

func collectConfigAuthTargets(
	cfg *config.Config,
	accountFilter, cliTokenFile string,
	ov authOverrides,
) ([]authTarget, error) {
	var targets []authTarget
	indexByKey := make(map[string]int)
	matchedAccount := false

	addEndpoint := func(accName, role string, p oauth.Params, imapSrv, imapBox, smtpSrv, smtpTLS string) error {
		if strings.TrimSpace(p.Provider) == "" {
			return nil
		}
		p.AuthURL = ov.authURL
		p.DeviceAuthURL = ov.deviceURL
		p.TokenURL = ov.tokenURL
		p.HTTPClient = ov.httpClient

		resolved, err := oauth.ResolveParams(p)
		if err != nil {
			return err
		}
		// Share a single authorization pass when Source.IMAP and Source.SMTP target the same user and TokenFile.
		dedupKey := strings.Join([]string{
			resolved.Provider,
			strings.ToLower(resolved.Tenant),
			resolved.ClientID,
			strings.ToLower(resolved.Username),
			resolved.TokenFile,
		}, "\x00")
		if idx, exists := indexByKey[dedupKey]; exists {
			if targets[idx].imapServer == "" && imapSrv != "" {
				targets[idx].imapServer = imapSrv
				targets[idx].imapBox = imapBox
			}
			if targets[idx].smtpServer == "" && smtpSrv != "" {
				targets[idx].smtpServer = smtpSrv
				targets[idx].smtpTLS = smtpTLS
			}
			return nil
		}

		indexByKey[dedupKey] = len(targets)
		targets = append(targets, authTarget{
			label:      fmt.Sprintf("%s / %s", accName, role),
			params:     resolved,
			imapServer: imapSrv,
			imapBox:    imapBox,
			smtpServer: smtpSrv,
			smtpTLS:    smtpTLS,
		})
		return nil
	}

	for _, acc := range cfg.Accounts {
		if accountFilter != "" && !strings.EqualFold(acc.Name, accountFilter) {
			continue
		}
		matchedAccount = true

		if err := addEndpoint(
			acc.Name,
			"Source.IMAP",
			acc.Source.IMAP.OAuthParams(),
			acc.Source.IMAP.Server,
			acc.Source.IMAP.Mailbox,
			"",
			"",
		); err != nil {
			return nil, err
		}
		if acc.EffectiveSMTP.Server != "" {
			if err := addEndpoint(
				acc.Name,
				"Source.SMTP",
				acc.EffectiveSMTP.OAuthParams(),
				"",
				"",
				acc.EffectiveSMTP.Server,
				acc.EffectiveSMTP.TLSMode,
			); err != nil {
				return nil, err
			}
		}
		if strings.TrimSpace(acc.Target.IMAP.Server) != "" {
			if err := addEndpoint(
				acc.Name,
				"Target.IMAP",
				acc.Target.IMAP.OAuthParams(),
				acc.Target.IMAP.Server,
				acc.Target.IMAP.Mailbox,
				"",
				"",
			); err != nil {
				return nil, err
			}
		}
	}

	if accountFilter != "" && !matchedAccount {
		return nil, fmt.Errorf("account %q not found in configuration", accountFilter)
	}
	if len(targets) == 0 {
		return nil, errors.New("no OAuth2 endpoints (Provider: microsoft) found in configuration")
	}

	if cliTokenFile != "" {
		if len(targets) > 1 {
			return nil, errors.New("-token-file cannot be used when authorizing multiple distinct OAuth2 accounts; set TokenFile in config or pass -account")
		}
		targets[0].params.TokenFile = cliTokenFile
	}

	return targets, nil
}

func probeAuthorizedEndpoints(ctx context.Context, target authTarget, tok *oauth2.Token, out io.Writer) error {
	staticTS := oauth2.StaticTokenSource(tok)

	if target.imapServer != "" {
		_, _ = fmt.Fprintf(out, "Testing IMAP XOAUTH2 on %s...\n", target.imapServer)
		srv := &mail.ServerConn{
			Server:   target.imapServer,
			Username: target.params.Username,
			Provider: target.params.Provider,
			OAuth:    target.params,
			Mailbox:  target.imapBox,
		}
		srv.SetTokenSource(staticTS)
		if err := srv.Probe(ctx); err != nil {
			return fmt.Errorf("IMAP %s: %w", target.imapServer, err)
		}
		_, _ = fmt.Fprintln(out, "IMAP XOAUTH2 authentication succeeded.")
	}

	if target.smtpServer != "" {
		_, _ = fmt.Fprintf(out, "Testing SMTP XOAUTH2 on %s...\n", target.smtpServer)
		smtpConn := &mail.SMTPConn{
			Server:   target.smtpServer,
			Username: target.params.Username,
			Provider: target.params.Provider,
			OAuth:    target.params,
			From:     target.params.Username,
			TLSMode:  target.smtpTLS,
		}
		smtpConn.SetTokenSource(staticTS)
		if err := smtpConn.Probe(ctx); err != nil {
			return fmt.Errorf("SMTP %s: %w", target.smtpServer, err)
		}
		_, _ = fmt.Fprintln(out, "SMTP XOAUTH2 authentication succeeded.")
	}

	return nil
}
