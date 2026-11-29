package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	for _, body := range []string{`{"actor":"from-file"}`, `{"unknown":"secret"}`, `null`, `{} {}`, `{"actor":1}`} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadConfig(path, env)
		if body == `{"actor":"from-file"}` {
			if err != nil || cfg.Actor != "from-file" || cfg.Atespace != "team" {
				t.Fatalf("cfg=%+v err=%v", cfg, err)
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
	const ws = "11111111-1111-4111-8111-111111111111"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/workspaces/" + ws:
			fmt.Fprintf(w, `{"id":%q}`, ws)
		case "/process":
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
	if code, err := run(context.Background(), []string{"--check"}, env, &out, &out); code != 0 || err != nil {
		t.Fatalf("code=%d err=%v", code, err)
	}
}
