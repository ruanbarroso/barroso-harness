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

func noisyPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	seed := uint32(1)
	for i := range img.Pix {
		seed = seed*1664525 + 1013904223
		img.Pix[i] = byte(seed >> 24)
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestFitBytesShrinksHeavyPNG(t *testing.T) {
	in := noisyPNG(t, 1600, 1000) // random noise: ~6.4 MB as PNG, within maxImageSide
	if len(in) <= maxImageBytes {
		t.Fatalf("fixture too small: %d", len(in))
	}
	out, mime := fitBytes(in, "image/png", maxImageBytes)
	if len(out) > maxImageBytes || mime != "image/jpeg" {
		t.Fatalf("got %d bytes, %s", len(out), mime)
	}
	if _, format, err := image.DecodeConfig(bytes.NewReader(out)); err != nil || format != "jpeg" {
		t.Fatalf("%v %s", err, format)
	}
}

func TestFitBytesKeepsLightImage(t *testing.T) {
	in := pngBytes(t, 2000, 2000)
	if out, mime := fitBytes(in, "image/png", maxImageBytes); !bytes.Equal(out, in) || mime != "image/png" {
		t.Fatal("light image must pass through untouched")
	}
}
