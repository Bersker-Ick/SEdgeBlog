package security

import "context"

// ValidateUpdateKeyMaterial only decrypts for validation, never rotates factors
// or performs backup-restore session invalidation during a normal upgrade.
func (s *Service) ValidateUpdateKeyMaterial(ctx context.Context) error {
	rows, e := s.db.Query(ctx, "SELECT account_id,encrypted_secret,key_id FROM account_totp")
	if e != nil {
		return e
	}
	for _, r := range rows {
		if _, e = s.openSecret(ctx, r.String("account_id"), "totp", r.String("encrypted_secret"), r.String("key_id")); e != nil {
			return e
		}
	}
	return nil
}
