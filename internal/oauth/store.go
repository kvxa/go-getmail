package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
	"golang.org/x/oauth2"
)

const (
	tokenExpiryMargin  = 60 * time.Second
	tokenRefreshTimout = 30 * time.Second
)

// StoredToken represents the JSON structure persisted to TokenFile.
type StoredToken struct {
	Provider     string    `json:"provider,omitempty"`
	Username     string    `json:"username,omitempty"`
	ClientID     string    `json:"client_id,omitempty"`
	Tenant       string    `json:"tenant,omitempty"`
	AccessToken  string    `json:"access_token"`
	TokenType    string    `json:"token_type,omitempty"`
	RefreshToken string    `json:"refresh_token"`
	Expiry       time.Time `json:"expiry,omitempty"`
}

// LoadTokenFile reads an OAuth2 token JSON file from disk.
func LoadTokenFile(path string) (*oauth2.Token, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var stored StoredToken
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("parse OAuth2 token file %q: %w", path, err)
	}
	if strings.TrimSpace(stored.AccessToken) == "" && strings.TrimSpace(stored.RefreshToken) == "" {
		return nil, fmt.Errorf("OAuth2 token file %q contains neither access_token nor refresh_token", path)
	}
	return &oauth2.Token{
		AccessToken:  strings.TrimSpace(stored.AccessToken),
		TokenType:    strings.TrimSpace(stored.TokenType),
		RefreshToken: strings.TrimSpace(stored.RefreshToken),
		Expiry:       stored.Expiry,
	}, nil
}

// SaveTokenFile atomically writes tok to path with 0600 permissions.
func SaveTokenFile(path string, p Params, tok *oauth2.Token) error {
	if tok == nil {
		return errors.New("cannot save nil OAuth2 token")
	}
	cleanPath := filepath.Clean(path)
	dir := filepath.Dir(cleanPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create token directory %q: %w", dir, err)
	}

	stored := StoredToken{
		Provider:     p.Provider,
		Username:     p.Username,
		ClientID:     p.ClientID,
		Tenant:       p.Tenant,
		AccessToken:  tok.AccessToken,
		TokenType:    tok.TokenType,
		RefreshToken: tok.RefreshToken,
		Expiry:       tok.Expiry,
	}
	payload, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')

	tmp, err := os.CreateTemp(dir, ".token-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp token file in %q: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, cleanPath); err != nil {
		return fmt.Errorf("persist token file %q: %w", cleanPath, err)
	}
	cleanup = false
	return nil
}

// ManagedTokenSource caches, refreshes, and persists OAuth2 tokens safely across goroutines.
type ManagedTokenSource struct {
	ctx    context.Context
	conf   *oauth2.Config
	params Params

	mu      sync.Mutex
	current *oauth2.Token
}

// NewManagedTokenSource creates a thread-safe OAuth2 TokenSource backed by TokenFile and/or RefreshToken.
func NewManagedTokenSource(ctx context.Context, p Params) (*ManagedTokenSource, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	conf, resolved, err := BuildConfig(p)
	if err != nil {
		return nil, err
	}
	return &ManagedTokenSource{
		ctx:    ctx,
		conf:   conf,
		params: resolved,
	}, nil
}

// InvalidateAccessToken clears a cached access token when the server rejects it before local expiry,
// forcing the next Token() call to refresh via the refresh token.
func (ts *ManagedTokenSource) InvalidateAccessToken(rejected string) {
	if rejected == "" {
		return
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.current != nil && ts.current.AccessToken == rejected && ts.current.RefreshToken != "" {
		ts.current.AccessToken = ""
		ts.current.Expiry = time.Time{}
	}
}

// Token returns a valid OAuth2 token, refreshing via the token endpoint and updating TokenFile when needed.
func (ts *ManagedTokenSource) Token() (*oauth2.Token, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	if ts.current == nil {
		tok, err := ts.loadInitialLocked()
		if err != nil {
			return nil, err
		}
		ts.current = tok
	}

	if isTokenUsable(ts.current) {
		return cloneToken(ts.current), nil
	}

	if ts.current.RefreshToken == "" {
		return nil, fmt.Errorf("OAuth2 access token expired and no refresh_token is available for %s", ts.params.Username)
	}

	fresh, err := ts.refreshWithTokenLocked(ts.current.RefreshToken)
	if err != nil && ts.params.TokenFile != "" {
		// If the operator re-ran 'go-getmail auth' while the daemon was running, reload TokenFile and retry once.
		if diskTok, loadErr := LoadTokenFile(ts.params.TokenFile); loadErr == nil {
			if isTokenUsable(diskTok) {
				ts.current = diskTok
				return cloneToken(ts.current), nil
			}
			if diskTok.RefreshToken != "" && diskTok.RefreshToken != ts.current.RefreshToken {
				if retried, retryErr := ts.refreshWithTokenLocked(diskTok.RefreshToken); retryErr == nil {
					fresh = retried
					err = nil
				}
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("refresh OAuth2 token for %s: %w", ts.params.Username, err)
	}

	ts.current = fresh
	if ts.params.TokenFile != "" {
		if saveErr := SaveTokenFile(ts.params.TokenFile, ts.params, fresh); saveErr != nil {
			log.WithField("user", ts.params.Username).Warnf("Failed to persist refreshed OAuth2 token to %s: %v", ts.params.TokenFile, saveErr)
		}
	}
	return cloneToken(ts.current), nil
}

func (ts *ManagedTokenSource) loadInitialLocked() (*oauth2.Token, error) {
	if ts.params.TokenFile != "" {
		tok, err := LoadTokenFile(ts.params.TokenFile)
		if err == nil {
			if tok.RefreshToken == "" && ts.params.RefreshToken != "" {
				tok.RefreshToken = ts.params.RefreshToken
			}
			return tok, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if ts.params.RefreshToken != "" {
			return &oauth2.Token{RefreshToken: ts.params.RefreshToken}, nil
		}
		return nil, fmt.Errorf(
			"OAuth2 token file %q not found for %s (run 'go-getmail auth' first)",
			ts.params.TokenFile,
			ts.params.Username,
		)
	}

	if ts.params.RefreshToken != "" {
		return &oauth2.Token{RefreshToken: ts.params.RefreshToken}, nil
	}
	return nil, fmt.Errorf("OAuth2 credentials missing for %s: set TokenFile or RefreshToken", ts.params.Username)
}

func (ts *ManagedTokenSource) refreshWithTokenLocked(refreshToken string) (*oauth2.Token, error) {
	reqCtx := ts.ctx
	if ts.params.HTTPClient != nil {
		reqCtx = context.WithValue(reqCtx, oauth2.HTTPClient, ts.params.HTTPClient)
	}
	reqCtx, cancel := context.WithTimeout(reqCtx, tokenRefreshTimout)
	defer cancel()

	fresh, err := ts.conf.TokenSource(reqCtx, &oauth2.Token{RefreshToken: refreshToken}).Token()
	if err != nil {
		return nil, err
	}
	if fresh.RefreshToken == "" {
		fresh.RefreshToken = refreshToken
	}
	return fresh, nil
}

func isTokenUsable(tok *oauth2.Token) bool {
	if tok == nil || strings.TrimSpace(tok.AccessToken) == "" {
		return false
	}
	if tok.Expiry.IsZero() {
		return true
	}
	return time.Until(tok.Expiry) > tokenExpiryMargin
}

func cloneToken(tok *oauth2.Token) *oauth2.Token {
	if tok == nil {
		return nil
	}
	cp := *tok
	return &cp
}
