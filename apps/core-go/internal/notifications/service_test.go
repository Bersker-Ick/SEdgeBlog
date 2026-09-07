package notifications

import (
	"context"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"path/filepath"
	"testing"
	"time"
)

func TestSecurityDeliveryFinalityAndRedaction(t *testing.T) {
	ctx := context.Background()
	db, e := database.Open(filepath.Join(t.TempDir(), "test.db"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	calls := 0
	service := &Service{DB: db, SendMail: func(ctx context.Context, m Message) error {
		calls++
		if m.Text != "secret" || m.MessageID != "<security-event@sedgeblog.local>" {
			t.Fatal(m)
		}
		return errors.New("connection interrupted")
	}}
	_, e = db.Exec(ctx, "INSERT INTO security_mail_jobs VALUES('job','event','account','reader@example.com','subject','secret','queued',?,?,NULL)", database.Now(), database.Now())
	if e != nil {
		t.Fatal(e)
	}
	ran, e := service.RunSecurity(ctx, nil)
	if e != nil || !ran {
		t.Fatal(ran, e)
	}
	r, e := db.One(ctx, "SELECT * FROM security_mail_jobs WHERE id='job'")
	if e != nil || r.String("state") != "unknown" || r.String("body") != "" {
		t.Fatal(r, e)
	}
	ran, e = service.RunSecurity(ctx, nil)
	if e != nil || ran || calls != 1 {
		t.Fatal(ran, e, calls)
	}
	_, e = db.Exec(ctx, "INSERT INTO security_mail_jobs VALUES('crash','crashevent','account','reader@example.com','subject','secret','sending',?,?,NULL)", database.Now(), time.Now().UTC().Add(-3*time.Minute).Format("2006-01-02T15:04:05.000Z"))
	if e != nil {
		t.Fatal(e)
	}
	_, e = service.RunSecurity(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	r, e = db.One(ctx, "SELECT state,body FROM security_mail_jobs WHERE id='crash'")
	if e != nil || r.String("state") != "unknown" || r.String("body") != "" {
		t.Fatal(r, e)
	}
}
