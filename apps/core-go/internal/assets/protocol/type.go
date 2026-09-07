package protocol

import (
	"bytes"
	"errors"
	"strings"
)

type AssetType struct{ Kind, Extension, Canonical string }

var Types = map[string]struct {
	Kind       string
	Extensions []string
	Canonical  string
}{
	"image/jpeg": {"image", []string{"jpg", "jpeg"}, "image/jpeg"}, "image/png": {"image", []string{"png"}, "image/png"}, "image/gif": {"image", []string{"gif"}, "image/gif"}, "image/webp": {"image", []string{"webp"}, "image/webp"},
	"audio/mpeg": {"audio", []string{"mp3"}, "audio/mpeg"}, "audio/mp4": {"audio", []string{"m4a"}, "audio/mp4"}, "audio/x-m4a": {"audio", []string{"m4a"}, "audio/mp4"}, "audio/ogg": {"audio", []string{"ogg", "oga", "opus"}, "audio/ogg"},
	"video/mp4": {"video", []string{"mp4"}, "video/mp4"}, "video/webm": {"video", []string{"webm"}, "video/webm"}, "application/pdf": {"pdf", []string{"pdf"}, "application/pdf"},
}

func KindLimit(kind string) int64 {
	switch kind {
	case "image":
		return ImageLimit
	case "audio":
		return AudioLimit
	case "video":
		return VideoLimit
	case "pdf":
		return PDFLimit
	}
	return 0
}
func DeclaredType(name, mime string, size int64) (AssetType, error) {
	t, ok := Types[mime]
	pieces := strings.Split(name, ".")
	ext := strings.ToLower(pieces[len(pieces)-1])
	valid := false
	for _, v := range t.Extensions {
		if v == ext {
			valid = true
		}
	}
	if !ok || !valid {
		return AssetType{}, errors.New("type")
	}
	if size <= 0 || size > KindLimit(t.Kind) {
		return AssetType{}, errors.New("size")
	}
	return AssetType{t.Kind, ext, t.Canonical}, nil
}

// Signature uses only a bounded header. Full image decoding and media container
// inspection happen inside the isolated executors before any file is published.
func Signature(b []byte) (mime, ext string) {
	if len(b) > 8 && bytes.Equal(b[:8], []byte{137, 80, 78, 71, 13, 10, 26, 10}) {
		return "image/png", "png"
	}
	if len(b) > 3 && b[0] == 255 && b[1] == 216 && b[2] == 255 {
		return "image/jpeg", "jpg"
	}
	if len(b) > 6 && (string(b[:6]) == "GIF87a" || string(b[:6]) == "GIF89a") {
		return "image/gif", "gif"
	}
	if len(b) > 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP" {
		return "image/webp", "webp"
	}
	if len(b) >= 5 && string(b[:5]) == "%PDF-" {
		return "application/pdf", "pdf"
	}
	if len(b) >= 4 && string(b[:4]) == "OggS" {
		return "audio/ogg", "ogg"
	}
	if len(b) >= 3 && string(b[:3]) == "ID3" {
		return "audio/mpeg", "mp3"
	}
	if len(b) >= 2 && b[0] == 255 && b[1]&0xe0 == 0xe0 && b[1]&0x06 != 0 {
		return "audio/mpeg", "mp3"
	}
	if len(b) >= 12 && string(b[4:8]) == "ftyp" {
		brand := string(b[8:12])
		if brand == "M4A " || brand == "M4B " || brand == "F4A " || brand == "F4B " {
			return "audio/mp4", "m4a"
		}
		return "video/mp4", "mp4"
	}
	if len(b) >= 4 && bytes.Equal(b[:4], []byte{0x1a, 0x45, 0xdf, 0xa3}) && bytes.Contains(b, []byte("webm")) {
		return "video/webm", "webm"
	}
	return "", ""
}
