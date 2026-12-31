package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSkillArgumentsAfterNewline(t *testing.T) {
	t.Setenv("BARROSO_HARNESS_HOME", t.TempDir())
	cwd := t.TempDir()
	dir := filepath.Join(cwd, ".barroso", "skills", "demo")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: demo\ndescription: d\n---\nbody\n"), 0o644)
	out, _, ok := ExpandirSkill(cwd, "/demo\nsecond line")
	if !ok || !strings.Contains(out, "User arguments: second line") {
		t.Fatalf("ok=%v %q", ok, out)
	}
}
