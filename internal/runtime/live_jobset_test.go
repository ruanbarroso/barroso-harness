package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/ruanbarroso/barroso-harness/internal/tools"
)

// shellBgProvider answers the first request with one background shell call
// and the next ones with plain text.
func shellBgProvider(args string) *httptest.Server {
	var mu sync.Mutex
	n := 0
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = r.Body.Read(make([]byte, 1))
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		emit := func(p any) { b, _ := json.Marshal(p); _, _ = w.Write([]byte("data: " + string(b) + "\n\n")) }
		if first {
			calls := []map[string]any{{"index": 0, "id": "c0", "type": "function",
				"function": map[string]any{"name": "shell", "arguments": args}}}
			emit(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"tool_calls": calls}}}})
		} else {
			emit(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"content": "done"}}}})
		}
		emit(map[string]any{"choices": []map[string]any{{"delta": map[string]any{}, "finish_reason": "stop"}}})
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
}

// A background shell job started under a live renderer (the ACP path) must
// reach the session's JobSet: that is how the agent is told the job ended.
func TestLiveRendererKeepsJobSetForBackgroundShell(t *testing.T) {
	srv := shellBgProvider(`{"command":"echo fim","background":true}`)
	defer srv.Close()
	s := NewSession(chatTestConfig(srv.URL, "fake", "k"))
	js := tools.NewJobSet()
	s.DefinirJobs(js)
	if err := s.Send(context.Background(), &liveRenderer{}, t.TempDir(), "go"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(js.Terminadas()) > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("background shell job finished but the session's JobSet never heard of it (JobSet dropped from ctx under a live renderer)")
}
