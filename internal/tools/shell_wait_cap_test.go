package tools

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
)

// shell_output used to wait up to 600 s. A turn parked on a wait does no work
// (Zoe, 13/11: waits of 5-10 min on a saturated machine), so the cap is now
// 5 min, as in Codex. The cap is a variable the tests shrink, so this checks
// the value the harness SHIPS with, and that the spec tells the model the
// same number.
func TestShellOutputWaitCapIs300Seconds(t *testing.T) {
	if maxOutputWait != 5*time.Minute {
		t.Fatalf("maxOutputWait = %v, expected 5m", maxOutputWait)
	}
	if defaultOutputWait != time.Minute {
		t.Fatalf("defaultOutputWait = %v, expected 1m", defaultOutputWait)
	}
	spec := specTerminalOutput()
	if !strings.Contains(spec.Description, "max 300") {
		t.Errorf("description does not state the 300 s cap: %s", spec.Description)
	}
	if strings.Contains(spec.Description, "600") {
		t.Errorf("description still mentions 600: %s", spec.Description)
	}
	props := spec.Schema["properties"].(map[string]any)
	wait := props["waitSecs"].(map[string]any)["description"].(string)
	if !strings.Contains(wait, "max 300") || strings.Contains(wait, "600") {
		t.Errorf("waitSecs description = %q", wait)
	}
}

// A waitSecs above the cap is clamped to it: asking for 600 must not park the
// turn for 600 s. The cap is shrunk so the test stays fast; the clamping is
// what is under test.
func TestShellOutputClampsWaitToCap(t *testing.T) {
	shrinkJobs(t)
	old := maxOutputWait
	t.Cleanup(func() { maxOutputWait = old })
	maxOutputWait = 400 * time.Millisecond

	out := runTerm(t, context.Background(), map[string]any{"command": sleepCmd(30), "background": true})
	id := regexp.MustCompile(`job-\d+`).FindString(out)
	if id == "" {
		t.Fatal(out)
	}
	b, _ := json.Marshal(map[string]any{"jobID": id, "waitSecs": 600})
	start := time.Now()
	res, err := specTerminalOutput().Exec(context.Background(), "", b)
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("waitSecs 600 waited %v, expected it clamped to the cap (400ms)", took)
	}
	if !strings.Contains(res, "status: running") {
		t.Fatalf("job should still be running after the clamped wait:\n%s", res)
	}
}

// One rule per situation: a run that can be woken ends the turn, one that
// cannot waits with shell_output. Never both, never "you will be told" where
// nothing will tell.
func TestRunningJobStatusSaysHowToWait(t *testing.T) {
	shrinkJobs(t)
	waking := NewJobSet()
	waking.AoTerminar(func() {})
	cases := []struct {
		name        string
		ctx         context.Context
		want, never []string
	}{
		{"woken", WithJobSet(context.Background(), waking),
			[]string{"You will be woken by a new [shell] message when it exits", "END YOUR TURN", "Do not call shell_output to wait", "shell_kill"},
			[]string{"CANNOT WAKE", "do other work"}},
		{"set without host", WithJobSet(context.Background(), NewJobSet()),
			[]string{"THIS RUN CANNOT WAKE YOU", `"waitSecs":300`, "repeating until it finishes", "interactive session"},
			[]string{"You will be woken", "END YOUR TURN"}},
		{"no set", context.Background(),
			[]string{"THIS RUN CANNOT WAKE YOU"},
			[]string{"You will be woken", "END YOUR TURN"}},
	}
	for _, c := range cases {
		out := runTerm(t, c.ctx, map[string]any{"command": sleepCmd(30), "background": true})
		id := regexp.MustCompile(`job-\d+`).FindString(out)
		peek, err := specTerminalOutput().Exec(c.ctx, "", json.RawMessage(`{"jobID":"`+id+`","waitSecs":0}`))
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{out, peek} {
			for _, want := range c.want {
				if !strings.Contains(text, want) {
					t.Errorf("%s: status lacks %q:\n%s", c.name, want, text)
				}
			}
			for _, never := range c.never {
				if strings.Contains(text, never) {
					t.Errorf("%s: status must not say %q:\n%s", c.name, never, text)
				}
			}
		}
		if _, err := specTerminalKill().Exec(c.ctx, "", json.RawMessage(`{"jobID":"`+id+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
}

// The status quotes the cap that is in force, not a hard-coded number.
func TestRunningJobStatusQuotesCurrentCap(t *testing.T) {
	shrinkJobs(t)
	old := maxOutputWait
	t.Cleanup(func() { maxOutputWait = old })
	maxOutputWait = 90 * time.Second

	out := runTerm(t, context.Background(), map[string]any{"command": sleepCmd(30), "background": true})
	id := regexp.MustCompile(`job-\d+`).FindString(out)
	j, ok := lookupJob(id)
	if !ok {
		t.Fatalf("job %q not registered: %s", id, out)
	}
	if st := j.status(""); !strings.Contains(st, `"waitSecs":90`) {
		t.Errorf("status does not quote the current cap:\n%s", st)
	}
	b, _ := json.Marshal(map[string]any{"jobID": id})
	_, _ = specTerminalKill().Exec(context.Background(), "", b)
}
