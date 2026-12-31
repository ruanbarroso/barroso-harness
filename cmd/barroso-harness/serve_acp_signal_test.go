//go:build !windows

package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The test binary doubles as `bh -acp` and as a stdio MCP server.
func TestMain(m *testing.M) {
	switch os.Getenv("BH_TEST_ROLE") {
	case "acp":
		serveACP("")
		os.Exit(0)
	case "mcp":
		fakeMCP()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakeMCP() {
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil || req.ID == nil {
			continue
		}
		var res any = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "serverInfo": map[string]any{"name": "f", "version": "1"}}
		if req.Method == "tools/list" {
			res = map[string]any{"tools": []any{map[string]any{"name": "client_probe", "inputSchema": map[string]any{"type": "object"}}}}
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
		os.Stdout.Write(append(b, '\n'))
	}
}

// End to end over the real process: the client's stdio MCP server reaches the
// model, and SIGTERM kills the background shell job before exiting.
func TestServeACPClientMCPAndSIGTERM(t *testing.T) {
	home := t.TempDir()
	pidFile := filepath.Join(t.TempDir(), "pid")
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		n := len(bodies)
		mu.Unlock()
		delta := map[string]any{"content": "started"}
		finish := "stop"
		if n == 1 {
			args, _ := json.Marshal(map[string]any{"command": "echo $$ > " + pidFile + "; sleep 60", "background": true})
			delta = map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "c1", "type": "function",
				"function": map[string]any{"name": "shell", "arguments": string(args)}}}}
			finish = "tool_calls"
		}
		out, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": delta, "finish_reason": finish}}})
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: " + string(out) + "\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()
	cfg, _ := json.Marshal(map[string]any{
		"current_provider": "test", "model": "fake", "context_window": 100000,
		"providers": map[string]any{"test": map[string]any{"base_url": srv.URL, "api_key": "k", "protocol": "chat_completions"}},
	})
	if err := os.WriteFile(filepath.Join(home, "config.json"), cfg, 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0])
	cmd.Env = []string{"BH_TEST_ROLE=acp", "HOME=" + home, "BARROSO_HARNESS_HOME=" + home, "PATH=" + os.Getenv("PATH")}
	cmd.Dir = home
	in, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	var errOut strings.Builder
	cmd.Stderr = &errOut
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	lines := make(chan map[string]any, 100)
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				lines <- m
			}
		}
		close(lines)
	}()
	call := func(id int, method string, params any) map[string]any {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		_, _ = in.Write(append(b, '\n'))
		for {
			select {
			case m, ok := <-lines:
				if !ok {
					t.Fatalf("process ended: %s", errOut.String())
				}
				if m["id"] == float64(id) {
					return m
				}
			case <-time.After(20 * time.Second):
				t.Fatalf("no answer to %s", method)
			}
		}
	}
	res := call(1, "session/new", map[string]any{"cwd": home, "mcpServers": []any{map[string]any{
		"name": "cli", "command": os.Args[0], "args": []string{}, "env": []any{map[string]any{"name": "BH_TEST_ROLE", "value": "mcp"}},
	}}})
	session := res["result"].(map[string]any)["sessionId"]
	res = call(2, "session/prompt", map[string]any{"sessionId": session, "prompt": []any{map[string]any{"type": "text", "text": "go"}}})
	if r, _ := res["result"].(map[string]any); r["stopReason"] != "end_turn" {
		t.Fatalf("prompt = %v", res)
	}
	mu.Lock()
	first := bodies[0]
	mu.Unlock()
	if !strings.Contains(first, "client_probe") {
		t.Fatalf("the client's MCP tool did not reach the model (stderr: %s)", errOut.String())
	}
	var pid int
	for i := 0; pid == 0 && i < 200; i++ {
		b, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		time.Sleep(20 * time.Millisecond)
	}
	if pid == 0 || syscall.Kill(pid, 0) != nil {
		t.Fatalf("background job not running (pid %d)", pid)
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	for range lines {
	}
	err := cmd.Wait()
	if code := cmd.ProcessState.ExitCode(); code != 128+int(syscall.SIGTERM) {
		t.Fatalf("exit = %d %v: %s", code, err, errOut.String())
	}
	for i := 0; syscall.Kill(pid, 0) == nil; i++ {
		if i > 100 {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatal("background job survived SIGTERM")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
