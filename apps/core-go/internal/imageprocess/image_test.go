package imageprocess

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets/protocol"
	"github.com/davidbyttow/govips/v2/vips"
)

func recipe(t *testing.T, raw any) protocol.ImageRecipe {
	t.Helper()
	r, _, e := protocol.ParseRecipe(raw)
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func pngFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "image.png")
	im := image.NewNRGBA(image.Rect(0, 0, 96, 64))
	for y := range 64 {
		for x := range 96 {
			im.SetNRGBA(x, y, color.NRGBA{uint8(x * 2), uint8(y * 3), 127, 255})
		}
	}
	f, e := os.Create(path)
	if e != nil {
		t.Fatal(e)
	}
	e = png.Encode(f, im)
	f.Close()
	if e != nil {
		t.Fatal(e)
	}
	return path
}
func TestImageRealDecodeCropVariantsAndStrip(t *testing.T) {
	source := pngFixture(t)
	output := t.TempDir()
	r := recipe(t, map[string]any{"rotation": 90, "crop": map[string]any{"left": 1, "top": 2, "width": 32, "height": 64}, "widths": []any{64, 96, 96}})
	result, e := Image(source, output, r)
	if e != nil {
		t.Fatal(e)
	}
	if result.Width != 32 || result.Height != 64 || result.Animated || len(result.Files) != 2 {
		t.Fatalf("result %+v", result)
	}
	for _, f := range result.Files {
		b, e := os.ReadFile(filepath.Join(output, f.Name))
		if e != nil {
			t.Fatal(e)
		}
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:]) != f.SHA256 || int64(len(b)) != f.Size {
			t.Fatal("output digest")
		}
		im, e := vips.NewImageFromBuffer(b)
		if e != nil {
			t.Fatal(e)
		}
		if im.Width() != 32 || im.Height() != 64 || im.HasExif() || im.HasICCProfile() {
			t.Fatal("output transform/metadata mismatch")
		}
		im.Close()
	}
	if _, e = Image(source, t.TempDir(), recipe(t, map[string]any{"crop": map[string]any{"left": 90, "top": 0, "width": 64, "height": 64}})); e == nil {
		t.Fatal("out-of-bounds crop accepted")
	}
}
func TestAnimationRetainsFramesAndPreview(t *testing.T) {
	source := filepath.Join(t.TempDir(), "animation.gif")
	palette := color.Palette{color.Black, color.White, color.RGBA{255, 0, 0, 255}}
	frames := []*image.Paletted{}
	for i := range 2 {
		im := image.NewPaletted(image.Rect(0, 0, 32, 24), palette)
		for y := range 24 {
			for x := range 32 {
				im.SetColorIndex(x, y, uint8(i+1))
			}
		}
		frames = append(frames, im)
	}
	f, e := os.Create(source)
	if e != nil {
		t.Fatal(e)
	}
	e = gif.EncodeAll(f, &gif.GIF{Image: frames, Delay: []int{8, 12}, LoopCount: 3})
	f.Close()
	if e != nil {
		t.Fatal(e)
	}
	out := t.TempDir()
	result, e := Image(source, out, recipe(t, map[string]any{}))
	if e != nil {
		t.Fatal(e)
	}
	if !result.Animated || len(result.Files) != 2 {
		t.Fatal("animation missing")
	}
	data, e := os.ReadFile(filepath.Join(out, "original.gif"))
	if e != nil {
		t.Fatal(e)
	}
	decoded, e := gif.DecodeAll(bytes.NewReader(data))
	if e != nil {
		t.Fatal(e)
	}
	if len(decoded.Image) != 2 || decoded.LoopCount != 3 || decoded.Delay[0] != 8 || decoded.Delay[1] != 12 {
		t.Fatalf("animation timing changed %+v", decoded.Delay)
	}
	if _, e = Image(source, t.TempDir(), recipe(t, map[string]any{"rotation": 90})); e == nil {
		t.Fatal("animation rotation accepted")
	}
}
func TestImageExecutorBinaryProtocolAndDigest(t *testing.T) {
	source := pngFixture(t)
	data, _ := os.ReadFile(source)
	r := protocol.ImageRequest{SchemaVersion: 1, Recipe: recipe(t, map[string]any{})}
	request, _ := json.Marshal(r)
	manifest := inputManifest{SchemaVersion: 2, Kind: "image", Files: []inputFile{}}
	for i, b := range [][]byte{request, data} {
		name := []string{"image.json", "source.bin"}[i]
		sum := sha256.Sum256(b)
		manifest.Files = append(manifest.Files, inputFile{Name: name, Size: int64(len(b)), SHA256: hex.EncodeToString(sum[:])})
	}
	var input bytes.Buffer
	json.NewEncoder(&input).Encode(manifest)
	input.Write(request)
	input.Write(data)
	wire := append([]byte(nil), input.Bytes()...)
	var output bytes.Buffer
	if e := Run(context.Background(), &input, &output, RunOptions{WorkRoot: t.TempDir()}); e != nil {
		t.Fatal(e)
	}
	line, payload, ok := bytes.Cut(output.Bytes(), []byte{'\n'})
	if !ok {
		t.Fatal("output header absent")
	}
	var header outputHeader
	if json.Unmarshal(line, &header) != nil || header.Size != int64(len(payload)) {
		t.Fatal("output header invalid")
	}
	sum := sha256.Sum256(payload)
	if header.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatal("output digest invalid")
	}
	z, e := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
	if e != nil || len(z.File) < 3 {
		t.Fatal("output archive invalid")
	}
	for _, f := range z.File {
		body, e := f.Open()
		if e != nil {
			t.Fatal(e)
		}
		_, e = io.Copy(io.Discard, body)
		body.Close()
		if e != nil {
			t.Fatal(e)
		}
	}
	wire[len(wire)-1] ^= 1
	if e = Run(context.Background(), bytes.NewReader(wire), io.Discard, RunOptions{WorkRoot: t.TempDir()}); e == nil {
		t.Fatal("corrupted input accepted")
	}
}
