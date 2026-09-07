package archiveio

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func makeZip(t *testing.T, names []string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "input.zip")
	f, e := os.Create(p)
	if e != nil {
		t.Fatal(e)
	}
	z := zip.NewWriter(f)
	for _, name := range names {
		header := &zip.FileHeader{Name: name, Method: zip.Store}
		header.SetMode(mode)
		w, e := z.CreateHeader(header)
		if e != nil {
			t.Fatal(e)
		}
		w.Write([]byte("contents"))
	}
	if e = z.Close(); e != nil {
		t.Fatal(e)
	}
	f.Close()
	return p
}
func TestArchiveStreamingAndIndependentVerification(t *testing.T) {
	p := makeZip(t, []string{"index.html", "文章/index.html", "_astro/app.js"}, 0600)
	out := filepath.Join(t.TempDir(), "artifact")
	files, e := ExtractZip(p, out, ArtifactLimits, true)
	if e != nil {
		t.Fatal(e)
	}
	if e = VerifyFiles(out, files, ArtifactLimits); e != nil {
		t.Fatal(e)
	}
	os.WriteFile(filepath.Join(out, "index.html"), []byte("changed"), 0600)
	if e = VerifyFiles(out, files, ArtifactLimits); e == nil {
		t.Fatal("accepted changed artifact")
	}
}
func TestRejectTraversalLinksAndDuplicatesWithoutPartialOutput(t *testing.T) {
	for _, names := range [][]string{{"../escape"}, {"/escape"}, {"a/../b"}, {"CON.txt"}, {"file", "file"}, {"a", "a/b"}} {
		p := makeZip(t, names, 0600)
		out := filepath.Join(t.TempDir(), "artifact")
		if _, e := ExtractZip(p, out, ArtifactLimits, true); e == nil {
			t.Fatalf("accepted %v", names)
		}
		if _, e := os.Stat(out); !os.IsNotExist(e) {
			t.Fatal("left partial directory")
		}
	}
	p := makeZip(t, []string{"link"}, os.ModeSymlink|0777)
	if _, e := ExtractZip(p, filepath.Join(t.TempDir(), "artifact"), ArtifactLimits, true); e == nil {
		t.Fatal("accepted symlink")
	}
}
func TestNeverOverwriteExistingOutput(t *testing.T) {
	p := makeZip(t, []string{"index.html"}, 0600)
	out := t.TempDir()
	os.WriteFile(filepath.Join(out, "retained"), []byte("keep"), 0600)
	if _, e := ExtractZip(p, out, ArtifactLimits, true); e == nil {
		t.Fatal("reused directory")
	}
	if b, e := os.ReadFile(filepath.Join(out, "retained")); e != nil || string(b) != "keep" {
		t.Fatal("deleted caller directory")
	}
}

func TestRejectZIPEnvelopeAndHeaderAmbiguity(t *testing.T) {
	originalPath := makeZip(t, []string{"a.txt"}, 0600)
	original, e := os.ReadFile(originalPath)
	if e != nil {
		t.Fatal(e)
	}
	central := bytes.Index(original, []byte{0x50, 0x4b, 0x01, 0x02})
	end := bytes.LastIndex(original, []byte{0x50, 0x4b, 0x05, 0x06})
	cases := map[string]func([]byte) []byte{
		"trailing":              func(b []byte) []byte { return append(b, 'x') },
		"split-disk":            func(b []byte) []byte { binary.LittleEndian.PutUint16(b[end+4:], 1); return b },
		"split-entry-disk":      func(b []byte) []byte { binary.LittleEndian.PutUint16(b[central+34:], 1); return b },
		"zip64-count":           func(b []byte) []byte { binary.LittleEndian.PutUint16(b[end+10:], 65535); return b },
		"zip64-offset":          func(b []byte) []byte { binary.LittleEndian.PutUint32(b[end+16:], 0xffffffff); return b },
		"central-gap":           func(b []byte) []byte { binary.LittleEndian.PutUint32(b[end+12:], 1); return b },
		"unsupported-flags":     func(b []byte) []byte { binary.LittleEndian.PutUint16(b[central+8:], 0x20); return b },
		"local-name-mismatch":   func(b []byte) []byte { b[30] = 'b'; return b },
		"local-method-mismatch": func(b []byte) []byte { binary.LittleEndian.PutUint16(b[8:], 8); return b },
		"prefix": func(b []byte) []byte {
			b = append([]byte("prefix"), b...)
			binary.LittleEndian.PutUint32(b[central+6+42:], 6)
			binary.LittleEndian.PutUint32(b[end+6+16:], uint32(central+6))
			return b
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "input.zip")
			os.WriteFile(path, mutate(append([]byte{}, original...)), 0600)
			out := filepath.Join(t.TempDir(), "out")
			if _, e := ExtractZip(path, out, ArtifactLimits, true); e == nil {
				t.Fatal("accepted ambiguous ZIP")
			}
			if _, e = os.Stat(out); !os.IsNotExist(e) {
				t.Fatal("invalid ZIP created output")
			}
		})
	}
}
func TestExplicitDirectoryCompatibilityAndCaseConflicts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "input.zip")
	file, e := os.Create(path)
	if e != nil {
		t.Fatal(e)
	}
	z := zip.NewWriter(file)
	z.Create("src/")
	w, _ := z.Create("src/theme.ts")
	w.Write([]byte("source"))
	z.Close()
	file.Close()
	out := filepath.Join(t.TempDir(), "out")
	files, e := ExtractZip(path, out, ThemeLimits, false)
	if e != nil || len(files) != 1 {
		t.Fatalf("valid explicit directory rejected %v", e)
	}
	for _, names := range [][]string{{"src/a.ts", "SRC/b.ts"}, {"A.txt", "a.txt"}, {"a", "a/b"}} {
		path = makeZip(t, names, 0600)
		if _, e = ExtractZip(path, filepath.Join(t.TempDir(), "out"), ThemeLimits, false); e == nil {
			t.Fatalf("accepted conflicting paths %v", names)
		}
	}
}
