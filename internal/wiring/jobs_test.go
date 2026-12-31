package wiring

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ruanbarroso/barroso-harness/internal/config"
	"github.com/ruanbarroso/barroso-harness/internal/runtime"
	"github.com/ruanbarroso/barroso-harness/internal/store"
	"github.com/ruanbarroso/barroso-harness/internal/tools"
)

// A wired persistent session logs its background jobs, so a resume in another
// process can report the ones that never ended.
func TestWiredSessionLogsBackgroundJobs(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		delta := map[string]any{"content": "done"}
		if n.Add(1) == 1 {
			delta = map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "c1", "type": "function",
				"function": map[string]any{"name": "shell", "arguments": `{"command":"echo fim","background":true}`}}}}
		}
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": delta, "finish_reason": "stop"}}})
		_, _ = w.Write([]byte("data: " + string(b) + "\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	st, err := store.Open(filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Fechar()
	cfg := config.Config{CurrentProvider: "test", Model: "fake", Janela: 100_000,
		Providers: map[string]*config.Provider{"test": {BaseURL: srv.URL, APIKey: "k", Protocol: config.ProtocoloChatCompletions}}}
	sess := runtime.NewSessionWithStore(cfg, st, "bh-20261231000000-0009")
	set, _ := Montar(context.Background(), cfg, sess, t.TempDir())
	defer func() { _ = set.Fechar(); tools.KillJobs() }()
	woke := make(chan struct{}, 1)
	set.Jobs().AoTerminar(func() { woke <- struct{}{} })
	if err := sess.Send(context.Background(), runtime.RendererDe(&strings.Builder{}), t.TempDir(), "go"); err != nil {
		t.Fatal(err)
	}
	if len(sess.EventosDeTipo(tools.JobStartedEvent)) != 1 {
		t.Fatal("start not logged")
	}
	select {
	case <-woke:
	case <-time.After(20 * time.Second):
		t.Fatal("no notice")
	}
	if len(sess.EventosDeTipo(tools.JobEndedEvent)) != 0 {
		t.Fatal("end logged before the model was told")
	}
	set.Jobs().Terminadas()
	if len(sess.EventosDeTipo(tools.JobEndedEvent)) != 1 {
		t.Fatal("end not logged")
	}
}
