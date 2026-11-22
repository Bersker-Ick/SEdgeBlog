package operations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"gopkg.in/yaml.v3"
)

type ImportOptions struct {
	InventoryPath, DBPath, ReportPath, AccountID string
	Apply                                        bool
	DB                                           *database.Store
}
type ImportRecord struct {
	Filename       string `json:"filename"`
	ID             string `json:"id,omitempty"`
	Status         string `json:"status"`
	ObservedPublic bool   `json:"observedPublic,omitempty"`
	Path           string `json:"path,omitempty"`
	Reason         string `json:"reason,omitempty"`
}
type ImportReport struct {
	At      string         `json:"at"`
	Mode    string         `json:"mode"`
	Records []ImportRecord `json:"records"`
	Blocked bool           `json:"blocked,omitempty"`
}
type inventoryRecord struct {
	Filename, SHA256, Format string
	// Kind is the normalised inventory kind; empty means the exporter carried no
	// signal and the record is treated as a post.
	Kind        string
	Metadata    *struct{ LegacyID, Title, Permalink string }
	PublicMatch *struct{ Title, Route, PublishedAt string }
}
type preparedImport struct {
	record      inventoryRecord
	bytes       []byte
	digest, key string
	input       Object
	// err carries a per-record problem found before the database is opened, so
	// one bad link URL does not abort the whole batch.
	err error
}

// importError surfaces a stable reason code in the private report.
type importError struct{ code string }

func (e importError) Error() string     { return e.code }
func (e importError) ErrorCode() string { return e.code }

// contentKind maps the inventory's content type onto the four kinds the
// migration supports. Unknown values are rejected rather than imported as posts.
func contentKind(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "post", "posts", "article":
		return "post", nil
	case "singlepage", "single-page", "page", "pages":
		return "page", nil
	case "link", "links":
		return "link", nil
	case "moment", "moments", "journal":
		return "moment", nil
	}
	return "", importError{"UNKNOWN_CONTENT_KIND"}
}

// contentFeatures fills what each kind requires. A friend link without a URL
// fails its own record: silently importing it as a plain post would lose it.
func contentFeatures(kind string, meta map[string]any) (Object, error) {
	if kind != "link" {
		return nil, nil
	}
	url, _ := meta["url"].(string)
	if url == "" {
		url, _ = meta["link"].(string)
	}
	if strings.TrimSpace(url) == "" {
		return nil, importError{"MISSING_LINK_URL"}
	}
	link := Object{{Name: "url", Value: strings.TrimSpace(url)}}
	if logo, _ := meta["logo"].(string); strings.HasPrefix(logo, "http://") || strings.HasPrefix(logo, "https://") {
		link = append(link, cryptox.Field{Name: "logo", Value: logo})
	}
	features := Object{{Name: "link", Value: link}}
	if summary, _ := meta["description"].(string); summary != "" {
		runes := []rune(summary)
		if len(runes) > 2000 {
			summary = string(runes[:2000])
		}
		features = append(features, cryptox.Field{Name: "summary", Value: summary})
	}
	return features, nil
}

var brokenTitle = regexp.MustCompile(`(?m)^title:\s*([^'"\r\n].*:\s*)$`)

func frontmatter(body string) (string, map[string]any, error) {
	normalized := body
	if !strings.HasPrefix(normalized, "---") {
		return body, map[string]any{}, nil
	}
	first := strings.IndexByte(normalized, '\n')
	if first < 0 {
		return body, map[string]any{}, nil
	}
	lang := strings.TrimSpace(strings.TrimPrefix(normalized[:first], "---"))
	if lang != "" && lang != "yaml" && lang != "yml" {
		return "", nil, errors.New("executable or unsupported frontmatter")
	}
	end := -1
	offset := first + 1
	for _, line := range strings.Split(normalized[offset:], "\n") {
		if strings.TrimSpace(line) == "---" {
			end = offset
			break
		}
		offset += len(line) + 1
	}
	if end < 0 {
		return body, map[string]any{}, nil
	}
	header := normalized[first+1 : end]
	var meta map[string]any
	e := yaml.Unmarshal([]byte(header), &meta)
	if e != nil {
		match := brokenTitle.FindStringSubmatch(header)
		if match == nil {
			return "", nil, errors.New("unrecognized frontmatter")
		}
		encoded, _ := json.Marshal(strings.TrimSpace(match[1]))
		header = strings.Replace(header, match[0], "title: "+string(encoded), 1)
		if yaml.Unmarshal([]byte(header), &meta) != nil {
			return "", nil, errors.New("unrecognized frontmatter")
		}
	}
	after := len(normalized)
	if lineEnd := strings.IndexByte(normalized[end:], '\n'); lineEnd >= 0 {
		after = end + lineEnd + 1
	}
	return normalized[after:], meta, nil
}
func listValue(v any) []any {
	out := []any{}
	switch v := v.(type) {
	case string:
		return []any{v}
	case []any:
		for _, item := range v {
			if item == nil {
				out = append(out, "null")
			} else {
				out = append(out, fmt.Sprint(item))
			}
		}
	}
	return out
}
func canonical(raw any) (string, error) {
	parsed, e := contracts.ParseObject("ContentInputSchema", raw)
	if e != nil {
		return "", e
	}
	clean := Object{}
	for _, f := range parsed {
		if f.Name != "baseRevision" {
			clean = append(clean, f)
		}
	}
	b, e := cryptox.EncodeLegacyJSON(clean)
	return string(b), e
}

