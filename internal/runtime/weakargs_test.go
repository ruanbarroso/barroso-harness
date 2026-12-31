package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ruanbarroso/barroso-harness/internal/dealer"
	"github.com/ruanbarroso/barroso-harness/internal/tools"
)

func echoSpec(name string, required []string, props ...string) tools.Spec {
	p := map[string]any{}
	for _, k := range props {
		p[k] = map[string]any{}
	}
	return tools.Spec{
		Name:   name,
		Schema: map[string]any{"type": "object", "properties": p, "required": required},
		Exec: func(_ context.Context, _ string, raw json.RawMessage) (string, error) {
			return name + " " + string(raw), nil
		},
	}
}

func TestRunToolUnwrapsWeakModelShapes(t *testing.T) {
	mcp := echoSpec("okf", nil, "q", "limit")
	read := echoSpec("read", []string{"path"}, "path", "limit")
	list := []tools.Spec{read, toolCallSpec([]tools.Spec{mcp})}
	for _, c := range []struct{ tool, args, want string }{
		{"tool_call", `{"name":"tool_call","arguments":{"name":"okf","arguments":{"q":"a"}}}`, `okf {"q":"a"}`},
		{"tool_call", `{"name":"read","arguments":{"path":"x"}}`, `read {"path":"x"}`},
		{"tool_call", `{"name":"okf","limit":3}`, `okf {"limit":3}`},
		{"tool_call", `{"name":"read","path":"x"}`, `read {"path":"x"}`},
		{"tool_call", `{"name":"okf","arguments":{"name":"okf","arguments":{}}}`, `okf {}`},
		{"tool_call", `{"name":"okf","arguments":"{\"q\":\"s\"}"}`, `okf {"q":"s"}`},
		{"read", `{"arguments":{"path":"x"}}`, `read {"path":"x"}`},
		{"read", `{"name":"read","arguments":{"path":"x"}}`, `read {"path":"x"}`},
		{"read", `{"arguments":"{\"path\":\"x\"}"}`, `read {"path":"x"}`},
	} {
		out, err := runTool(context.Background(), list, "", dealer.ToolChamada{Nome: c.tool, Args: c.args})
		if err != nil || out != c.want {
			t.Errorf("%s %s: out=%q err=%v, want %q", c.tool, c.args, out, err, c.want)
		}
	}
	if n, a := shownCall("tool_call", `{"name":"okf","limit":3}`); n != "okf" || a != `{"limit":3}` {
		t.Errorf("shownCall: %s %s", n, a)
	}
}

func TestRunToolKeepsRealArgumentsParameter(t *testing.T) {
	list := []tools.Spec{echoSpec("run", nil, "arguments")}
	out, err := runTool(context.Background(), list, "", dealer.ToolChamada{Nome: "run", Args: `{"arguments":{"a":1}}`})
	if err != nil || out != `run {"arguments":{"a":1}}` {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestMissingArgsNamesWrongKeys(t *testing.T) {
	list := []tools.Spec{echoSpec("shell", []string{"command"}, "command", "workdir")}
	_, err := runTool(context.Background(), list, "", dealer.ToolChamada{Nome: "shell", Args: `{"cmd":"ls"}`})
	want := "shell needs command. You sent: cmd. Use exactly these names: command, workdir. Call shell again with them"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "lost") {
		t.Fatal("wrong diagnosis")
	}
}

func TestRuntimeNoticesAreNotRequests(t *testing.T) {
	for _, n := range []string{
		cutNotice, toolTextNotice,
		"[shell] Background jobs finished:\njob-1", "[subagents] Sub-agents finished:\n## t1",
	} {
		h := []dealer.Mensagem{
			{Role: "user", Conteudo: "old"}, {Role: "assistant", Conteudo: "a"},
			{Role: "user", Conteudo: "the real request"}, {Role: "assistant", Conteudo: "b"},
			{Role: "user", Conteudo: n},
		}
		got := compactHistory(h, "state")
		if len(got) != 4 || got[1].Conteudo != "the real request" {
			t.Errorf("%.20q: compactHistory cut at the notice: %+v", n, got)
		}
		if s := forcedState(h); !strings.Contains(s, "- user: old") || strings.Contains(s, "the real request") {
			t.Errorf("%.20q: forcedState anchored on the notice: %s", n, s)
		}
		turn, ok := compactTurn(h, "state", 1)
		if !ok || turn[1].Conteudo != "the real request" {
			t.Errorf("%.20q: compactTurn: %+v", n, turn)
		}
		a := newAppendix()
		a.collect(h)
		if len(a.users) != 2 {
			t.Errorf("%.20q: appendix users = %q", n, a.users)
		}
	}
}

func TestLoopGuardBareSuccessCountsArguments(t *testing.T) {
	for _, out := range []string{"ok: appended to x", "", "exit_code: 0\nstdout+stderr:\n"} {
		var g loopGuard
		for i := 0; i < loopStop+1; i++ {
			calls := []dealer.ToolChamada{{ID: "c", Nome: "append", Args: strings.Repeat("a", i+1)}}
			if _, v := g.observe(calls, []dealer.Mensagem{{ToolID: "c", Conteudo: out}}); v != loopContinue {
				t.Fatalf("%q: verdict %d at round %d for different work", out, v, i+1)
			}
		}
		var same loopGuard
		var v int
		for i := 0; i < loopStop; i++ {
			calls := []dealer.ToolChamada{{ID: "c", Nome: "append", Args: "a"}}
			_, v = same.observe(calls, []dealer.Mensagem{{ToolID: "c", Conteudo: out}})
		}
		if v != loopVerdictStop {
			t.Fatalf("%q: identical calls must still stop, got %d", out, v)
		}
	}
}
