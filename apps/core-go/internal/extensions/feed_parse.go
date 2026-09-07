package extensions

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

type FeedEntry struct {
	ID          string `json:"id"`
	SourceID    string `json:"sourceId"`
	SourceTitle string `json:"sourceTitle"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	Excerpt     string `json:"excerpt"`
	PublishedAt string `json:"publishedAt"`
}
type xmlNode struct {
	name     string
	attrs    map[string]string
	text     string
	children []*xmlNode
}

func (n *xmlNode) child(name string) *xmlNode {
	for _, c := range n.children {
		if c.name == name {
			return c
		}
	}
	return nil
}
func (n *xmlNode) value(name string) string {
	if c := n.child(name); c != nil {
		return strings.TrimSpace(c.text)
	}
	return ""
}
func digest(v string) string { h := sha256.Sum256([]byte(v)); return hex.EncodeToString(h[:]) }

var tags = regexp.MustCompile(`<[^>]*>`)
var spaces = regexp.MustCompile(`\s+`)

func plain(v string, max int) string {
	v = strings.TrimSpace(spaces.ReplaceAllString(tags.ReplaceAllString(v, " "), " "))
	units := utf16.Encode([]rune(v))
	if len(units) > max {
		v = string(utf16.Decode(units[:max]))
	}
	return v
}
func entryURL(value, base string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	b, e := url.Parse(base)
	if e != nil {
		return ""
	}
	u, e := url.Parse(strings.TrimSpace(value))
	if e != nil {
		return ""
	}
	u = b.ResolveReference(u)
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return ""
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String()
}
func ParseFeed(input, sourceID, sourceTitle, sourceURL string) ([]FeedEntry, error) {
	invalid := func() error { return apierr.New(502, "FEED_INVALID", "订阅源不是有效的 RSS 或 Atom") }
	if len(input) > 2*1024*1024 || regexp.MustCompile(`(?i)<!DOCTYPE|<!ENTITY`).MatchString(input) {
		return nil, invalid()
	}
	decoder := xml.NewDecoder(strings.NewReader(input))
	root := &xmlNode{}
	stack := []*xmlNode{root}
	nodes := 0
	for {
		token, e := decoder.Token()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, invalid()
		}
		switch token := token.(type) {
		case xml.StartElement:
			nodes++
			if nodes > 100000 || len(stack) > 128 {
				return nil, invalid()
			}
			n := &xmlNode{name: token.Name.Local, attrs: map[string]string{}}
			for _, a := range token.Attr {
				n.attrs[a.Name.Local] = a.Value
			}
			parent := stack[len(stack)-1]
			parent.children = append(parent.children, n)
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) < 2 {
				return nil, invalid()
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			stack[len(stack)-1].text += string(token)
		}
	}
	if len(root.children) != 1 || len(stack) != 1 {
		return nil, invalid()
	}
	doc := root.children[0]
	var raw []*xmlNode
	switch doc.name {
	case "rss":
		channel := doc.child("channel")
		if channel != nil {
			raw = channel.children
		}
	case "feed", "RDF":
		raw = doc.children
	default:
		return nil, apierr.New(502, "FEED_INVALID", "未找到 RSS 或 Atom 条目")
	}
	entries := []FeedEntry{}
	seen := map[string]bool{}
	count := 0
	for _, item := range raw {
		if item.name != "item" && item.name != "entry" {
			continue
		}
		count++
		if count > 500 {
			break
		}
		link := ""
		for _, child := range item.children {
			if child.name == "link" && (child.attrs["rel"] == "" || child.attrs["rel"] == "alternate") {
				link = child.attrs["href"]
				if link == "" {
					link = strings.TrimSpace(child.text)
				}
				break
			}
		}
		target, title := entryURL(link, sourceURL), plain(item.value("title"), 300)
		if target == "" || title == "" {
			continue
		}
		external := item.value("guid")
		if external == "" {
			external = item.value("id")
		}
		if external == "" {
			external = target
		}
		id := digest(sourceID + "\n" + external)
		if seen[id] {
			continue
		}
		seen[id] = true
		date := item.value("pubDate")
		for _, key := range []string{"published", "updated", "date"} {
			if date == "" {
				date = item.value(key)
			}
		}
		published := database.Now()
		for _, layout := range []string{time.RFC3339Nano, time.RFC1123Z, time.RFC1123, time.RFC822Z, time.RFC822, "Mon, 2 Jan 2006 15:04:05 -0700", "2006-01-02", "2006-01-02 15:04:05"} {
			t, e := time.Parse(layout, date)
			if e == nil {
				if !t.After(time.Now()) {
					published = t.UTC().Format("2006-01-02T15:04:05.000Z")
				}
				break
			}
		}
		excerpt := item.value("description")
		if item.child("description") == nil {
			excerpt = item.value("summary")
		}
		entries = append(entries, FeedEntry{id, sourceID, sourceTitle, title, target, plain(excerpt, 500), published})
	}
	return entries, nil
}
