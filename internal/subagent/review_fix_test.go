package subagent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ruanbarroso/barroso-harness/internal/config"
	"github.com/ruanbarroso/barroso-harness/internal/runtime"
	"github.com/ruanbarroso/barroso-harness/internal/tools"
)

// The second launch of a turn is rejected even though every call has its own
// ctx, and the next turn may launch again.
func TestOneLaunchPerTurnThroughSession(t *testing.T) {
	var n atomic.Int64
	var rejected atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "already launched this turn") {
			rejected.Store(true)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch n.Add(1) {
		case 1, 2:
			io.WriteString(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c`+string(rune('0'+n.Load()))+`","function":{"name":"probe","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
		default:
			io.WriteString(w, `data: {"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
		}
	}))
	defer srv.Close()
	cfg := config.Config{CurrentProvider: "f", Model: "m", Providers: map[string]*config.Provider{
		"f": {BaseURL: srv.URL, APIKey: "k", Protocol: config.ProtocoloChatCompletions}}}
	s := runtime.NewSession(cfg)
	g := Novo(Config{})
	var first []bool
	s.Injetar(toolProbe(func(ctx context.Context) string {
		ok := g.firstSpawnOfTurn("", ctx)
		first = append(first, ok)
		if !ok {
			return "already launched this turn"
		}
		return "launched " + time.Now().String()
	}))
	cwd := t.TempDir()
	if err := s.Send(context.Background(), nil, cwd, "go"); err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 || !first[0] || first[1] || !rejected.Load() {
		t.Fatalf("launches in one turn: %v", first)
	}
	n.Store(1)
	if err := s.Send(context.Background(), nil, cwd, "again"); err != nil {
		t.Fatal(err)
	}
	if len(first) != 3 || !first[2] {
		t.Fatalf("next turn could not launch: %v", first)
	}
}

func toolProbe(fn func(context.Context) string) tools.Spec {
	return tools.Spec{Name: "probe", Schema: map[string]any{"type": "object"},
		Exec: func(ctx context.Context, _ string, _ json.RawMessage) (string, error) { return fn(ctx), nil }}
}

func TestLongResultKeepsTheConclusion(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	long := "START " + strings.Repeat("é", 20<<10) + " CONCLUSION"
	out := truncate(long, TetoResultado, "t1")
	if !utf8.ValidString(out) || !strings.HasPrefix(out, "START ") || !strings.HasSuffix(out, "CONCLUSION") || len(out) > TetoResultado+600 {
		t.Fatalf("len %d", len(out))
	}
	_, rest, ok := strings.Cut(out, "full text in ")
	path, _, _ := strings.Cut(rest, " — ")
	if b, err := os.ReadFile(path); !ok || err != nil || string(b) != long {
		t.Fatalf("saved file %q: %v", path, err)
	}
}

func TestSinglePromptIsNotBlockedBySchema(t *testing.T) {
	if _, ok := spawnSpec(Novo(Config{}), "subagent").Schema["required"]; ok {
		t.Fatal("prompt alone must reach Exec")
	}
}
