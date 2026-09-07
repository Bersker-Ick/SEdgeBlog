package archiveio

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"sort"
	"strings"
	"unicode/utf8"
)

// validateZIPMetadata checks the classic ZIP envelope and all central/local
// headers before any inflation or filesystem writes. archive/zip deliberately
// accepts self-extracting prefixes and trailing data; our frozen format does not.
func validateZIPMetadata(input io.ReaderAt, size int64, limits Limits, artifact bool) error {
	bad := errors.New("invalid or unsupported ZIP metadata")
	read := func(offset, length int64) ([]byte, error) {
		if offset < 0 || length < 0 || length > 196608 || offset > size-length {
			return nil, bad
		}
		b := make([]byte, length)
		if _, e := input.ReadAt(b, offset); e != nil {
			return nil, bad
		}
		return b, nil
	}
	u16 := func(b []byte, n int) uint16 { return binary.LittleEndian.Uint16(b[n : n+2]) }
	u32 := func(b []byte, n int) uint32 { return binary.LittleEndian.Uint32(b[n : n+4]) }
	if size < 22 || size > limits.Archive {
		return bad
	}
	start := size - 65557
	if start < 0 {
		start = 0
	}
	tail, e := read(start, size-start)
	if e != nil {
		return e
	}
	end := int64(-1)
	var trailer []byte
	for i := len(tail) - 22; i >= 0; i-- {
		if u32(tail, i) == 0x06054b50 && i+22+int(u16(tail, i+20)) == len(tail) {
			end = start + int64(i)
			trailer = tail[i:]
			break
		}
	}
	if end < 0 {
		return bad
	}
	count := u16(trailer, 10)
	centralSize, central := u32(trailer, 12), u32(trailer, 16)
	if u16(trailer, 4) != 0 || u16(trailer, 6) != 0 || u16(trailer, 8) != count || count == 65535 || central == 0xffffffff || centralSize == 0xffffffff || int64(central)+int64(centralSize) != end || count == 0 || int(count) > limits.Count {
		return bad
	}
	cursor := int64(central)
	seen := map[string]bool{}
	casing := map[string]string{}
	fileNames := map[string]bool{}
	names := []string{}
	ranges := make([][2]int64, 0, int(count))
	total := int64(0)
	for i := 0; i < int(count); i++ {
		if cursor+46 > end {
			return bad
		}
		header, e := read(cursor, 46)
		if e != nil || u32(header, 0) != 0x02014b50 {
			return bad
		}
		flags, method := u16(header, 8), u16(header, 10)
		crc, compressed, expanded := u32(header, 16), u32(header, 20), u32(header, 24)
		length, extra, comment := int64(u16(header, 28)), int64(u16(header, 30)), int64(u16(header, 32))
		offset := int64(u32(header, 42))
		attributes := u32(header, 38)
		typ := (attributes >> 16) & 0xf000
		if cursor+46+length+extra+comment > end || u16(header, 34) != 0 || flags & ^uint16(0x0808) != 0 || (method != 0 && method != 8) || offset == 0xffffffff || compressed == 0xffffffff || expanded == 0xffffffff {
			return bad
		}
		rawName, e := read(cursor+46, length)
		if e != nil || !utf8.Valid(rawName) {
			return bad
		}
		raw := string(rawName)
		directory := strings.HasSuffix(raw, "/")
		name := strings.TrimSuffix(raw, "/")
		if e = SafePath(name, artifact); e != nil {
			return e
		}
		parts := strings.Split(name, "/")
		for n := 1; n <= len(parts); n++ {
			prefix := strings.Join(parts[:n], "/")
			folded := strings.ToLower(prefix)
			if prior, ok := casing[folded]; ok && prior != prefix {
				return errors.New("archive path casing conflict")
			}
			casing[folded] = prefix
		}
		expectedType := uint32(0x8000)
		if directory {
			expectedType = 0x4000
		}
		if typ != 0 && typ != expectedType || attributes&0x10 != 0 && !directory {
			return bad
		}
		folded := strings.ToLower(name)
		if seen[folded] {
			return errors.New("duplicate archive path")
		}
		seen[folded] = true
		names = append(names, folded)
		if !directory {
			fileNames[folded] = true
		}
		denominator := compressed
		if denominator == 0 {
			denominator = 1
		}
		if int64(expanded) > limits.File || total+int64(expanded) > limits.Expanded || (expanded > 1024 && float64(expanded)/float64(denominator) > limits.Ratio) {
			return errors.New("archive expansion limit")
		}
		total += int64(expanded)
		if directory && (expanded != 0 || compressed != 0) {
			return bad
		}
		if offset+30 > int64(central) {
			return bad
		}
		local, e := read(offset, 30)
		if e != nil || u32(local, 0) != 0x04034b50 {
			return bad
		}
		localLength, localExtra := int64(u16(local, 26)), int64(u16(local, 28))
		dataOffset := offset + 30 + localLength + localExtra
		if dataOffset+int64(compressed) > int64(central) || u16(local, 6) != flags || u16(local, 8) != method {
			return bad
		}
		localName, e := read(offset+30, localLength)
		if e != nil || !bytes.Equal(rawName, localName) {
			return bad
		}
		if flags&8 == 0 && (u32(local, 14) != crc || u32(local, 18) != compressed || u32(local, 22) != expanded) {
			return bad
		}
		ranges = append(ranges, [2]int64{offset, dataOffset + int64(compressed)})
		cursor += 46 + length + extra + comment
	}
	if cursor != end {
		return bad
	}
	sort.Slice(ranges, func(i, j int) bool { return ranges[i][0] < ranges[j][0] })
	if ranges[0][0] != 0 {
		return errors.New("archive prefix data rejected")
	}
	for i := 1; i < len(ranges); i++ {
		if ranges[i][0] < ranges[i-1][1] {
			return errors.New("overlapping ZIP entries")
		}
	}
	for _, name := range names {
		parts := strings.Split(name, "/")
		for i := 1; i < len(parts); i++ {
			if fileNames[strings.Join(parts[:i], "/")] {
				return errors.New("archive file directory conflict")
			}
		}
	}
	return nil
}
