package main

import "testing"

func TestExtraWordsAfterThePromptAreRefused(t *testing.T) {
	for _, c := range []struct {
		args int
		bad  bool
	}{{1, true}, {0, false}} {
		if strayArgs(c.args) != c.bad {
			t.Errorf("%+v", c)
		}
	}
}
