package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestLessThanDoesNotEatThePage(t *testing.T) {
	_, text := cleanHTML([]byte(`<p>if x < 10 and y <= 3</p><script>for(i=0;i<n;i++){s="<b>"}</SCRIPT><p>AFTER</p>`))
	if text != "if x < 10 and y <= 3 AFTER" {
		t.Fatalf("%q", text)
	}
}

func TestTextAndJSONAreKeptAsSent(t *testing.T) {
	src := "def f():\n    return 1\n"
	if got, _ := fetchContent("text/plain", []byte(src)); got != src {
		t.Fatalf("%q", got)
	}
	got, err := fetchContent("application/json", []byte(`{"id":1234567890123456789}`))
	if err != nil || !strings.Contains(got, "1234567890123456789") {
		t.Fatalf("%q %v", got, err)
	}
}

func TestDDGChallengeIsNotNoResults(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		w.Write([]byte(`<form id="challenge-form"></form>`))
	}))
	defer srv.Close()
	old := endpointDDG
	endpointDDG = srv.URL
	defer func() { endpointDDG = old }()
	if _, err := searchDDG(context.Background(), "q"); err == nil || !strings.Contains(err.Error(), "challenge") {
		t.Fatalf("err = %v", err)
	}
}

func TestOneLineNeverSplitsARune(t *testing.T) {
	if got := oneLine(strings.Repeat("é", 40), 31); !utf8.ValidString(got) {
		t.Fatalf("%q", got)
	}
}

func TestCancelDoesNotCoolTheProviderDown(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	p := &ProvedorMCP{Nome: "x", endpoint: srv.URL}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := p.call(ctx, defaultFetchTimeoutForTest, kindSearch, nil)
	if err == nil || p.cooling() != nil {
		t.Fatalf("err=%v cooling=%v", err, p.cooling())
	}
}

const defaultFetchTimeoutForTest = 5e9
