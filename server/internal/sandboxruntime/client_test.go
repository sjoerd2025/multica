package sandboxruntime

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestExecContract(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/process" || r.Header.Get("ate-target-actor") != "team/actor" || r.Header.Get("Authorization") != "Bearer router-secret" {
			t.Errorf("incorrect exec routing or authentication")
		}
		var in Request
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		if len(in.Command) != 3 || in.Command[2] != "a; $(touch file)" || in.Cwd != "/work" || in.EnvVars["MODE"] != "test" || in.Timeout != "1m" {
			t.Errorf("request changed: %+v", in)
		}
		fmt.Fprint(w, `{"stdout":"answer","stderr":"diagnostic","exitCode":7}`)
	}))
	defer server.Close()
	client, err := New(Config{RouterURL: server.URL, RouterToken: "router-secret", Atespace: "team", Actor: "actor"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	result, err := client.Exec(ctx, Request{Command: []string{"agent", "--prompt", "a; $(touch file)"}, Cwd: "/work", EnvVars: map[string]string{"MODE": "test"}, Timeout: "1m"})
	if err != nil || result.ExitCode != 7 || result.Stdout != "answer" || result.Stderr != "diagnostic" {
		t.Fatalf("result=%+v error=%v", result, err)
	}
}

func TestExecFailures(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"server", "secret echoed by upstream", 500},
		{"redirect", "secret", 302},
		{"malformed", "not JSON secret", 200},
		{"missing exit", `{"stdout":"","stderr":""}`, 200},
		{"null", "null", 200},
		{"oversize", strings.Repeat("x", responseLimit+1), 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", "/other")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			client, err := New(Config{RouterURL: server.URL, Atespace: "team", Actor: "actor"})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_, err = client.Exec(ctx, Request{Command: []string{"fake-agent"}})
			if err == nil || strings.Contains(err.Error(), "secret") || calls.Load() != 1 {
				t.Fatalf("calls=%d error=%v", calls.Load(), err)
			}
		})
	}
}

func TestExecCancellation(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Drain the body so the HTTP server can observe the client disconnect.
		var in Request
		_ = json.NewDecoder(r.Body).Decode(&in)
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	client, err := New(Config{RouterURL: server.URL, Atespace: "team", Actor: "actor"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := client.Exec(ctx, Request{Command: []string{"fake-agent"}}); done <- err }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("exec did not start")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v", err)
	}
}

func TestClientConfig(t *testing.T) {
	for _, cfg := range []Config{
		{RouterURL: "http://example.com", Atespace: "team", Actor: "actor"},
		{RouterURL: "https://user:secret@example.com", Atespace: "team", Actor: "actor"},
		{RouterURL: "https://example.com?key=secret", Atespace: "team", Actor: "actor"},
		{RouterURL: "https://example.com", Atespace: "team/other", Actor: "actor"},
		{RouterURL: "https://example.com", Atespace: "team", Actor: "actor", CertFile: "missing"},
		{RouterURL: "https://example.com", Atespace: "team", Actor: "actor", CAFile: "missing"},
	} {
		if _, err := New(cfg); err == nil {
			t.Fatalf("accepted invalid configuration")
		}
	}
	client, err := New(Config{RouterURL: "http://localhost:8000", Atespace: "team", Actor: "actor"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Exec(context.Background(), Request{Command: []string{"fake"}}); err == nil {
		t.Fatal("accepted unbounded exec")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, req := range []Request{{}, {Command: []string{"fake"}, Timeout: "-1s"}, {Command: []string{"fake"}, Timeout: "bad"}} {
		if _, err := client.Exec(ctx, req); err == nil {
			t.Fatal("accepted invalid request")
		}
	}
}

func TestRouterTLSCredentials(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) != 1 {
			t.Error("client certificate not presented")
		}
		fmt.Fprint(w, `{"stdout":"","stderr":"","exitCode":0}`)
	}))
	server.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	defer server.Close()
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	key, err := x509.MarshalPKCS8PrivateKey(server.TLS.Certificates[0].PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certFile, certPEM, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{RouterURL: server.URL, Atespace: "team", Actor: "actor", CertFile: certFile, KeyFile: keyFile, CAFile: certFile}
	client, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := client.Exec(ctx, Request{Command: []string{"fake-agent"}}); err != nil {
		t.Fatal(err)
	}
	cfg.CAFile = ""
	client, err = New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Exec(ctx, Request{Command: []string{"fake-agent"}}); err == nil {
		t.Fatal("accepted an untrusted router certificate")
	}
}
