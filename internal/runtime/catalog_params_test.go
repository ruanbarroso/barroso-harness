package runtime

import (
	"testing"

	"github.com/ruanbarroso/barroso-harness/internal/tools"
)

func TestParamSignature(t *testing.T) {
	for want, schema := range map[string]map[string]any{
		"":                 {"type": "object"},
		"jid, limit?":      {"properties": map[string]any{"limit": nil, "jid": nil}, "required": []any{"jid"}},
		"a, c, b?, d?":     {"properties": map[string]any{"a": nil, "b": nil, "c": nil, "d": nil}, "required": []string{"c", "a"}},
		"query?, verbose?": {"properties": map[string]any{"verbose": nil, "query": nil}},
	} {
		if got := paramSignature(schema); got != want {
			t.Errorf("paramSignature = %q, want %q", got, want)
		}
	}
	got := deferredCatalog([]tools.Spec{{Name: "ler_mensagens", Description: "Reads messages",
		Schema: map[string]any{"properties": map[string]any{"jid": nil, "limit": nil}, "required": []any{"jid"}}}, {Name: "ping"}})
	if got != "- ler_mensagens(jid, limit?) — Reads messages\n- ping() — \n" {
		t.Fatalf("%q", got)
	}
}
