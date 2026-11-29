package sandboxruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

const testWorkspace = "11111111-1111-4111-8111-111111111111"

func TestCheckAPIAccess(t *testing.T) {
	for _, status := range []int{200, 401, 403} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			multica := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/api/workspaces/"+testWorkspace || r.Header.Get("Authorization") != "Bearer test-pat" || r.Header.Get("X-Workspace-ID") != testWorkspace {
					t.Error("unexpected workspace request")
				}
				w.WriteHeader(status)
				fmt.Fprintf(w, `{"id":%q}`, testWorkspace)
			}))
			defer multica.Close()
			var calls atomic.Int32
			sandbox := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var in Request
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.Command) != 1 || in.Command[0] != "/bin/true" || in.Timeout != "10s" {
					t.Error("check must execute only /bin/true with a bounded timeout")
				}
				fmt.Fprint(w, `{"stdout":"","stderr":"","exitCode":0}`)
			}))
			defer sandbox.Close()
			cfg := Config{RouterURL: sandbox.URL, Atespace: "team", Actor: "actor", MulticaURL: multica.URL, MulticaToken: "test-pat", WorkspaceID: testWorkspace}
			client, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			err = Check(context.Background(), cfg, client)
			if status == 200 {
				if err != nil || calls.Load() != 1 {
					t.Fatalf("calls=%d err=%v", calls.Load(), err)
				}
			} else if err == nil || calls.Load() != 0 {
				t.Fatalf("calls=%d err=%v", calls.Load(), err)
			}
		})
	}
}

func TestCheckRejectsBadResponses(t *testing.T) {
	for _, tc := range []struct{ workspace, sandbox string }{
		{`{"id":"other-workspace"}`, `{"stdout":"","stderr":"","exitCode":0}`},
		{`{"id":"` + testWorkspace + `"}`, `{"stdout":"","stderr":"","exitCode":1}`},
		{`{"id":"` + testWorkspace + `"}`, `{"stdout":"","stderr":"","exitCode":0,"error":"secret"}`},
	} {
		multica := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, tc.workspace) }))
		sandbox := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, tc.sandbox) }))
		cfg := Config{MulticaURL: multica.URL, MulticaToken: "test-pat", WorkspaceID: testWorkspace, RouterURL: sandbox.URL, Atespace: "team", Actor: "actor"}
		client, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		err = Check(context.Background(), cfg, client)
		multica.Close()
		sandbox.Close()
		if err == nil {
			t.Fatal("check accepted invalid access response")
		}
	}
}
