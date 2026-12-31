package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ruanbarroso/barroso-harness/internal/config"
)

// -p exits after its turn: neither the prompt nor the shell tool may promise a
// wake-up.
func TestPrintModeDoesNotPromiseToWake(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		first := len(bodies) == 1
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		delta := `{"content":"done"}`
		if first {
			delta = `{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"shell","arguments":"{\"command\":\"echo x\",\"background\":true}"}}]}`
		}
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":` + delta + `,"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg := config.Config{Home: home, CurrentProvider: "test", Model: "fake", Janela: 100_000,
		Providers: map[string]*config.Provider{"test": {BaseURL: srv.URL, APIKey: "k", Protocol: config.ProtocoloChatCompletions}}}
	var out bytes.Buffer
	if err := runWithWiring(&out, cfg, t.TempDir(), "wake me later", nil, ""); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("requests = %d", len(bodies))
	}
	if !strings.Contains(bodies[0], "cannot wake you later") || strings.Contains(bodies[0], "You CAN wait") {
		t.Error("system prompt promises a wake-up")
	}
	if !strings.Contains(bodies[1], "THIS RUN CANNOT WAKE YOU") || strings.Contains(bodies[1], "You will be woken by") {
		t.Errorf("shell status:\n%s", bodies[1])
	}
}
