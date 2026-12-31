package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ruanbarroso/barroso-harness/internal/config"
)

func TestSessionSearchSeesBlobsAndArgsAndRetrieveContinues(t *testing.T) {
	st := testStore(t)
	const id = "bh-20240101100000-00aa"
	s := NewSessionWithStore(config.Config{}, st, id)
	s.record("tool_call", map[string]any{"role": "tool_call", "tool_id": "c", "tool_name": "shell", "tool_args": `{"command":"NEEDLE_ARG"}`})
	big := strings.Repeat("é", 40<<10) + "NEEDLE_DEEP" + strings.Repeat("é", 10)
	s.recordResult("c", "shell", big, false)
	search := sessionSearchSpec(s)
	for _, q := range []string{"NEEDLE_ARG", "NEEDLE_DEEP"} {
		out, err := search.Exec(context.Background(), "", json.RawMessage(fmt.Sprintf(`{"query":%q}`, q)))
		if err != nil || !strings.Contains(out, "seq ") || !utf8.ValidString(out) {
			t.Fatalf("%s: %q %v", q, out, err)
		}
	}
	events, _ := st.ListEvents(id, 0, 0)
	seq := events[len(events)-1].Seq
	out, err := sessionRetrieveSpec(s).Exec(context.Background(), "", json.RawMessage(fmt.Sprintf(`{"seq":%d,"offset":%d,"limit":1001}`, seq, 80<<10-99)))
	if err != nil || !strings.Contains(out, "NEEDLE_DEEP") || !utf8.ValidString(out) {
		t.Fatalf("offset: %v %.80q", err, out)
	}
	out, _ = sessionRetrieveSpec(s).Exec(context.Background(), "", json.RawMessage(fmt.Sprintf(`{"seq":%d,"limit":1001}`, seq)))
	if !strings.Contains(out, "continue with offset=1000]") || !utf8.ValidString(out) {
		t.Fatalf("cut: %q", out[len(out)-80:])
	}
}

func TestSubAgentPromptSaysNothingWakesIt(t *testing.T) {
	if !strings.Contains(identidadeProfundidade(1), "shell_output") || identidadeProfundidade(0) != "" {
		t.Fatal("depth prompt")
	}
}
