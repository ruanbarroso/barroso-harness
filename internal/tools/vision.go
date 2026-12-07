package tools

import (
	"context"
	"fmt"
)

// VisionFunc answers prompt about the image at path through a call separate
// from the conversation's own inference. The image bytes never enter the
// conversation: only the returned text does.
type VisionFunc func(ctx context.Context, path, mime, prompt string) (string, error)

type visionKey struct{}

// WithVision returns ctx carrying the vision call that read uses for images.
func WithVision(ctx context.Context, f VisionFunc) context.Context {
	return context.WithValue(ctx, visionKey{}, f)
}

func visionFrom(ctx context.Context) VisionFunc {
	if ctx == nil {
		return nil
	}
	f, _ := ctx.Value(visionKey{}).(VisionFunc)
	return f
}

// DefaultImagePrompt is what read asks of an image when the model gave no prompt.
const DefaultImagePrompt = "Describe this image in detail. Transcribe any text visible in it exactly."

// readImage answers a read of an image file. Every failure is an ordinary
// tool error: the model sees it and decides what to do, and the conversation
// goes on.
func readImage(ctx context.Context, shown, path, mime string, size int, prompt string) (out string, err error) {
	vision := visionFrom(ctx)
	if vision == nil {
		return "", fmt.Errorf("%s is a %s image, but image reading is not available here; use another approach (shell tools such as file or exiftool)", shown, mime)
	}
	if prompt == "" {
		prompt = DefaultImagePrompt
	}
	defer func() {
		if r := recover(); r != nil {
			out, err = "", fmt.Errorf("image reading of %s failed: %v", shown, r)
		}
	}()
	text, verr := vision(ctx, path, mime, prompt)
	if verr != nil {
		return "", fmt.Errorf("could not read image %s (%s, %d bytes): %v. The image was not added to the conversation. Retry with a different prompt, resize or convert the file with shell, or take another approach", shown, mime, size, verr)
	}
	return fmt.Sprintf("[image %s, %s, %d bytes; answer of a separate vision call to your prompt]\n%s", shown, mime, size, truncate(text, outputCap)), nil
}
