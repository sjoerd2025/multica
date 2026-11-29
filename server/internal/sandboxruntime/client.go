// Package sandboxruntime implements the HTTP exec contract of Agent Substrate's
// Sandbox demo. Actor lifecycle operations belong to Substrate's gRPC API.
package sandboxruntime

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/pkg/httptransport"
)

const Provider = "substrate_sandbox"
const responseLimit = 8 << 20

// Executor is the provider seam for code that dispatches commands to a sandbox.
// It deliberately does not imply support for provisioning or metering.
type Executor interface {
	Exec(context.Context, Request) (Result, error)
}

type Request struct {
	Command []string          `json:"command"`
	EnvVars map[string]string `json:"envvars,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
	Timeout string            `json:"timeout,omitempty"`
}

type Result struct {
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	ExitCode int    `json:"exitCode"`
	Error    string `json:"error,omitempty"`
}

type Config struct {
	RouterURL    string `json:"router_url"`
	RouterToken  string `json:"router_token,omitempty"`
	Atespace     string `json:"atespace"`
	Actor        string `json:"actor"`
	CAFile       string `json:"ca_file,omitempty"`
	CertFile     string `json:"cert_file,omitempty"`
	KeyFile      string `json:"key_file,omitempty"`
	MulticaURL   string `json:"multica_url"`
	MulticaToken string `json:"multica_token"`
	WorkspaceID  string `json:"workspace_id"`
}

type Client struct {
	base, target, token string
	http                *http.Client
}

var resourceName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

func validateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("invalid API base URL")
	}
	if u.Scheme == "http" && u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" && u.Hostname() != "::1" {
		return fmt.Errorf("API base URL must use HTTPS except on loopback")
	}
	return nil
}

func New(cfg Config) (*Client, error) {
	if err := validateURL(cfg.RouterURL); err != nil {
		return nil, err
	}
	if !resourceName.MatchString(cfg.Atespace) || !resourceName.MatchString(cfg.Actor) {
		return nil, fmt.Errorf("atespace and actor must be DNS labels")
	}
	if (cfg.CertFile == "") != (cfg.KeyFile == "") {
		return nil, fmt.Errorf("client certificate and key must be supplied together")
	}
	transport, ok := httptransport.CloneDefault().(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("router client requires an HTTP transport")
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("cannot read router CA file")
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("router CA file contains no certificates")
		}
		tlsConfig.RootCAs = pool
	}
	if cfg.CertFile != "" {
		cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("cannot load router client certificate and key")
		}
		tlsConfig.Certificates = []tls.Certificate{cert}
	}
	transport.TLSClientConfig = tlsConfig
	return &Client{
		base: strings.TrimRight(cfg.RouterURL, "/"), target: cfg.Atespace + "/" + cfg.Actor, token: cfg.RouterToken,
		http: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

// Exec buffers the demo's single JSON response. The caller must set a deadline.
// A transport failure is ambiguous: never automatically retry an exec request.
func (c *Client) Exec(ctx context.Context, in Request) (Result, error) {
	if len(in.Command) == 0 || strings.TrimSpace(in.Command[0]) == "" {
		return Result{}, fmt.Errorf("command is required")
	}
	if _, ok := ctx.Deadline(); !ok {
		return Result{}, fmt.Errorf("exec context must have a deadline")
	}
	if in.Timeout != "" {
		d, err := time.ParseDuration(in.Timeout)
		if err != nil || d <= 0 {
			return Result{}, fmt.Errorf("timeout must be a positive Go duration")
		}
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return Result{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/process", bytes.NewReader(raw))
	if err != nil {
		return Result{}, fmt.Errorf("cannot build exec request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("ate-target-actor", c.target)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	var out struct {
		Stdout   *string `json:"stdout"`
		Stderr   *string `json:"stderr"`
		ExitCode *int    `json:"exitCode"`
		Error    string  `json:"error"`
	}
	if err := readResponse(ctx, c.http, req, &out); err != nil {
		return Result{}, err
	}
	if out.Stdout == nil || out.Stderr == nil || out.ExitCode == nil {
		return Result{}, fmt.Errorf("exec response is missing stdout, stderr, or exitCode")
	}
	return Result{Stdout: *out.Stdout, Stderr: *out.Stderr, ExitCode: *out.ExitCode, Error: out.Error}, nil
}

// readResponse excludes remote bodies and transport errors from diagnostics;
// either can contain credentials or command content.
func readResponse(ctx context.Context, client *http.Client, req *http.Request, out any) error {
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("API transport failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("API returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, responseLimit+1))
	if err != nil {
		return fmt.Errorf("cannot read API response")
	}
	if len(raw) > responseLimit {
		return fmt.Errorf("API response exceeds 8 MiB")
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("invalid API JSON response")
	}
	return nil
}
