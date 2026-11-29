// sandbox-exec calls the documented Substrate Sandbox demo on an existing actor.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/multica-ai/multica/server/internal/sandboxruntime"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	code, err := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) (int, error) {
	flags := flag.NewFlagSet("sandbox-exec", flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("config", "", "JSON file; supplied fields override environment variables")
	check := flags.Bool("check", false, "Check workspace access and run /bin/true in an existing actor")
	timeout := flags.Duration("timeout", 10*time.Minute, "Exec deadline")
	cwd := flags.String("cwd", "", "Working directory inside the actor")
	if err := flags.Parse(args); err != nil {
		return 1, err
	}
	if *timeout <= 0 {
		return 1, fmt.Errorf("timeout must be positive")
	}
	if *check && flags.NArg() != 0 {
		return 1, fmt.Errorf("check mode does not accept a command")
	}
	if !*check && flags.NArg() == 0 {
		return 1, fmt.Errorf("supply a command after --, or use --check")
	}
	cfg, err := loadConfig(*path, getenv)
	if err != nil {
		return 1, err
	}
	client, err := sandboxruntime.New(cfg)
	if err != nil {
		return 1, err
	}
	if *check {
		if err := sandboxruntime.Check(ctx, cfg, client); err != nil {
			return 1, err
		}
		if _, err := fmt.Fprintln(stdout, "Workspace and sandbox exec access verified; no runtime registered."); err != nil {
			return 1, err
		}
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	result, err := client.Exec(ctx, sandboxruntime.Request{Command: flags.Args(), Cwd: *cwd, Timeout: timeout.String()})
	if err != nil {
		return 1, err
	}
	if _, err := io.WriteString(stdout, result.Stdout); err != nil {
		return 1, err
	}
	if _, err := io.WriteString(stderr, result.Stderr); err != nil {
		return 1, err
	}
	if result.ExitCode < 0 || result.ExitCode > 255 {
		return 1, fmt.Errorf("sandbox command failed")
	}
	if result.Error != "" {
		code := result.ExitCode
		if code == 0 {
			code = 1
		}
		return code, fmt.Errorf("sandbox reported an execution error")
	}
	return result.ExitCode, nil
}

func loadConfig(path string, getenv func(string) string) (sandboxruntime.Config, error) {
	cfg := sandboxruntime.Config{
		RouterURL: getenv("SUBSTRATE_ROUTER_URL"), RouterToken: getenv("SUBSTRATE_ROUTER_TOKEN"),
		Atespace: getenv("SUBSTRATE_ATESPACE"), Actor: getenv("SUBSTRATE_ACTOR"),
		CAFile: getenv("SUBSTRATE_CA_FILE"), CertFile: getenv("SUBSTRATE_CERT_FILE"), KeyFile: getenv("SUBSTRATE_KEY_FILE"),
		MulticaURL: getenv("MULTICA_SERVER_URL"), MulticaToken: getenv("MULTICA_TOKEN"), WorkspaceID: getenv("MULTICA_WORKSPACE_ID"),
	}
	if path == "" {
		return cfg, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return cfg, fmt.Errorf("cannot open configuration file")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return cfg, fmt.Errorf("cannot read configuration or file exceeds 1 MiB")
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return cfg, fmt.Errorf("configuration must be a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("invalid configuration JSON or unknown field")
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return cfg, fmt.Errorf("configuration must contain one JSON object")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return cfg, fmt.Errorf("invalid configuration JSON")
	}
	for _, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return cfg, fmt.Errorf("configuration fields must be strings, not null")
		}
	}
	return cfg, nil
}
