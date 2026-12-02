package runtime

import (
	"errors"
	"testing"
)

func TestContextOverflowRecognizesOversizedBody(t *testing.T) {
	yes := []string{
		"provider HTTP 413: Corpo da requisição acima do limite desta rota (4194304 bytes / 4 MiB). (payload_too_large)",
		"provider HTTP 413: Request exceeds the maximum size (request_too_large)",
		"provider HTTP 400: This model's maximum context length is 1000 tokens. (context_length_exceeded)",
		"provider HTTP 400: prompt is too long: 150837 tokens > 131072 maximum",
	}
	for _, m := range yes {
		if !contextOverflow(errors.New(m)) {
			t.Errorf("deveria ser overflow: %q", m)
		}
	}
	no := []string{
		"provider HTTP 429: rate limit",
		"provider HTTP 401: invalid api key",
		"provider HTTP 400: invalid_json",
	}
	for _, m := range no {
		if contextOverflow(errors.New(m)) {
			t.Errorf("não deveria ser overflow: %q", m)
		}
	}
}
