package runtime

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ruanbarroso/barroso-harness/internal/dealer"
	"github.com/ruanbarroso/barroso-harness/internal/tools"
)

const (
	visionTimeout   = 3 * time.Minute
	visionMaxTokens = 8192
	visionSystem    = "You look at an image for another agent that cannot see it. Answer only what the prompt asks, " +
		"precisely and completely, in plain text. Transcribe text exactly when asked. If something is not visible, say so."
)

// visionFunc is the call read uses for images: one request of its own,
// without the conversation's history or tools, carrying the image and the
// model's prompt. The image bytes live only in that request; the
// conversation receives the text answer, and a failure comes back as a tool
// error that cannot touch the main inference.
func (s *Session) visionFunc() tools.VisionFunc {
	cli := s.dealer
	conv := s.conversaID()
	return func(ctx context.Context, path, mime, prompt string) (string, error) {
		if cli == nil {
			return "", fmt.Errorf("no provider configured")
		}
		ctx, cancel := context.WithTimeout(ctx, visionTimeout)
		defer cancel()
		round, err := cli.ComConversa(conv).ComTeto(visionMaxTokens).RodarContext(ctx, visionSystem,
			[]dealer.Mensagem{{Role: "user", Conteudo: prompt, Images: []string{path}}}, nil)
		if err != nil {
			return "", err
		}
		text := strings.TrimSpace(round.Texto)
		if text == "" {
			return "", fmt.Errorf("the vision call returned no text")
		}
		return text, nil
	}
}
