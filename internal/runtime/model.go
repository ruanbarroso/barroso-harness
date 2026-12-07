package runtime

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ruanbarroso/barroso-harness/internal/config"
	"github.com/ruanbarroso/barroso-harness/internal/dealer"
)

// CatalogFetcher lists the chat models of a provider (dealer.Modelos by default).
type CatalogFetcher func(ctx context.Context, baseURL, apiKey string) ([]dealer.CatalogModel, error)

// maxListedModels caps how many catalog ids an "unknown model" error lists.
const maxListedModels = 40

// ResolveModel returns cfg switched to model id for this run only (Save keeps the
// saved model), on the SAME provider. The id is
// checked against the provider's /models catalog and the context window follows
// the catalog (a manual window stays), the same rule as /model in the REPL.
// An empty id, or the current model, returns cfg unchanged. If the catalog
// cannot be fetched (or is empty) the id is accepted as is: the provider will
// reject a bad one on the first request.
func ResolveModel(ctx context.Context, cfg config.Config, id string, fetch CatalogFetcher) (config.Config, error) {
	id = strings.TrimSpace(id)
	if id == "" || id == cfg.Model {
		return cfg, nil
	}
	if fetch == nil {
		fetch = dealer.Modelos
	}
	base, key := "", ""
	if p := cfg.Ativo(); p != nil {
		base, key = p.BaseURL, p.APIKey
	}
	var list []dealer.CatalogModel
	if base != "" {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		list, _ = fetch(cctx, base, key)
	}
	window := 0
	if len(list) > 0 {
		found := false
		for _, m := range list {
			if m.ID == id {
				found, window = true, m.ContextLength
				break
			}
		}
		if !found {
			ids := make([]string, 0, len(list))
			for _, m := range list {
				ids = append(ids, m.ID)
			}
			sort.Strings(ids)
			more := ""
			if len(ids) > maxListedModels {
				more = fmt.Sprintf(" (+%d more)", len(ids)-maxListedModels)
				ids = ids[:maxListedModels]
			}
			return cfg, fmt.Errorf("model %q is not in the provider's catalog; available: %s%s", id, strings.Join(ids, ", "), more)
		}
	}
	return cfg.ComModeloSessao(id, window), nil
}
