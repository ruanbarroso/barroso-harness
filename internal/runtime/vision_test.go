package runtime

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ruanbarroso/barroso-harness/internal/dealer"
)

// The vision call is its own request: the image and the prompt, no history,
// no tools; the answer text comes back, and a provider failure is an error
// value (a tool error for the model), never something that ends the turn.
func TestVisionFuncIsolatedRequest(t *testing.T) {
	var body string
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		if status != 200 {
			http.Error(w, `{"error":{"message":"image too large"}}`, status)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"a cat\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	img := filepath.Join(t.TempDir(), "a.png")
	os.WriteFile(img, []byte("\x89PNG\r\n\x1a\n"), 0o644)
	s := &Session{dealer: dealer.Novo(dealer.Config{BaseURL: srv.URL, Model: "m", Protocol: "chat"})}
	f := s.visionFunc()

	got, err := f(context.Background(), img, "image/png", "what is it?")
	if err != nil || got != "a cat" {
		t.Fatalf("got %q, %v", got, err)
	}
	var req struct {
		Messages []map[string]any `json:"messages"`
		Tools    []any            `json:"tools"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatal(err)
	}
	users := 0
	for _, m := range req.Messages {
		if m["role"] == "user" {
			users++
		}
		if m["role"] == "tool" || m["role"] == "assistant" {
			t.Fatalf("history leaked into the vision call: %s", body)
		}
	}
	// The dealer adds its own placeholder tools (read/shell decoys); the
	// conversation's tool catalog must not be among them.
	if users != 1 || strings.Contains(body, `"name":"grep"`) || !strings.Contains(body, "what is it?") || !strings.Contains(body, "data:image/png;base64,") {
		t.Fatalf("request not isolated: %s", body)
	}

	status = 400
	if _, err := f(context.Background(), img, "image/png", "x"); err == nil || !strings.Contains(err.Error(), "image too large") {
		t.Fatalf("want the provider error, got %v", err)
	}
}
