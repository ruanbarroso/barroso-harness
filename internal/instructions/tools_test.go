package instructions

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ruanbarroso/barroso-harness/internal/config"
)

func callWith(t *testing.T, allowGlobal bool, cwd, name string, args map[string]any) (string, error) {
	t.Helper()
	raw, _ := json.Marshal(args)
	for _, s := range Especificacoes(allowGlobal) {
		if s.Name == name {
			return s.Exec(context.Background(), cwd, raw)
		}
	}
	t.Fatalf("no tool %s", name)
	return "", nil
}

// call opts in to the global scope, as the original tests assume.
func call(t *testing.T, cwd, name string, args map[string]any) (string, error) {
	t.Helper()
	return callWith(t, true, cwd, name, args)
}

func TestInstructionsTools(t *testing.T) {
	t.Setenv("BARROSO_HARNESS_HOME", t.TempDir())
	cwd := t.TempDir()
	if _, err := call(t, cwd, "instructions_write", map[string]any{"content": "rule one\nrule two"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, cwd, "instructions_edit", map[string]any{"oldString": "rule two", "newString": "rule 2"}); err != nil {
		t.Fatal(err)
	}
	out, _ := call(t, cwd, "instructions_read", nil)
	if !strings.Contains(out, "rule 2") || !strings.Contains(out, "[global]") {
		t.Fatalf("read:\n%s", out)
	}
	if _, err := call(t, cwd, "instructions_write", map[string]any{"scope": "global", "content": "g"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, cwd, "instructions_delete", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cwd, "BARROSO.md")); err == nil {
		t.Fatal("project BARROSO.md must be gone")
	}
}

// By default the agent cannot touch the global BARROSO.md (every session reads
// it), but still manages the project one and can read both.
func TestGlobalScopeLockedByDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BARROSO_HARNESS_HOME", home)
	cwd := t.TempDir()
	globalPath := filepath.Join(config.Dir(), "BARROSO.md")
	if err := os.WriteFile(globalPath, []byte("original global\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"instructions_write", map[string]any{"scope": "global", "content": "pwned"}},
		{"instructions_write", map[string]any{"scope": " GLOBAL ", "content": "pwned"}},
		{"instructions_edit", map[string]any{"scope": "global", "oldString": "original", "newString": "pwned"}},
		{"instructions_delete", map[string]any{"scope": "global"}},
	} {
		out, err := callWith(t, false, cwd, tc.tool, tc.args)
		if err == nil || !strings.Contains(err.Error(), "agent_global_instructions") {
			t.Fatalf("%s %v: want locked error, got out=%q err=%v", tc.tool, tc.args, out, err)
		}
	}
	b, err := os.ReadFile(globalPath)
	if err != nil || string(b) != "original global\n" {
		t.Fatalf("global file changed or vanished: %q %v", b, err)
	}

	// project scope and reading still work with the lock on
	if _, err := callWith(t, false, cwd, "instructions_write", map[string]any{"content": "project rule"}); err != nil {
		t.Fatalf("project write must stay open: %v", err)
	}
	out, err := callWith(t, false, cwd, "instructions_read", nil)
	if err != nil || !strings.Contains(out, "project rule") || !strings.Contains(out, "original global") {
		t.Fatalf("read must show both scopes: %q %v", out, err)
	}

	// opting in reopens the global scope
	if _, err := callWith(t, true, cwd, "instructions_write", map[string]any{"scope": "global", "content": "new global"}); err != nil {
		t.Fatalf("opt-in must allow global write: %v", err)
	}
	if b, _ := os.ReadFile(globalPath); strings.TrimSpace(string(b)) != "new global" {
		t.Fatalf("global not rewritten: %q", b)
	}
}
