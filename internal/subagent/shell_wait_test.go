package subagent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ruanbarroso/barroso-harness/internal/config"
	"github.com/ruanbarroso/barroso-harness/internal/tools"
)

// A sub-agent is never woken: the shell tool must tell it so instead of
// promising a notice, and it must not reach the parent's jobs.
func TestSubagentShellSaysItCannotWake(t *testing.T) {
	t.Cleanup(tools.KillJobs)
	parent := tools.NewJobSet()
	parent.AoTerminar(func() {})
	out, err := tools.SpecsBuiltins()[0].Exec(tools.WithJobSet(context.Background(), parent), t.TempDir(),
		json.RawMessage(`{"command":"echo parent-job","background":true}`))
	if err != nil {
		t.Fatal(err)
	}
	parentJob := strings.Fields(out[strings.Index(out, "job-"):])[0]

	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		n := len(bodies)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		emit := func(p any) {
			j, _ := json.Marshal(p)
			_, _ = w.Write([]byte("data: " + string(j) + "\n\n"))
		}
		call := func(id, name, args string) map[string]any {
			return map[string]any{"index": 0, "id": id, "type": "function", "function": map[string]any{"name": name, "arguments": args}}
		}
		delta := map[string]any{"content": "done"}
		switch n {
		case 1:
			delta = map[string]any{"tool_calls": []any{call("c1", "shell", `{"command":"echo child","background":true}`)}}
		case 2:
			delta = map[string]any{"tool_calls": []any{call("c2", "shell_output", `{"jobID":"`+parentJob+`"}`)}}
		}
		emit(map[string]any{"choices": []any{map[string]any{"delta": delta}}})
		emit(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": "stop"}}})
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	g := Novo(Config{})
	g.ConfigPai(config.Config{CurrentProvider: "test", Model: "fake", Janela: 100_000,
		Providers: map[string]*config.Provider{"test": {BaseURL: srv.URL, APIKey: "k", Protocol: config.ProtocoloChatCompletions}}})
	g.DefinirCwd(t.TempDir())
	id, err := g.Spawn(context.Background(), "wait for something")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		if cp, _ := g.snapshot(id); !cp.TerminadaEm.IsZero() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("sub-agent did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 3 {
		t.Fatalf("requests = %d", len(bodies))
	}
	if !strings.Contains(bodies[0], "cannot wake you later") || strings.Contains(bodies[0], "You CAN wait") {
		t.Error("child system prompt must say it cannot wake")
	}
	if !strings.Contains(bodies[1], "THIS RUN CANNOT WAKE YOU") || strings.Contains(bodies[1], "You will be woken by") {
		t.Errorf("child job status:\n%s", bodies[1])
	}
	if !strings.Contains(bodies[2], `unknown job \"`+parentJob) {
		t.Errorf("child reached the parent's job:\n%s", bodies[2])
	}
}

// The delegation texts say what a sub-agent cannot do and when a failed one
// can be relaunched.
func TestDelegationTexts(t *testing.T) {
	g := Novo(Config{})
	d := spawnSpec(g, "subagent").Description
	for _, w := range []string{"shell, file, search and web tools", "does NOT have your MCP server tools", "cannot wait or be woken",
		"never give it a waiting, watching or scheduled task", "usually a new turn"} {
		if !strings.Contains(d, w) {
			t.Errorf("description lacks %q", w)
		}
	}
	if strings.Contains(d, "in a new turn.") || strings.Contains(d, "terminal") {
		t.Errorf("stale wording: %s", d)
	}
	n := AvisoTerminadas([]Tarefa{{ID: "t1", Estado: Failed, Erro: "boom"}}, 0)
	if !strings.Contains(n, "relaunch it in a LATER turn, or go on without it") {
		t.Error(n)
	}
}
