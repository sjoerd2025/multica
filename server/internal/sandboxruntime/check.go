package sandboxruntime

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/pkg/httptransport"
)

// Check verifies Multica workspace access and exec access to an existing actor.
// It runs only /bin/true. It does not register a runtime or claim a run.
func Check(ctx context.Context, cfg Config, executor Executor) error {
	if err := validateURL(cfg.MulticaURL); err != nil {
		return err
	}
	if cfg.MulticaToken == "" {
		return fmt.Errorf("Multica personal access token is required")
	}
	ws, err := uuid.Parse(cfg.WorkspaceID)
	if err != nil {
		return fmt.Errorf("workspace ID must be a UUID")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(cfg.MulticaURL, "/")+"/api/workspaces/"+url.PathEscape(ws.String()), nil)
	if err != nil {
		return fmt.Errorf("cannot build workspace request")
	}
	req.Header.Set("Authorization", "Bearer "+cfg.MulticaToken)
	req.Header.Set("X-Workspace-ID", ws.String())
	client := &http.Client{Transport: httptransport.CloneDefault(), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var workspace struct {
		ID string `json:"id"`
	}
	if err := readResponse(ctx, client, req, &workspace); err != nil {
		return fmt.Errorf("Multica workspace check: %w", err)
	}
	if workspace.ID != ws.String() {
		return fmt.Errorf("Multica returned an unexpected workspace identity")
	}
	result, err := executor.Exec(ctx, Request{Command: []string{"/bin/true"}, Timeout: "10s"})
	if err != nil {
		return fmt.Errorf("sandbox exec check: %w", err)
	}
	if result.ExitCode != 0 || result.Error != "" {
		return fmt.Errorf("sandbox exec check failed")
	}
	return nil
}
