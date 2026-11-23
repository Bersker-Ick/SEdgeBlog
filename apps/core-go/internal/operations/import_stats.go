package operations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

const (
	statsMaxFileBytes = 1 << 20
	statsMaxSubjects  = 5000
	statsMaxCount     = 1_000_000_000
)

// StatsOptions mirrors the importer: dry run by default, --apply to write,
// --clear to remove the baseline in the same transaction.
type StatsOptions struct {
	FilePath   string
	DBPath     string
	ReportPath string
	Apply      bool
	Clear      bool
	DB         *database.Store
}

type StatsRecord struct {
	ID     string `json:"id"`
	Views  int64  `json:"views"`
	Likes  int64  `json:"likes"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

type StatsTotals struct {
	Subjects int   `json:"subjects"`
	Views    int64 `json:"views"`
	Likes    int64 `json:"likes"`
	Written  int   `json:"written"`
}

type StatsReport struct {
	At      string        `json:"at"`
	Mode    string        `json:"mode"`
	Source  string        `json:"source,omitempty"`
	Totals  StatsTotals   `json:"totals"`
	Cleared int           `json:"cleared"`
	Records []StatsRecord `json:"records"`
}

type statsSubject struct {
	ID    string `json:"id"`
	Views int64  `json:"views"`
	Likes int64  `json:"likes"`
}

type statsInput struct {
	Source   string         `json:"source"`
	Subjects []statsSubject `json:"subjects"`
}

var subjectID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// readStatsFile rejects unknown fields on purpose: a typo such as "view" would
// otherwise write zero and quietly erase a real number.
func readStatsFile(path string) (statsInput, error) {
	var input statsInput
	info, err := os.Stat(path)
	if err != nil {
		return input, errors.New("无法读取计数文件")
	}
	if info.Size() > statsMaxFileBytes {
		return input, errors.New("计数文件过大")
	}
	file, err := os.Open(path)
	if err != nil {
		return input, errors.New("无法读取计数文件")
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&input); err != nil {
		return input, fmt.Errorf("计数文件格式无效: %w", err)
	}
	if len(input.Subjects) > statsMaxSubjects {
		return input, errors.New("计数条目过多")
	}
	return input, nil
}

func statsTableReady(ctx context.Context, db *database.Store) bool {
	if db == nil {
		return false
	}
	_, err := db.One(ctx, "SELECT 1 FROM legacy_stats LIMIT 1")
	return err == nil
}

// ImportStats writes the legacy counters that the old site exported as totals.
// It never touches content, revisions or releases: the numbers only feed the
// public snapshot on top of the counted rows.
func ImportStats(ctx context.Context, options StatsOptions) (report StatsReport, err error) {
	report = StatsReport{At: database.Now(), Mode: "dry-run", Records: []StatsRecord{}}
	if options.Apply {
		report.Mode = "applied"
	}
	if options.FilePath == "" && !options.Clear {
		return report, errors.New("需要 --file 或 --clear")
	}
	var input statsInput
	if options.FilePath != "" {
		input, err = readStatsFile(options.FilePath)
		if err != nil {
			return report, err
		}
		report.Source = input.Source
	}
	seen := map[string]bool{}
	for _, subject := range input.Subjects {
		id := strings.ToLower(strings.TrimSpace(subject.ID))
		if !subjectID.MatchString(id) {
			return report, fmt.Errorf("计数条目 id 无效: %q", subject.ID)
		}
		if seen[id] {
			return report, fmt.Errorf("计数条目 id 重复: %s", id)
		}
		seen[id] = true
		if subject.Views < 0 || subject.Likes < 0 {
			return report, fmt.Errorf("计数不能为负: %s", id)
		}
		if subject.Views > statsMaxCount || subject.Likes > statsMaxCount {
			return report, fmt.Errorf("计数超出上限: %s", id)
		}
	}

	reportPath := options.ReportPath
	if reportPath == "" {
		reportPath = ".local/migration/import-stats-report.json"
	}
	defer func() {
		if e := os.MkdirAll(filepath.Dir(reportPath), 0700); e != nil {
			if err == nil {
				err = e
			}
			return
		}
		encoded, e := json.MarshalIndent(report, "", "  ")
		if e == nil {
			e = os.WriteFile(reportPath, encoded, 0600)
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
		path, err = filepath.Abs(path)
		if err != nil {
			return report, err
		}
		// Both modes require an existing database. Creating one from a typo in
		// --db would look like success while the real counts stayed behind.
		if _, e := os.Stat(path); e != nil {
			return report, errors.New("数据库不存在，无法核对计数归属")
		}
		if options.Apply {
			db, err = database.Open(path, database.Options{})
			if err != nil {
				return report, err
			}
			defer db.Close()
		} else {
			url := database.FileURL(path)
			conn, e := sql.Open("sqlite3", url.String()+"?mode=ro&_query_only=1")
			if e != nil {
				return report, e
			}
			defer conn.Close()
			if e = conn.PingContext(ctx); e != nil {
				return report, e
			}
			db = &database.Store{Read: conn, Path: path}
		}
	}

	existing := map[string]bool{}
	rows, err := db.Query(ctx, "SELECT id FROM contents")
	if err != nil {
		return report, err
	}
	for _, row := range rows {
		existing[row.String("id")] = true
	}

	for _, subject := range input.Subjects {
		id := strings.ToLower(strings.TrimSpace(subject.ID))
		record := StatsRecord{ID: id, Views: subject.Views, Likes: subject.Likes, Status: "ready"}
		if !existing[id] {
			record.Status = "unknown-subject"
			record.Reason = "内容库里没有这个 id"
		}
		report.Records = append(report.Records, record)
		report.Totals.Subjects++
		report.Totals.Views += subject.Views
		report.Totals.Likes += subject.Likes
	}

	if options.Apply {
		ready := make([]int, 0, len(report.Records))
		for i := range report.Records {
			if report.Records[i].Status == "ready" {
				ready = append(ready, i)
			}
		}
		cleared := 0
		err = db.Tx(ctx, func(ctx context.Context) error {
			if options.Clear {
				change, e := db.Exec(ctx, "DELETE FROM legacy_stats")
				if e != nil {
					return e
				}
				if n, e := change.RowsAffected(); e == nil {
					cleared = int(n)
				}
			}
			for _, i := range ready {
				record := report.Records[i]
				if _, e := db.Exec(ctx, `INSERT INTO legacy_stats(subject_id,views,likes,updated_at) VALUES(?,?,?,?)
ON CONFLICT(subject_id) DO UPDATE SET views=excluded.views,likes=excluded.likes,updated_at=excluded.updated_at`,
					record.ID, record.Views, record.Likes, database.Now()); e != nil {
					return e
				}
			}
			return nil
		})
		if err != nil {
			return report, err
		}
		// Statuses flip only after the transaction commits: a rollback must not
		// leave a report claiming rows were written.
		for _, i := range ready {
			report.Records[i].Status = "written"
		}
		report.Totals.Written = len(ready)
		report.Cleared = cleared
		return report, nil
	}
	if options.Clear && statsTableReady(ctx, db) {
		// The dry run still reports how many rows --clear would remove.
		row, e := db.One(ctx, "SELECT count(*) n FROM legacy_stats")
		if e != nil {
			return report, e
		}
		report.Cleared = int(row.Int("n"))
	}
	return report, nil
}
