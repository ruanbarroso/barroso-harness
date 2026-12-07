package dealer

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestFitImageShrinksTallImage(t *testing.T) {
	in := pngBytes(t, 375, 10056)
	out, mime := fitImage(in, "image/png", maxImageSide)
	cfg, _, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil || mime != "image/png" {
		t.Fatalf("decode: %v mime=%s", err, mime)
	}
	if cfg.Height != maxImageSide || cfg.Width != 375*maxImageSide/10056 {
		t.Fatalf("got %dx%d", cfg.Width, cfg.Height)
	}
}

func TestFitImageKeepsSmallAndJPEG(t *testing.T) {
	small := pngBytes(t, 800, 600)
	if out, _ := fitImage(small, "image/png", maxImageSide); !bytes.Equal(out, small) {
		t.Fatal("small image must pass through untouched")
	}
	var b bytes.Buffer
	jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, 5000, 100)), nil)
	out, mime := fitImage(b.Bytes(), "image/jpeg", maxImageSide)
	cfg, format, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil || format != "jpeg" || mime != "image/jpeg" || cfg.Width != maxImageSide {
		t.Fatalf("%v %s %s %+v", err, format, mime, cfg)
	}
}

func TestFitImageUndecodablePassesThrough(t *testing.T) {
	junk := []byte("not an image")
	if out, _ := fitImage(junk, "image/png", maxImageSide); !bytes.Equal(out, junk) {
		t.Fatal("undecodable data must pass through")
	}
}

func TestUserPartsResizesOversizedImage(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tall.png")
	if err := os.WriteFile(p, pngBytes(t, 375, 10056), 0o644); err != nil {
		t.Fatal(err)
	}
	parts := userParts("x", []string{p}, true)
	if len(parts) != 2 || parts[1].ImageURL == nil || !strings.HasPrefix(parts[1].ImageURL.URL, "data:image/png;base64,") {
		t.Fatalf("parts: %+v", parts)
	}
	data, mime, err := loadImage(p)
	if err != nil || mime != "image/png" {
		t.Fatal(err, mime)
	}
	cfg, _, _ := image.DecodeConfig(bytes.NewReader(data))
	if cfg.Height > maxImageSide {
		t.Fatalf("height %d", cfg.Height)
	}
}
