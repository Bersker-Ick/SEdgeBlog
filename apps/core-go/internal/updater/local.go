package updater

import (
	"context"
	"database/sql"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"net/url"
	"os"
)

func LocalActor(ctx context.Context, store *Store) (updateprotocol.Actor, error) {
	var a updateprotocol.Actor
	if os.Geteuid() != 0 {
		return a, errors.New("host owner actions require local root")
	}
	var g Generation
	if err := store.Read("active.json", &g); err != nil {
		return a, err
	}
	db, err := sql.Open("sqlite3", "file:"+url.PathEscape(g.Database)+"?mode=ro")
	if err != nil {
		return a, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, "SELECT a.id,p.security_version,p.permissions_version FROM account_ids a JOIN account_profiles p ON p.account_id=a.id JOIN admins u ON u.username=a.username WHERE p.role='owner' AND p.status='active' ORDER BY a.id")
	if err != nil {
		return a, err
	}
	defer rows.Close()
	if !rows.Next() {
		return a, errors.New("active owner missing")
	}
	if err = rows.Scan(&a.ID, &a.SecurityVersion, &a.PermissionsVersion); err != nil {
		return a, err
	}
	return a, nil
}
