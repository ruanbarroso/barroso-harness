package dealer

import (
	"bytes"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"sync"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// maxImageSide is the longest side, in pixels, an image keeps when it goes
// to a provider. Providers refuse much less than this (Anthropic: 8000 px,
// 2000 px when a request carries more than 20 images), so the cap leaves
// room; the models downscale anything above ~1.5k px on their side anyway.
const maxImageSide = 4096

type fitKey struct {
	path string
	size int64
	mod  int64
}

type fitted struct {
	data []byte
	mime string
}

var fitCache sync.Map // fitKey -> fitted

// loadImage reads an image file for the request, shrinking it first when a
// side exceeds maxImageSide. The files stay untouched on disk and the result
// is cached per (path, size, mtime): history re-reads the file on every
// request. It returns the bytes and the mime to send them with; an image
// that cannot be decoded goes through as is.
func loadImage(path string) ([]byte, string, error) {
	mime := imageMime(path)
	st, err := os.Stat(path)
	if err != nil {
		return nil, "", err
	}
	key := fitKey{path, st.Size(), st.ModTime().UnixNano()}
	if v, ok := fitCache.Load(key); ok {
		f := v.(fitted)
		return f.data, f.mime, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	data, mime = fitImage(data, mime, maxImageSide)
	data, mime = fitBytes(data, mime, maxImageBytes)
	fitCache.Store(key, fitted{data, mime})
	return data, mime, nil
}

// maxImageBytes caps the encoded image a request carries. Anthropic refuses
// an image whose base64 exceeds 5 MB, and base64 grows the bytes by 4/3, so
// 3.5 MB of raw data leaves a margin. Dimensions alone do not bound it: a
// detailed 2880x1800 PNG weighs 6.7 MB.
const maxImageBytes = 3_500_000

// fitBytes returns the image re-encoded under maxBytes: first as JPEG at
// the same size (photos and renders shrink several times), then halving the
// pixel count until it fits. Transparent areas become white. Images already
// under the cap, and those that cannot be decoded, pass through unchanged.
func fitBytes(data []byte, mime string, maxBytes int) ([]byte, string) {
	if len(data) <= maxBytes {
		return data, mime
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data, mime
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	for range 8 {
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		xdraw.Draw(dst, dst.Bounds(), image.White, image.Point{}, xdraw.Src)
		xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, b, xdraw.Over, nil)
		var out bytes.Buffer
		if jpeg.Encode(&out, dst, &jpeg.Options{Quality: 85}) != nil {
			return data, mime
		}
		if out.Len() <= maxBytes || w <= 64 || h <= 64 {
			return out.Bytes(), "image/jpeg"
		}
		w, h = max(1, w*7/10), max(1, h*7/10) // ~half the pixels per step
	}
	return data, mime
}

// fitImage returns the image with its longest side at most maxSide. Images
// already within the limit are returned unchanged. Resized ones keep the
// format (JPEG stays JPEG) except GIF and WebP, which become PNG.
func fitImage(data []byte, mime string, maxSide int) ([]byte, string) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (cfg.Width <= maxSide && cfg.Height <= maxSide) {
		return data, mime
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data, mime
	}
	w, h := cfg.Width, cfg.Height
	if w >= h {
		h = max(1, h*maxSide/w)
		w = maxSide
	} else {
		w = max(1, w*maxSide/h)
		h = maxSide
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, img.Bounds(), xdraw.Src, nil)
	var out bytes.Buffer
	if mime == "image/jpeg" {
		if jpeg.Encode(&out, dst, &jpeg.Options{Quality: 90}) != nil {
			return data, mime
		}
		return out.Bytes(), mime
	}
	if png.Encode(&out, dst) != nil {
		return data, mime
	}
	return out.Bytes(), "image/png"
}

var _ = gif.Decode // registers the GIF decoder for image.Decode
