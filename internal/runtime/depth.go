package runtime

import (
	"fmt"

	"github.com/ruanbarroso/barroso-harness/internal/tools"
)

// ProfundidadeMaxima is the deepest level of the delegation tree: root is 0,
// its sub-agent 1, that one's sub-agent 2. An agent at this level cannot
// delegate.
const ProfundidadeMaxima = 2

// subagentToolName is the tool the wiring injects (see Injetar). It is only a
// name: this package must not import internal/subagent.
const subagentToolName = "subagent"

// DefinirProfundidadeAgente sets the agent's explicit depth: 0 root, 1 child,
// 2 grandchild (negative values count as 0). Call it BEFORE the session
// starts (before the first Send); it is not synchronized. The root (0) keeps
// the original prompt; deeper levels learn they are sub-agents, and the
// maximum level (>= ProfundidadeMaxima) also loses the subagent tool.
func (s *Session) DefinirProfundidadeAgente(depth int) {
	if depth < 0 {
		depth = 0
	}
	s.depth = depth
}

// podeDelegar reports whether an agent at this depth may spawn sub-agents.
func podeDelegar(depth int) bool { return depth < ProfundidadeMaxima }

// identidadeProfundidade is the prompt block that states the depth. It is
// empty for the root, so the root prompt stays byte for byte the same.
func identidadeProfundidade(depth int) string {
	// A sub-agent's turn has no job notices: nothing wakes it.
	const noWake = "- You are NOT woken when a background shell job ends: wait for it with shell_output before you report.\n"
	switch {
	case depth <= 0:
		return ""
	case podeDelegar(depth):
		return fmt.Sprintf("\n## Agent depth\n"+
			"- You are a non-root sub-agent (depth=%d; the root is depth=0). You were started by another agent to do a delegated task: do that task and report back.\n"+
			"- You may still delegate with subagent, but only the levels below you remain (maximum depth is %d), so delegate sparingly.\n"+noWake,
			depth, ProfundidadeMaxima)
	default:
		return fmt.Sprintf("\n## Agent depth\n"+
			"- You are a sub-agent at the maximum depth (depth=%d). You cannot delegate: you have no subagent tool, so do the work yourself and report back.\n"+noWake,
			depth)
	}
}

// semSubagente returns the catalog without the subagent tool.
func semSubagente(list []tools.Spec) []tools.Spec {
	out := make([]tools.Spec, 0, len(list))
	for _, sp := range list {
		if sp.Name != subagentToolName {
			out = append(out, sp)
		}
	}
	return out
}
