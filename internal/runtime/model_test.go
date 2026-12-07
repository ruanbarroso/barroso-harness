package runtime

import (
	"context"
	"strings"
	"testing"

	"github.com/ruanbarroso/barroso-harness/internal/config"
	"github.com/ruanbarroso/barroso-harness/internal/dealer"
)

func TestResolveModelKeepsSavedModelOnSave(t *testing.T) {
	t.Setenv("BARROSO_HARNESS_HOME", t.TempDir())
	t.Setenv(config.EnvBaseURL, "")
	t.Setenv(config.EnvAuthToken, "")
	cfg := config.Padrao()
	cfg.Janela, cfg.JanelaSource = 1000, config.FonteCatalogo
	fetch := func(context.Context, string, string) ([]dealer.CatalogModel, error) {
		return []dealer.CatalogModel{{ID: "big", ContextLength: 500_000}, {ID: cfg.Model}}, nil
	}
	got, err := ResolveModel(context.Background(), cfg, "big", fetch)
	if err != nil {
		t.Fatal(err)
	}
	if got.Model != "big" || got.Janela != 500_000 {
		t.Fatalf("got %s / %d", got.Model, got.Janela)
	}
	if err := got.Save(); err != nil {
		t.Fatal(err)
	}
	back, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if back.Model != cfg.Model || back.Janela != 1000 {
		t.Fatalf("saved %s / %d: the override leaked into config.json", back.Model, back.Janela)
	}
}

func TestResolveModelUnknownAndNoCatalog(t *testing.T) {
	cfg := config.Padrao()
	ok := func(context.Context, string, string) ([]dealer.CatalogModel, error) {
		return []dealer.CatalogModel{{ID: "a"}}, nil
	}
	if _, err := ResolveModel(context.Background(), cfg, "zzz", ok); err == nil || !strings.Contains(err.Error(), "a") {
		t.Fatalf("err = %v", err)
	}
	down := func(context.Context, string, string) ([]dealer.CatalogModel, error) { return nil, context.DeadlineExceeded }
	if got, err := ResolveModel(context.Background(), cfg, "zzz", down); err != nil || got.Model != "zzz" {
		t.Fatalf("catalog down should accept: %v %q", err, got.Model)
	}
	if got, _ := ResolveModel(context.Background(), cfg, "", ok); got.Model != cfg.Model {
		t.Fatal("empty id must keep the model")
	}
}
