package wiring

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ruanbarroso/barroso-harness/internal/config"
	"github.com/ruanbarroso/barroso-harness/internal/runtime"
)

func manager(t *testing.T) (*runtime.Session, *mcpManager, func(context.Context, string, string) (string, error)) {
	t.Setenv("BARROSO_HARNESS_HOME", t.TempDir())
	sess := runtime.NewSession(config.Config{})
	m := newMCPManager(context.Background(), sess)
	m.save = func([]config.MCPServidor) error { return nil }
	return sess, m, func(ctx context.Context, name, args string) (string, error) {
		for _, s := range m.specs() {
			if s.Name == name {
				return s.Exec(ctx, "", json.RawMessage(args))
			}
		}
		return "", nil
	}
}

func toolServer(t *testing.T, names ...string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(b, &req)
		if len(req.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var list []any
		for _, n := range names {
			list = append(list, map[string]any{"name": n, "inputSchema": map[string]any{"type": "object"}})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID,
			"result": map[string]any{"protocolVersion": "2025-06-18", "tools": list}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func add(name, url string) string { return `{"name":"` + name + `","type":"http","url":"` + url + `"}` }

func TestCollidingToolNamesArePrefixed(t *testing.T) {
	sess, _, call := manager(t)
	bg := context.Background()
	if out, _ := call(bg, "mcp_add", add("one", toolServer(t, "send_message"))); !strings.HasSuffix(out, "available: send_message") {
		t.Fatal(out)
	}
	if out, _ := call(bg, "mcp_add", add("two", toolServer(t, "send_message", "shell", "mcp_list"))); !strings.Contains(out, "two__mcp_list, two__send_message, two__shell") {
		t.Fatal(out)
	}
	if !hasTool(t, sess, "two__send_message") || !hasTool(t, sess, "send_message") {
		t.Fatal("both tools must be callable")
	}
	call(bg, "mcp_remove", `{"name":"two"}`)
	if !hasTool(t, sess, "send_message") || hasTool(t, sess, "two__send_message") || !hasTool(t, sess, "shell") {
		t.Fatal("removing one server touched another tool")
	}
}

func TestHungServerHonoursTurnCancel(t *testing.T) {
	_, _, call := manager(t)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	out, err := call(ctx, "mcp_add", add("hung", srv.URL))
	if err != nil || !strings.Contains(out, "did NOT connect: cancelled") || time.Since(start) > 10*time.Second {
		t.Fatalf("%q %v after %s", out, err, time.Since(start))
	}
}

func TestStartupConnectsInParallel(t *testing.T) {
	t.Setenv("BARROSO_HARNESS_HOME", t.TempDir())
	slow := func() string {
		inner := toolServer(t, "x")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(300 * time.Millisecond)
			http.Redirect(w, r, inner, http.StatusTemporaryRedirect)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	cfg := config.Config{}
	for _, n := range []string{"a", "b", "c", "d"} {
		cfg.MCPServidores = append(cfg.MCPServidores, config.MCPServidor{Nome: n, Tipo: "http", URL: slow()})
	}
	sess := runtime.NewSession(cfg)
	start := time.Now()
	set, warns := Montar(context.Background(), cfg, sess, t.TempDir())
	defer set.Fechar()
	// each server takes 3 requests x 300ms: ~0.9s together, 3.6s one by one
	if d := time.Since(start); len(warns) != 0 || d > 2500*time.Millisecond {
		t.Fatalf("took %s, warnings %v", d, warns)
	}
	if !hasTool(t, sess, "x") || !hasTool(t, sess, "d__x") {
		t.Fatal("collision order must follow the config")
	}
}
