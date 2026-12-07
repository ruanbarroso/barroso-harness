package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// noticeRenderer makes a "sub-agent" finish while the first tool runs, the way
// a child ends while the parent is busy with its own work.
type noticeRenderer struct {
	RendererPuro
	finish    func()
	once      sync.Once
	delivered []string
}

func (r *noticeRenderer) Pensando()            {}
func (r *noticeRenderer) Contexto(int)         {}
func (r *noticeRenderer) Entregue(text string) { r.delivered = append(r.delivered, text) }
func (r *noticeRenderer) ToolInicio(string, string) {
	r.once.Do(r.finish)
}

const finishedNotice = "[subagents] Sub-agents finished:\n\n## t2 completed (7m)\nPREMISSAS SUSTENTADAS\n"

// A result that appears while a tool runs reaches the model on the next request
// of the SAME turn, exactly once, and the host is told it was delivered.
func TestNoticeSourceDeliveredMidTurn(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		toolDone := false
		var users []string
		for _, m := range req.Messages {
			if m.Role == "tool" {
				toolDone = true
			}
			if m.Role == "user" {
				b, _ := json.Marshal(m.Content)
				users = append(users, string(b))
			}
		}
		mu.Lock()
		requests = append(requests, strings.Join(users, "|"))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		emit := func(p any) {
			b, _ := json.Marshal(p)
			_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
		}
		if !toolDone {
			emit(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"tool_calls": []map[string]any{{
				"index": 0, "id": "c1", "type": "function",
				"function": map[string]any{"name": "shell", "arguments": `{"command":"echo hi"}`},
			}}}}}})
		} else {
			emit(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"content": "done"}}}})
		}
		emit(map[string]any{"choices": []map[string]any{{"delta": map[string]any{}, "finish_reason": "stop"}}})
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	s := NewSession(fakeConfig(t, srv.URL))
	var mu2 sync.Mutex
	finished, fetched := false, 0
	s.SetNoticeSource(func() (string, bool) {
		mu2.Lock()
		defer mu2.Unlock()
		if !finished {
			return "", false
		}
		fetched++
		if fetched > 1 {
			return "", false
		}
		return finishedNotice, true
	})
	r := &noticeRenderer{RendererPuro: RendererPuro{out: &strings.Builder{}}, finish: func() {
		mu2.Lock()
		finished = true
		mu2.Unlock()
	}}
	if err := s.Send(context.Background(), r, t.TempDir(), "run the test"); err != nil {
		t.Fatalf("turn: %v", err)
	}
	if len(requests) != 2 {
		t.Fatalf("requests = %d", len(requests))
	}
	if strings.Contains(requests[0], "PREMISSAS") {
		t.Fatal("the notice must not appear before the sub-agent finished")
	}
	if !strings.Contains(requests[1], "PREMISSAS SUSTENTADAS") {
		t.Fatalf("second request did not carry the result: %s", requests[1])
	}
	if len(r.delivered) != 1 || !strings.HasPrefix(r.delivered[0], "[subagents]") {
		t.Fatalf("delivered = %v", r.delivered)
	}
}

// With no source (REPL, -p) or nothing new, the turn is untouched.
func TestNoticeSourceNothingNew(t *testing.T) {
	srv := fakeProvider()
	defer srv.Close()
	s := NewSession(fakeConfig(t, srv.URL))
	s.SetNoticeSource(func() (string, bool) { return "", false })
	if err := s.Send(context.Background(), nil, t.TempDir(), "hi"); err != nil {
		t.Fatal(err)
	}
	for _, m := range s.History() {
		if m.Role == "user" && strings.Contains(m.Conteudo, "[subagents]") {
			t.Fatalf("unexpected notice in history: %q", m.Conteudo)
		}
	}
}
