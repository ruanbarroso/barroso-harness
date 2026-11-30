package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeChannel serves the three endpoints /update touches: the API (answering
// apiStatus), the /releases/latest redirect and the public download URLs.
func fakeChannel(t *testing.T, apiStatus int) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/"):
			w.WriteHeader(apiStatus)
		case r.URL.Path == "/latest":
			http.Redirect(w, r, "/releases/tag/v0.1.0-bh.147", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	prevAPI, prevLatest, prevBase := originGitHub, latestURL, downloadBase
	originGitHub, latestURL, downloadBase = srv.URL+"/api", srv.URL+"/latest", srv.URL+"/dl"
	t.Cleanup(func() { originGitHub, latestURL, downloadBase = prevAPI, prevLatest, prevBase })
}

func TestBuscarUltimaFallsBackWhenAPIRateLimited(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("TOKEN_GITHUB", "")
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests} {
		fakeChannel(t, status)
		rel, err := BuscarUltima(context.Background())
		if err != nil {
			t.Fatalf("HTTP %d: %v", status, err)
		}
		if rel.Version != "v0.1.0-bh.147" {
			t.Errorf("HTTP %d: version = %q", status, rel.Version)
		}
		asset, err := rel.AssetDaPlataforma()
		if err != nil || !strings.HasSuffix(asset.URL, "/dl/v0.1.0-bh.147/"+AssetPlataformaNome()) {
			t.Errorf("HTTP %d: platform asset = %+v, %v", status, asset, err)
		}
		sums, ok := rel.AssetSomas()
		if !ok || !strings.HasSuffix(sums.URL, "/dl/v0.1.0-bh.147/SHA256SUMS") {
			t.Errorf("HTTP %d: sums asset = %+v, %v", status, sums, ok)
		}
	}
}

func TestBuscarUltimaNoFallbackWithToken(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "tok")
	fakeChannel(t, http.StatusForbidden)
	if _, err := BuscarUltima(context.Background()); err == nil || !strings.Contains(err.Error(), "rejected the token") {
		t.Fatalf("err = %v, want token rejection", err)
	}
}
