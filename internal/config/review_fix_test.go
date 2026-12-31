package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestSaveKeepsUnknownKeysAndSurvivesConcurrency(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BARROSO_HARNESS_HOME", dir)
	t.Setenv(EnvBaseURL, "")
	t.Setenv(EnvAuthToken, "")
	path := filepath.Join(dir, "config.json")
	os.WriteFile(path, []byte(`{"current_provider":"p","providers":{"p":{"base_url":"http://127.0.0.1:1","api_key":"k","future_p":1}},
		"model":"m","future":{"a":1234567890123456789},"search_url":"http://s"}`), 0o600)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	c.SearchURL = "" // a known key cleared here must not come back
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := c.Save(); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	b, _ := os.ReadFile(path)
	var got struct {
		Providers map[string]map[string]json.RawMessage `json:"providers"`
		Future    json.RawMessage                       `json:"future"`
		SearchURL *string                               `json:"search_url"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	if got.Future == nil || string(got.Providers["p"]["future_p"]) != "1" || got.SearchURL != nil {
		t.Fatalf("%s", b)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(left) != 0 {
		t.Fatal(left)
	}
}
