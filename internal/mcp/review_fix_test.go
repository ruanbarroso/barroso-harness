package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

const envReview = "BH_REVIEW_MCP"

// TestReviewHelperProcess is the fake server of the tests below.
func TestReviewHelperProcess(t *testing.T) {
	mode := os.Getenv(envReview)
	if mode == "" {
		return
	}
	in := bufio.NewReaderSize(os.Stdin, 1<<20)
	out := bufio.NewWriter(os.Stdout)
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			os.Exit(0)
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Params struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		_ = json.Unmarshal([]byte(line), &m)
		send := func(v string) { out.WriteString(v + "\n"); out.Flush() }
		res := func(v any) {
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": v})
			send(string(b))
		}
		text := func(s string, isErr bool) {
			res(map[string]any{"content": []any{map[string]any{"type": "text", "text": s}}, "isError": isErr})
		}
		switch m.Method {
		case "initialize":
			res(map[string]any{"protocolVersion": protocolVersion})
		case "tools/call":
			switch m.Params.Name {
			case "echo":
				text(string(m.Params.Arguments), false)
			case "big":
				text(strings.Repeat("x", 3<<20), false)
			case "die":
				os.Exit(1)
			case "fail":
				text("line one\n"+strings.Repeat("y", 900)+"\nTHE END", true)
			case "ping":
				// a server request reusing our id, then the real answer
				send(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"method":"ping"}`)
				pong, _ := in.ReadString('\n')
				text("pong="+strings.TrimSpace(pong), false)
			}
		}
	}
}

func reviewClient(t *testing.T) *Cliente {
	t.Helper()
	c, err := Novo(Servidor{Nome: "rv", Tipo: "stdio", Command: os.Args[0],
		Args: []string{"-test.run=TestReviewHelperProcess"}, Env: map[string]string{envReview: "1"}, Timeout: 20})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Abre(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Fecha() })
	return c
}

func TestLargeResultAndBigIntegers(t *testing.T) {
	c := reviewClient(t)
	out, err := c.Chamar(context.Background(), "big", "{}")
	if err != nil || len(out) != 3<<20 {
		t.Fatalf("big: %d bytes, %v", len(out), err)
	}
	out, err = c.Chamar(context.Background(), "echo", `{"id":1234567890123456789}`)
	if err != nil || out != `{"id":1234567890123456789}` {
		t.Fatalf("echo: %q %v", out, err)
	}
}

func TestErrorTextIsKeptWhole(t *testing.T) {
	_, err := reviewClient(t).Chamar(context.Background(), "fail", "{}")
	if err == nil || !strings.Contains(err.Error(), "THE END") || !strings.Contains(err.Error(), "line one\n") {
		t.Fatalf("err = %v", err)
	}
}

func TestServerRequestIsNotOurResponse(t *testing.T) {
	out, err := reviewClient(t).Chamar(context.Background(), "ping", "{}")
	if err != nil || !strings.HasPrefix(out, "pong=") || !strings.Contains(out, `"result":{}`) {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestDeadServerIsReapedAndRestarted(t *testing.T) {
	c := reviewClient(t)
	_, err := c.Chamar(context.Background(), "die", "{}")
	if err == nil || !strings.Contains(err.Error(), "reconnect") {
		t.Fatalf("die: %v", err)
	}
	if !c.Falhou() {
		t.Fatal("dead server not reported")
	}
	select {
	case <-c.reaped:
	case <-time.After(5 * time.Second):
		t.Fatal("dead subprocess was never waited for (zombie)")
	}
	out, err := c.Chamar(context.Background(), "echo", `{"a":1}`)
	if err != nil || out != `{"a":1}` {
		t.Fatalf("after restart: %q %v", out, err)
	}
	if c.Falhou() {
		t.Fatal("restarted server still reported as failed")
	}
	_ = c.Fecha()
	if _, err := c.Chamar(context.Background(), "echo", `{}`); err == nil {
		t.Fatal("a closed client must not restart the server")
	}
}
