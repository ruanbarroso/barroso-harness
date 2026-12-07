package subagent

import (
	"context"
	"strings"
	"testing"

	"github.com/ruanbarroso/barroso-harness/internal/dealer"
)

func fakeCatalog(ids ...string) func(context.Context, string, string) ([]dealer.CatalogModel, error) {
	return func(context.Context, string, string) ([]dealer.CatalogModel, error) {
		var out []dealer.CatalogModel
		for _, id := range ids {
			out = append(out, dealer.CatalogModel{ID: id, ContextLength: 200_000})
		}
		return out, nil
	}
}

func spawnWith(t *testing.T, args string) (*Gerente, string, error) {
	t.Helper()
	_, cfg := newServer(t, "done", 0, false)
	g := Novo(Config{Nome: "task"})
	g.Vincular(context.Background())
	g.catalog = fakeCatalog("fake-model", "fable-5.2")
	out, err := runTool(t, Especificacoes(g, cfg)[0], args)
	return g, out, err
}

func TestSpawnDefaultsToParentModel(t *testing.T) {
	g, _, err := spawnWith(t, `{"prompts":["a"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if cp := waitState(t, g, "t1", Completed); cp.Modelo != "fake-model" {
		t.Fatalf("model = %q", cp.Modelo)
	}
}

func TestSpawnModelAppliesToAllAndModelsOverridePerPrompt(t *testing.T) {
	g, _, err := spawnWith(t, `{"prompts":["a","b","c"],"model":"fable-5.2","models":["","fake-model"]}`)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"t1": "fable-5.2", "t2": "fake-model", "t3": "fable-5.2"}
	for id, m := range want {
		if cp := waitState(t, g, id, Completed); cp.Modelo != m {
			t.Fatalf("%s model = %q, want %q", id, cp.Modelo, m)
		}
	}
}

func TestSpawnUnknownModelFailsLaunchAndListsCatalog(t *testing.T) {
	g, _, err := spawnWith(t, `{"prompts":["a"],"model":"nope"}`)
	if err == nil || !strings.Contains(err.Error(), "fable-5.2") {
		t.Fatalf("expected catalog error, got %v", err)
	}
	if n := len(g.Fotos()); n != 0 {
		t.Fatalf("nothing should launch, got %d tasks", n)
	}
}

func TestSpawnModelsLongerThanPromptsRejected(t *testing.T) {
	if _, _, err := spawnWith(t, `{"prompts":["a"],"models":["x","y"]}`); err == nil {
		t.Fatal("expected error")
	}
}
