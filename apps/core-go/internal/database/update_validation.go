package database

import (
	"context"
	"errors"
)

// ValidateUpdateData checks cross-table invariants which are not expressible by
// historical SQLite foreign keys. It performs no repair or content rewriting.
func (s *Store) ValidateUpdateData(ctx context.Context) error {
	for _, q := range []string{
		"SELECT count(*) n FROM contents c WHERE NOT EXISTS(SELECT 1 FROM revisions r WHERE r.content_id=c.id AND r.revision=c.revision) OR (c.selected_revision IS NOT NULL AND NOT EXISTS(SELECT 1 FROM revisions r WHERE r.content_id=c.id AND r.revision=c.selected_revision))",
		"SELECT count(*) n FROM theme_previews p WHERE NOT EXISTS(SELECT 1 FROM theme_configs c WHERE c.package_digest=p.package_digest AND c.revision=p.config_revision)",
		"SELECT count(*) n FROM sessions s WHERE NOT EXISTS(SELECT 1 FROM admins a WHERE a.username=s.username)",
		"SELECT count(*) n FROM comments c JOIN comments p ON p.id=c.parent_id WHERE p.subject_id<>c.subject_id",
	} {
		r, e := s.One(ctx, q)
		if e != nil {
			return e
		}
		if r.Int("n") != 0 {
			return errors.New("candidate domain references are inconsistent")
		}
	}
	return nil
}
