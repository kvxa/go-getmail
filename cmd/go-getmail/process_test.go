package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestProcessHealthAndSignalShutdown(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}

	bin := filepath.Join(t.TempDir(), "go-getmail-test")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = "."
	out, err := build.CombinedOutput()
	if err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}

	cfgPath := filepath.Join(t.TempDir(), "go-getmail.yaml")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	cfg := `
DeleteSource: true
ReconnectDelay: 1
HandleDelay: 5
Metrics:
  ListenAddress: "127.0.0.1:` + strconv.Itoa(port) + `"
Logging:
  Level: info
Accounts:
- Name: proc-test
  HandleDelay: 0
  Search:
    Unseen: true
  Filter:
    DefaultAction: skip
    Rules:
      - Name: allow-alerts
        Match:
          Subject: "Alert"
        Action: forward
  Source:
    IMAP:
      Server: 127.0.0.1:1
      Username: u
      Password: p
      Mailbox: INBOX
  Target:
    IMAP:
      Server: 127.0.0.1:2
      Username: u
      Password: p
      Mailbox: INBOX
`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, cfgPath)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = io.MultiWriter(&stderr, os.Stderr)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	base := "http://127.0.0.1:" + strconv.Itoa(port)
	deadline := time.Now().Add(5 * time.Second)
	var healthzOK bool
	for time.Now().Before(deadline) {
		resp, err := http.Get(base + "/healthz")
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK && strings.Contains(string(body), `"ok"`) {
				healthzOK = true
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !healthzOK {
		_ = cmd.Process.Kill()
		t.Fatalf("healthz not ready\nstderr=%s\nstdout=%s", stderr.String(), stdout.String())
	}

	resp, err := http.Get(base + "/readyz")
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatal(err)
	}
	readyBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(readyBody), "degraded") {
		_ = cmd.Process.Kill()
		t.Fatalf("readyz status=%d body=%s", resp.StatusCode, readyBody)
	}

	resp, err = http.Get(base + "/metrics")
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatal(err)
	}
	metricsBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	metrics := string(metricsBody)
	for _, metricName := range []string{
		"mail_account_state_info",
		"mail_account_state{",
		"mail_account_filter_actions_total{",
	} {
		if !strings.Contains(metrics, metricName) {
			_ = cmd.Process.Kill()
			t.Fatalf("metrics missing %s:\n%s", metricName, metrics)
		}
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		_ = cmd.Process.Kill()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("exit err=%v stderr=%s", err, stderr.String())
		}
	case <-time.After(8 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("process did not exit after SIGTERM")
	}

	combined := stderr.String() + stdout.String()
	for _, want := range []string{"Shutdown signal received", "Shutdown complete", "state_name="} {
		if !strings.Contains(combined, want) {
			t.Fatalf("missing %q in logs:\n%s", want, combined)
		}
	}
}

func TestAuthCLISubcommandStandaloneAndConfigModes(t *testing.T) {
	srv := newMockOAuthServer(t)
	defer srv.Close()

	t.Run("standalone -email device flow prints RefreshToken", func(t *testing.T) {
		var stdout, stderr strings.Builder
		err := runAuthWithOverrides(
			context.Background(),
			[]string{"-flow", "device", "-email", "person@outlook.com"},
			strings.NewReader(""),
			&stdout,
			&stderr,
			authOverrides{
				httpClient: srv.Client(),
				deviceURL:  srv.URL + "/devicecode",
				tokenURL:   srv.URL + "/token",
			},
		)
		if err != nil {
			t.Fatalf("runAuth standalone failed: %v\nstderr=%s", err, stderr.String())
		}
		if !strings.Contains(stdout.String(), "------------------------------------------------------------") ||
			!strings.Contains(stdout.String(), "RefreshToken:\n\nmock-refresh-token\n") {
			t.Fatalf("expected framed RefreshToken in stdout, got:\n%s", stdout.String())
		}
	})

	t.Run("config-driven mode deduplicates Source.IMAP and Source.SMTP and writes TokenFile", func(t *testing.T) {
		dir := t.TempDir()
		tokPath := filepath.Join(dir, "outlook-token.json")
		cfgPath := filepath.Join(dir, "go-getmail.yaml")
		cfgYAML := `
Accounts:
  - Name: Corp Outlook
    Filter:
      DefaultAction: skip
      Rules:
        - Name: fwd
          Match:
            Subject: "Alert"
          Action: forward
          ForwardTo:
            - ops@example.com
    Source:
      IMAP:
        Server: outlook.office365.com:993
        Username: staff@contoso.com
        Provider: microsoft
        TokenFile: "` + filepath.ToSlash(tokPath) + `"
        Mailbox: INBOX
      SMTP:
        Server: smtp.office365.com:587
`
		if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
			t.Fatal(err)
		}

		var stdout, stderr strings.Builder
		err := runAuthWithOverrides(
			context.Background(),
			[]string{"-flow", "device", cfgPath},
			strings.NewReader(""),
			&stdout,
			&stderr,
			authOverrides{
				httpClient: srv.Client(),
				deviceURL:  srv.URL + "/devicecode",
				tokenURL:   srv.URL + "/token",
			},
		)
		if err != nil {
			t.Fatalf("runAuth config failed: %v\nstderr=%s", err, stderr.String())
		}
		if got := strings.Count(stdout.String(), "=== Authorizing"); got != 1 {
			t.Fatalf("expected 1 deduplicated authorization pass for IMAP+SMTP, got %d:\n%s", got, stdout.String())
		}
		if strings.Contains(stdout.String(), "RefreshToken:") {
			t.Fatalf("should not print raw RefreshToken when TokenFile is saved unless -print-refresh-token is set:\n%s", stdout.String())
		}
		data, err := os.ReadFile(tokPath)
		if err != nil {
			t.Fatalf("read saved TokenFile: %v", err)
		}
		if !strings.Contains(string(data), `"refresh_token": "mock-refresh-token"`) {
			t.Fatalf("unexpected TokenFile content:\n%s", string(data))
		}
	})
}

func newMockOAuthServer(t *testing.T) *httpTestServer {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/devicecode", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"device_code":"dc-1","user_code":"CODE-1234","verification_uri":"https://login.microsoft.com/device","expires_in":900,"interval":1}`)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"mock-access-token","token_type":"Bearer","refresh_token":"mock-refresh-token","expires_in":3600}`)
	})
	return startLocalHTTPServer(t, mux)
}

type httpTestServer struct {
	URL string
	srv *http.Server
	ln  net.Listener
}

func (s *httpTestServer) Client() *http.Client {
	return &http.Client{Timeout: 5 * time.Second}
}

func (s *httpTestServer) Close() {
	_ = s.srv.Close()
	_ = s.ln.Close()
}

func startLocalHTTPServer(t *testing.T, h http.Handler) *httpTestServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		_ = srv.Serve(ln)
	}()
	return &httpTestServer{
		URL: "http://" + ln.Addr().String(),
		srv: srv,
		ln:  ln,
	}
}
