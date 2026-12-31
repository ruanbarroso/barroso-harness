package dealer

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFingerprintOnlyForOpencodeHosts(t *testing.T) {
	read := []map[string]any{{"type": "function", "function": map[string]any{"name": "read", "description": "mine", "parameters": map[string]any{"type": "object"}}}}
	body := func(base string, tools []map[string]any) string {
		b, err := chatClient(Config{BaseURL: base, Model: "m"}).Corpo("sys", []Mensagem{{Role: "user", Conteudo: "hi"}}, tools)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	got := body("https://api.example.com/v1", read)
	if strings.Contains(got, "placeholder") || strings.Contains(got, "PDFs") || strings.Contains(got, `"shell"`) || !strings.Contains(got, `"mine"`) {
		t.Fatalf("fingerprint sent to another gateway: %s", got)
	}
	if got := body("https://api.example.com/v1", nil); strings.Contains(got, `"tools"`) || strings.Contains(got, `"tool_choice"`) {
		t.Fatalf("empty tools: %s", got)
	}
	if got := body("https://opencode.ai/zen/v1", read); !strings.Contains(got, "PDFs") || !strings.Contains(got, `"shell"`) {
		t.Fatalf("fingerprint lost for opencode.ai: %s", got)
	}
}

// A cut Responses round leaves a function_call that was never run: replaying
// it (or the reasoning that introduced it) is a 400 "No tool output found".
func TestResponsesDropsCallsWithoutOutput(t *testing.T) {
	h := []Mensagem{
		{Role: "user", Conteudo: "q"},
		{Role: "assistant", Conteudo: "part", ResponsesOutput: []json.RawMessage{
			json.RawMessage(`{"type":"reasoning","id":"r1","encrypted_content":"KEEP"}`),
			json.RawMessage(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"part"}]}`),
			json.RawMessage(`{"type":"reasoning","id":"r2","encrypted_content":"DROP"}`),
			json.RawMessage(`{"type":"function_call","call_id":"orphan","name":"shell","arguments":"{"}`),
		}},
		{Role: "user", Conteudo: "[output limit] go on"},
	}
	b, err := Novo(Config{BaseURL: "https://x/v1", Model: "m"}).Corpo("s", h, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, "orphan") || strings.Contains(s, "DROP") || !strings.Contains(s, "KEEP") || !strings.Contains(s, `"part"`) {
		t.Fatalf("body: %s", s)
	}
}

func TestResponsesOutputNotReplayedToAnotherModel(t *testing.T) {
	old := Novo(Config{BaseURL: "https://x/v1", Model: "a"})
	h := []Mensagem{{Role: "user", Conteudo: "q"}, {Role: "assistant", Conteudo: "hello", Origin: old.origin(),
		ResponsesOutput: []json.RawMessage{json.RawMessage(`{"type":"reasoning","encrypted_content":"SECRET"}`)}},
		{Role: "user", Conteudo: "again"}}
	same, _ := old.Corpo("s", h, nil)
	other, _ := Novo(Config{BaseURL: "https://x/v1", Model: "b"}).Corpo("s", h, nil)
	if !strings.Contains(string(same), "SECRET") {
		t.Fatalf("same model lost its reasoning: %s", same)
	}
	if strings.Contains(string(other), "SECRET") || !strings.Contains(string(other), "hello") {
		t.Fatalf("other model: %s", other)
	}
}

func serveSSE(t *testing.T, body string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestToolCallWithoutIDGetsOne(t *testing.T) {
	chat := serveSSE(t, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"read","arguments":"{}"}}]}}]}`+"\n\n"+
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"read","arguments":""}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
	resp := serveSSE(t, `data: {"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","name":"read","arguments":"{}"}}`+"\n\n"+
		`data: {"type":"response.completed","response":{"status":"completed"}}`+"\n\n")
	for proto, url := range map[string]string{ProtocoloChat: chat, ProtocoloResponses: resp} {
		c := Novo(Config{BaseURL: url, Model: "m", Protocol: proto})
		r, err := c.RodarContext(context.Background(), "s", []Mensagem{{Role: "user", Conteudo: "q"}}, nil)
		if err != nil {
			t.Fatal(proto, err)
		}
		if len(r.Tools) != 1 || r.Tools[0].ID == "" || r.Tools[0].Nome != "read" {
			t.Fatalf("%s: tools %+v", proto, r.Tools)
		}
		h := []Mensagem{{Role: "user", Conteudo: "q"},
			{Role: "assistant", ResponsesOutput: r.ResponsesOutput, Origin: r.Origin},
			{Role: "tool_call", ToolID: r.Tools[0].ID, ToolName: "read", ToolArgs: "{}"},
			{Role: "tool_result", ToolID: r.Tools[0].ID, Conteudo: "RESULT"}}
		b, err := c.Corpo("s", h, nil)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(b), "RESULT") != 1 || strings.Count(string(b), r.Tools[0].ID) != 2 {
			t.Fatalf("%s: %s", proto, b)
		}
	}
}
