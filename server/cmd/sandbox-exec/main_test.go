package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	env := func(key string) string {
		if key == "SUBSTRATE_ACTOR" {
			return "from-env"
		}
		if key == "SUBSTRATE_ATESPACE" {
			return "team"
		}
		return ""
	}
	path := filepath.Join(t.TempDir(), "config.json")
	for _, body := range []string{`{"actor":"from-file"}`, `{"actor":""}`, `{"unknown":"secret"}`, `null`, `{} {}`, `{"actor":1}`} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadConfig(path, env)
		if body == `{"actor":"from-file"}` {
			if err != nil || cfg.Actor != "from-file" || cfg.Atespace != "team" {
				t.Fatalf("cfg=%+v err=%v", cfg, err)
			}
		} else if body == `{"actor":""}` {
			if err != nil || cfg.Actor != "" || cfg.Atespace != "team" {
				t.Fatal("empty string did not clear the environment actor while retaining omitted fields")
			}
		} else if err == nil {
			t.Fatalf("accepted %s", body)
		}
	}
	cfg, err := loadConfig("", env)
	if err != nil || cfg.Actor != "from-env" {
		t.Fatal("environment configuration not loaded")
	}
}

func TestRunExecExitCode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"stdout":"answer","stderr":"failure","exitCode":9}`)
	}))
	defer server.Close()
	env := func(key string) string {
		switch key {
		case "SUBSTRATE_ROUTER_URL":
			return server.URL
		case "SUBSTRATE_ATESPACE":
			return "team"
		case "SUBSTRATE_ACTOR":
			return "actor"
		}
		return ""
	}
	var stdout, stderr bytes.Buffer
	code, err := run(context.Background(), []string{"--", "fake-agent", "--prompt", "hello"}, env, &stdout, &stderr)
	if err != nil || code != 9 || stdout.String() != "answer" || stderr.String() != "failure" {
		t.Fatalf("code=%d err=%v stdout=%q stderr=%q", code, err, &stdout, &stderr)
	}
	for _, args := range [][]string{{}, {"--check", "fake"}, {"--timeout=-1s", "--", "fake"}} {
		if code, err := run(context.Background(), args, env, &stdout, &stderr); code == 0 || err == nil {
			t.Fatalf("accepted arguments %v", args)
		}
	}
}

func TestRunCheck(t *testing.T) {
	testRunCheck(t, false)
}

func TestRunCheckConfirmationFailure(t *testing.T) {
	testRunCheck(t, true)
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func testRunCheck(t *testing.T, failOutput bool) {
	t.Helper()
	const ws = "11111111-1111-4111-8111-111111111111"
	var workspaceCalls, sandboxCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/workspaces/" + ws:
			workspaceCalls.Add(1)
			fmt.Fprintf(w, `{"id":%q}`, ws)
		case "/process":
			sandboxCalls.Add(1)
			fmt.Fprint(w, `{"stdout":"","stderr":"","exitCode":0}`)
		default:
			t.Error("check tried to register or claim")
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	env := func(key string) string {
		switch key {
		case "SUBSTRATE_ROUTER_URL", "MULTICA_SERVER_URL":
			return server.URL
		case "SUBSTRATE_ATESPACE":
			return "team"
		case "SUBSTRATE_ACTOR":
			return "actor"
		case "MULTICA_WORKSPACE_ID":
			return ws
		case "MULTICA_TOKEN":
			return "test-pat"
		}
		return ""
	}
	var out bytes.Buffer
	var stdout io.Writer = &out
	writeErr := errors.New("output unavailable")
	if failOutput {
		stdout = failingWriter{writeErr}
	}
	code, err := run(context.Background(), []string{"--check"}, env, stdout, &out)
	if failOutput {
		if code == 0 || !errors.Is(err, writeErr) {
			t.Fatalf("code=%d err=%v; want output failure", code, err)
		}
	} else if code != 0 || err != nil {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if workspaceCalls.Load() != 1 || sandboxCalls.Load() != 1 {
		t.Fatalf("workspace calls=%d sandbox calls=%d; want both access checks", workspaceCalls.Load(), sandboxCalls.Load())
	}
}

func TestLoadConfigRejectsNullFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for _, field := range []string{"router_url", "router_token", "atespace", "actor", "ca_file", "cert_file", "key_file", "multica_url", "multica_token", "workspace_id"} {
		t.Run(field, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(fmt.Sprintf(`{%q: null}`, field)), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := loadConfig(path, func(string) string { return "environment-value" }); err == nil {
				t.Fatal("accepted null field over an environment value")
			}
		})
	}
}

func TestRunExecSandboxError(t *testing.T) {
	for _, exitCode := range []int{0, 9} {
		t.Run(fmt.Sprint(exitCode), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"stdout":"","stderr":"","exitCode":%d,"error":"upstream-secret"}`, exitCode)
			}))
			defer server.Close()
			env := func(key string) string {
				if key == "SUBSTRATE_ROUTER_URL" {
					return server.URL
				}
				if key == "SUBSTRATE_ATESPACE" || key == "SUBSTRATE_ACTOR" {
					return "test"
				}
				return ""
			}
			code, err := run(context.Background(), []string{"--", "fake-agent"}, env, io.Discard, io.Discard)
			wantCode := exitCode
			if wantCode == 0 {
				wantCode = 1
			}
			if code != wantCode || err == nil || strings.Contains(err.Error(), "upstream-secret") {
				t.Fatalf("code=%d err=%v; want sanitized error with exit code %d", code, err, wantCode)
			}
		})
	}
}