// ImportHalo validates every source checksum before opening a writable database.
// It only creates/updates drafts and never changes selected publication revisions.
func ImportHalo(ctx context.Context, options ImportOptions) (report ImportReport, err error) {
	raw, e := os.ReadFile(options.InventoryPath)
	if e != nil {
		return report, e
	}
	var inventory struct {
		Source  string
		Records []inventoryRecord
	}
	if json.Unmarshal(raw, &inventory) != nil || inventory.Source == "" || inventory.Records == nil {
		return report, errors.New("invalid import inventory")
	}
	source, e := filepath.Abs(inventory.Source)
	if e != nil {
		return report, e
	}
	report = ImportReport{At: database.Now(), Mode: "dry-run", Records: []ImportRecord{}}
	if options.Apply {
		report.Mode = "draft-import"
	}
	prepared := []preparedImport{}
	keys, paths := map[string]bool{}, map[string]bool{}
	for _, record := range inventory.Records {
		if record.Filename == "" || filepath.Base(record.Filename) != record.Filename || strings.ContainsAny(record.Filename, "/\\") || (record.Format != "markdown" && record.Format != "html") {
			return report, errors.New("invalid source record")
		}
		bytes, e := os.ReadFile(filepath.Join(source, record.Filename))
		if e != nil {
			return report, e
		}
		digestBytes := sha256.Sum256(bytes)
		digest := hex.EncodeToString(digestBytes[:])
		if digest != record.SHA256 {
			return report, fmt.Errorf("source checksum changed: %s", record.Filename)
		}
		body, meta := string(bytes), map[string]any{}
		if record.Format == "markdown" {
			body, meta, e = frontmatter(body)
			if e != nil {
				return report, e
			}
		}
		key := "halo:" + record.Filename
		title := strings.TrimSuffix(strings.TrimSuffix(record.Filename, ".md"), ".html")
		path := "/drafts/" + digest[:16]
		var published any
		if record.Metadata != nil {
			if record.Metadata.LegacyID != "" {
				key = "halo:" + record.Metadata.LegacyID
			}
			if record.Metadata.Title != "" {
				title = record.Metadata.Title
			}
			if record.Metadata.Permalink != "" {
				path = record.Metadata.Permalink
			}
		}
		if record.PublicMatch != nil {
			if record.PublicMatch.Title != "" {
				title = record.PublicMatch.Title
			}
			if record.PublicMatch.Route != "" {
				path = record.PublicMatch.Route
			}
			if record.PublicMatch.PublishedAt != "" {
				at, e := time.Parse(time.RFC3339Nano, record.PublicMatch.PublishedAt)
				if e != nil {
					return report, errors.New("invalid public publication date")
				}
				published = at.UTC().Format("2006-01-02T15:04:05.000Z")
			}
		}
		if keys[key] {
			return report, errors.New("duplicate source identity")
		}
		keys[key] = true
		cover, _ := meta["cover"].(string)
		kind, e := contentKind(record.Kind)
		if e != nil {
			prepared = append(prepared, preparedImport{record: record, bytes: bytes, digest: digest, key: key, err: e})
			continue
		}
		features, e := contentFeatures(kind, meta)
		if e != nil {
			prepared = append(prepared, preparedImport{record: record, bytes: bytes, digest: digest, key: key, err: e})
			continue
		}
		payload := map[string]any{"title": title, "path": path, "kind": kind, "format": record.Format, "body": body, "excerpt": "", "tags": listValue(meta["tags"]), "categories": listValue(meta["categories"]), "cover": cover, "publishedAt": published, "commentEnabled": true, "license": "CC BY-NC-SA 4.0"}
		if features != nil {
			payload["features"] = features
		}
		input, e := contracts.ParseObject("ContentInputSchema", payload)
		if e != nil {
			prepared = append(prepared, preparedImport{record: record, bytes: bytes, digest: digest, key: key, err: importError{"INVALID_CONTENT"}})
			continue
		}
		if paths[str(input, "path")] {
			return report, errors.New("duplicate target path")
		}
		paths[str(input, "path")] = true
		prepared = append(prepared, preparedImport{record: record, bytes: bytes, digest: digest, key: key, input: input})
	}
	// Source errors above deliberately do not produce a partial import report.
	reportPath := options.ReportPath
	if reportPath == "" {
		reportPath = ".local/migration/import-report.json"
	}
	defer func() {
		if e := os.MkdirAll(filepath.Dir(reportPath), 0700); e != nil {
			if err == nil {
				err = e
			}
			return
		}
		b, e := json.MarshalIndent(report, "", "  ")
		if e == nil {
			e = os.WriteFile(reportPath, b, 0600)
		}
		if err == nil {
			err = e
		}
	}()
	db := options.DB
	if db == nil {
		path := options.DBPath
		if path == "" {
			path = ".local/data/blog.sqlite"
		}
		path, e = filepath.Abs(path)
		if e != nil {
			return report, e
		}
		if options.Apply {
			db, e = database.Open(path, database.Options{})
			if e != nil {
				return report, e
			}
			defer db.Close()
		} else {
			if _, e = os.Stat(path); e == nil {
				u := database.FileURL(path)
				conn, e := sql.Open("sqlite3", u.String()+"?mode=ro&_query_only=1")
				if e != nil {
					return report, e
				}
				defer conn.Close()
				if e = conn.PingContext(ctx); e != nil {
					return report, e
				}
				db = &database.Store{Read: conn, Path: path}
			} else if !os.IsNotExist(e) {
				return report, e
			}
		}
	}
	for _, item := range prepared {
		evaluate := func(ctx context.Context) (ImportRecord, error) {
			row := ImportRecord{Filename: item.record.Filename, ObservedPublic: item.record.PublicMatch != nil, Path: str(item.input, "path")}
			if item.err != nil {
				return row, item.err
			}
			var existing database.Row
			var e error
			if db != nil {
				existing, e = db.One(ctx, "SELECT * FROM contents WHERE source_key=?", item.key)
				if e != nil {
					return row, e
				}
			}
			if existing != nil {
				row.ID = existing.String("id")
				if existing.String("source_hash") == item.digest && existing.Int("import_revision") > 0 {
					prior, e := db.One(ctx, "SELECT value FROM revisions WHERE content_id=? AND revision=?", existing.String("id"), existing.Int("import_revision"))
					if e != nil {
						return row, e
					}
					if prior != nil {
						priorValue, e := contracts.DecodeJSON([]byte(prior.String("value")))
						if e != nil {
							return row, e
						}
						before, e := canonical(priorValue)
						if e != nil {
							return row, e
						}
						after, e := canonical(item.input)
						if e != nil {
							return row, e
						}
						if before == after {
							row.Status = "unchanged"
							return row, nil
						}
					}
				}
				if existing.Int("revision") != existing.Int("import_revision") {
					row.Status = "conflict-local-edits"
					return row, nil
				}
			}
			if db != nil {
				occupied, e := db.One(ctx, "SELECT id FROM contents WHERE path=? AND id!=?", row.Path, row.ID)
				if e != nil {
					return row, e
				}
				if occupied != nil || (existing != nil && existing["selected_revision"] != nil && row.Path != existing.String("path")) {
					row.Status = "conflict-path"
					return row, nil
				}
			}
			if !options.Apply {
				row.Status = "ready"
				if existing != nil {
					row.Status = "ready-update"
				}
				return row, nil
			}
			input := item.input
			if existing != nil {
				input = set(input, "baseRevision", existing.Int("revision"))
			}
			saved, e := (&content.Service{DB: db, Parse: contracts.ParseObject}).Save(ctx, input, row.ID, options.AccountID)
			if e != nil {
				return row, e
			}
			if _, e = db.Exec(ctx, "INSERT OR REPLACE INTO import_sources VALUES(?,?,?,?,?)", item.key, item.record.Filename, item.digest, item.bytes, database.Now()); e != nil {
				return row, e
			}
			if _, e = db.Exec(ctx, "UPDATE contents SET source_key=?,source_hash=?,import_revision=? WHERE id=?", item.key, item.digest, saved.Revision, saved.ID); e != nil {
				return row, e
			}
			row.ID = saved.ID
			row.Status = "draft-imported"
			if existing != nil {
				row.Status = "draft-updated"
			}
			return row, nil
		}
		var row ImportRecord
		if options.Apply {
			e = db.Tx(ctx, func(ctx context.Context) error { var e error; row, e = evaluate(ctx); return e })
		} else {
			row, e = evaluate(ctx)
		}
		if e != nil {
			row = ImportRecord{Filename: item.record.Filename, Status: "failed", Reason: "IMPORT_FAILED"}
			var coded interface{ ErrorCode() string }
			if errors.As(e, &coded) {
				row.Reason = coded.ErrorCode()
			}
			report.Blocked = true
		}
		if strings.HasPrefix(row.Status, "conflict-") {
			report.Blocked = true
		}
		report.Records = append(report.Records, row)
	}
	return report, nil
}
