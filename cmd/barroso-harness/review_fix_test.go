package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func fakeHomeConfig(t *testing.T, url string) string {
	dir := t.TempDir()
	cfg := `{"current_provider":"f","providers":{"f":{"base_url":"` + url + `","api_key":"k","protocol":"chat_completions"}},"model":"m","search_providers":["off"]}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BARROSO_HARNESS_HOME", dir)
	t.Setenv("BARROSO_BASE_URL", "")
	t.Setenv("BARROSO_AUTH_TOKEN", "")
	return dir
}

// -p has nobody to wake the session: it waits for background jobs and turns
// their end into another turn, instead of killing them on the way out.
func TestPrintModeWaitsForBackgroundJobs(t *testing.T) {
	var n atomic.Int64
	var woken, asked atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if bytes.Contains(b, []byte("Background jobs finished")) && bytes.Contains(b, []byte("JOB-DONE-42")) {
			woken.Store(true)
		}
		if bytes.Contains(b, []byte("still running")) {
			asked.Store(true)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if n.Add(1) == 1 {
			io.WriteString(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"shell","arguments":"{\"command\":\"sleep 1; echo JOB-DONE-$((40+2))\",\"background\":true}"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
			return
		}
		io.WriteString(w, `data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	fakeHomeConfig(t, srv.URL)
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("needs bash")
	}
	var out bytes.Buffer
	var id string
	if err := Executar(&out, "go", &id); err != nil {
		t.Fatal(err)
	}
	if !woken.Load() || !asked.Load() {
		t.Fatalf("woken=%v asked=%v out=%q", woken.Load(), asked.Load(), strings.TrimSpace(out.String()))
	}
}

func TestExtraWordsAfterThePromptAreRefused(t *testing.T) {
	for _, c := range []struct {
		prompt string
		args   int
		bad    bool
	}{{"hello", 1, true}, {"", 1, true}, {"hello", 0, false}, {"", 0, false}} {
		if strayArgs(c.args) != c.bad {
			t.Errorf("%+v", c)
		}
	}
}
