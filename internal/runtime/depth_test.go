package runtime

import (
	"strings"
	"testing"
	"time"

	"github.com/ruanbarroso/barroso-harness/internal/config"
	"github.com/ruanbarroso/barroso-harness/internal/tools"
)

var depthDay = time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC)

func TestDepthRootPromptUnchanged(t *testing.T) {
	for _, spawn := range []bool{true, false} {
		want := systemPrompt("/w", "rule", spawn, depthDay, "")
		if got := systemPromptDepth("/w", "rule", spawn, depthDay, "", 0, true); got != want {
			t.Fatalf("root prompt changed (spawn=%v)", spawn)
		}
		if strings.Contains(want, "Agent depth") {
			t.Fatal("root prompt must not carry a depth block")
		}
	}
}

func TestDepthChildIdentity(t *testing.T) {
	p := systemPromptDepth("/w", "", true, depthDay, "", 1, true)
	for _, want := range []string{"## Agent depth", "non-root sub-agent", "depth=1", "still delegate", "- subagent is available"} {
		if !strings.Contains(p, want) {
			t.Fatalf("child prompt lacks %q:\n%s", want, p)
		}
	}
}

func TestDepthGrandchildIdentity(t *testing.T) {
	p := systemPromptDepth("/w", "", true, depthDay, "", 2, true)
	for _, want := range []string{"## Agent depth", "maximum depth", "depth=2", "cannot delegate"} {
		if !strings.Contains(p, want) {
			t.Fatalf("grandchild prompt lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "subagent is available") || strings.Contains(p, "still delegate") {
		t.Fatalf("grandchild must not be told it can delegate:\n%s", p)
	}
}

func TestDepthSessionCatalog(t *testing.T) {
	spec := tools.Spec{Name: "subagent", Description: "x", Schema: map[string]any{"type": "object"}}
	cases := []struct {
		depth int
		want  bool
	}{{0, true}, {1, true}, {2, false}, {5, false}, {-1, true}}
	for _, c := range cases {
		s := NewSession(config.Config{})
		s.Injetar(spec)
		s.DefinirProfundidadeAgente(c.depth)
		if got := hasTool(s.Catalogo(t.TempDir()), "subagent"); got != c.want {
			t.Fatalf("depth %d: subagent in catalog = %v, want %v", c.depth, got, c.want)
		}
	}
}
