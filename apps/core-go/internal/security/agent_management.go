package security

import (
	"context"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

// AgentChangeRole shares account revocation/audit rules with browser changes.
// Owner transfer and password/MFA changes are deliberately not machine actions.
func (s *Service) AgentChangeRole(ctx context.Context, p *Principal, id, role string, baseVersion int64) (any, error) {
	var result any
	err := s.db.Tx(ctx, func(ctx context.Context) error {
		actor, err := s.Authorize(ctx, p, "team.manage", Resource{})
		if err != nil {
			return err
		}
		if err = s.RequireStepUp(ctx, actor); err != nil {
			return err
		}
		if role != "admin" && role != "editor" && role != "author" {
			return failure(400, "VALIDATION", "请选择管理员、编辑或作者")
		}
		target, err := s.targetAccount(ctx, id, false)
		if err != nil {
			return err
		}
		if target.String("role") == "owner" {
			return failure(403, "OWNER_TRANSFER_REQUIRED", "所有者变更需要本人转让流程")
		}
		if err = manageTarget(actor, target.String("role"), role); err != nil {
			return err
		}
		if target.Int("permissions_version") != baseVersion {
			return failure(409, "ACCOUNT_CHANGED", "账号权限已改变，请重新准备")
		}
		if _, err = s.db.Exec(ctx, "UPDATE account_profiles SET role=? WHERE account_id=?", role, id); err != nil {
			return err
		}
		if err = s.revokeAccount(ctx, id, target.String("username"), false); err != nil {
			return err
		}
		if err = s.audit(ctx, "account.role", id); err != nil {
			return err
		}
		result = map[string]any{"id": id, "role": role, "permissionsVersion": baseVersion + 1, "updatedAt": database.Now()}
		return nil
	})
	return result, err
}
