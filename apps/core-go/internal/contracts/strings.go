package contracts

import (
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
)

// The standard JSON decoder replaces unpaired UTF-16 surrogates. Preserve them
// explicitly for JS-compatible hashing of historical bodies and metadata.
func jsonString(raw []byte, fallback string) any {
	start := strings.IndexByte(string(raw), '"')
	if start < 0 {
		return fallback
	}
	raw = raw[start+1:]
	units := []uint16{}
	for i := 0; i < len(raw); {
		if raw[i] == '"' {
			break
		}
		if raw[i] == '\\' {
			i++
			if i >= len(raw) {
				return fallback
			}
			switch raw[i] {
			case 'u':
				if i+4 >= len(raw) {
					return fallback
				}
				n, e := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
				if e != nil {
					return fallback
				}
				units = append(units, uint16(n))
				i += 5
				continue
			case 'b':
				units = append(units, 8)
			case 'f':
				units = append(units, 12)
			case 'n':
				units = append(units, 10)
			case 'r':
				units = append(units, 13)
			case 't':
				units = append(units, 9)
			default:
				units = append(units, uint16(raw[i]))
			}
			i++
			continue
		}
		r, size := utf8.DecodeRune(raw[i:])
		units = append(units, utf16.Encode([]rune{r})...)
		i += size
	}
	return fromUnits(units)
}
func fromUnits(units []uint16) any {
	for i := 0; i < len(units); i++ {
		u := units[i]
		if u >= 0xd800 && u <= 0xdbff {
			if i+1 >= len(units) || units[i+1] < 0xdc00 || units[i+1] > 0xdfff {
				return cryptox.JSString(units)
			}
			i++
		} else if u >= 0xdc00 && u <= 0xdfff {
			return cryptox.JSString(units)
		}
	}
	return string(utf16.Decode(units))
}
func stringValue(v any) (string, bool) {
	switch s := v.(type) {
	case string:
		return s, true
	case cryptox.JSString:
		return string(utf16.Decode(s)), true
	}
	return "", false
}
func stringLength(v any) (int, bool) {
	switch s := v.(type) {
	case string:
		return utf8.RuneCountInString(s), true
	case cryptox.JSString:
		n := len(s)
		for i := 0; i+1 < len(s); i++ {
			if s[i] >= 0xd800 && s[i] <= 0xdbff && s[i+1] >= 0xdc00 && s[i+1] <= 0xdfff {
				n--
				i++
			}
		}
		return n, true
	}
	return 0, false
}
func stringTransform(v any, name string) any {
	s, ok := v.(cryptox.JSString)
	if !ok {
		value, _ := stringValue(v)
		if name == "trim" {
			return jsTrim(value)
		}
		return strings.ToLower(value)
	}
	units := append([]uint16{}, s...)
	if name == "trim" {
		for len(units) > 0 && jsTrim(string(rune(units[0]))) == "" {
			units = units[1:]
		}
		for len(units) > 0 && jsTrim(string(rune(units[len(units)-1]))) == "" {
			units = units[:len(units)-1]
		}
		return fromUnits(units)
	}
	out := []uint16{}
	for i := 0; i < len(units); i++ {
		u := units[i]
		if u >= 0xd800 && u <= 0xdfff {
			if u <= 0xdbff && i+1 < len(units) && units[i+1] >= 0xdc00 && units[i+1] <= 0xdfff {
				r := utf16.DecodeRune(rune(u), rune(units[i+1]))
				out = append(out, utf16.Encode([]rune(strings.ToLower(string(r))))...)
				i++
			} else {
				out = append(out, u)
			}
		} else {
			out = append(out, utf16.Encode([]rune(strings.ToLower(string(rune(u)))))...)
		}
	}
	return fromUnits(out)
}
