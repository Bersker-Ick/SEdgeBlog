package publishing

import (
	"context"
	"encoding/json"
	"sort"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

// ResolveTargets validates requested publication targets against the configured
// ones. A request that names none publishes to every configured target.
func ResolveTargets(requested, configured []string) ([]string, error) {
	if requested == nil {
		return append([]string{}, configured...), nil
	}
	known := map[string]bool{}
	for _, id := range configured {
		known[id] = true
	}
	for _, id := range requested {
		if !known[id] {
			return nil, apierr.New(400, "TARGET_UNKNOWN", "发布目标未配置")
		}
	}
	return requested, nil
}

// publicationRequest is the frozen identity of one publish attempt. Selection
// and target order are normalised so a reordered retry of the same operation
// still matches its original receipt.
func publicationRequest(operationID string, selections []Selection, targets []string, reason string) (string, error) {
	ordered := append([]Selection{}, selections...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].ID != ordered[j].ID {
			return ordered[i].ID < ordered[j].ID
		}
		return ordered[i].Revision < ordered[j].Revision
	})
	entries := make([]any, len(ordered))
	for i, selection := range ordered {
		entries[i] = Object{{Name: "id", Value: selection.ID}, {Name: "revision", Value: selection.Revision}}
	}
	sorted := append([]string{}, targets...)
	sort.Strings(sorted)
	names := make([]any, len(sorted))
	for i, name := range sorted {
		names[i] = name
	}
	return cryptox.LegacyJSONHash(Object{
		{Name: "operationId", Value: operationID},
		{Name: "selections", Value: entries},
		{Name: "targets", Value: names},
		{Name: "reason", Value: reason},
	})
}

func (s *Service) releaseReceipt(ctx context.Context, actor *security.Principal, operationID, digest string) (Object, bool, error) {
	row, e := s.DB.One(ctx, "SELECT request_hash,result FROM release_operations WHERE actor_id=? AND operation_id=?", actor.AccountID, operationID)
	if e != nil {
		return nil, false, e
	}
	if row == nil {
		return nil, false, nil
	}
	if row.String("request_hash") != digest {
		return nil, false, apierr.New(409, "OPERATION_CONFLICT", "同一次发布操作的内容已改变，请核对发布记录或使用新的操作号")
	}
	stored, e := decode([]byte(row.String("result")))
	if e != nil {
		return nil, false, e
	}
	return receiptView(stored, operationID), true, nil
}

func receiptView(queued Object, operationID string) Object {
	return set(set(queued, "operationId", operationID), "resolved", true)
}

// QueueAuthorizedPublication queues one publish request under the caller's own
// operation id. The release, its tasks and the operation receipt commit in a
// single transaction, so a lost response resolves to the same release instead of
// queueing a second one. Repeating an operation with different content is
// refused rather than overwriting the original receipt.
func (s *Service) QueueAuthorizedPublication(ctx context.Context, actor *security.Principal, configured []string, raw any) (Object, error) {
	input, e := contracts.ParseObject("PublicationSelectionInputSchema", raw)
	if e != nil {
		return nil, e
	}
	operationID := str(input, "operationId")
	var request struct {
		Selections []Selection `json:"selections"`
		Targets    []string    `json:"targets"`
		Reason     string      `json:"reason"`
	}
	if encoded, e := json.Marshal(input); e != nil {
		return nil, e
	} else if e = json.Unmarshal(encoded, &request); e != nil {
		return nil, e
	}
	targets, e := ResolveTargets(request.Targets, configured)
	if e != nil {
		return nil, e
	}
	// Authorization runs before any receipt lookup so an unauthorized caller
	// cannot learn whether an operation id exists.
	if _, e = s.Security.Authorize(ctx, actor, "content.publish", security.Resource{}); e != nil {
		return nil, e
	}
	digest, e := publicationRequest(operationID, request.Selections, targets, request.Reason)
	if e != nil {
		return nil, e
	}
	if prior, found, e := s.releaseReceipt(ctx, actor, operationID, digest); e != nil {
		return nil, e
	} else if found {
		return prior, nil
	}
	prepared := *s
	if s.Prepare != nil {
		// Executor-dependent parsing stays outside the write transaction, and the
		// receipt lookup above keeps a repeat from paying for it again.
		if ctx, e = s.Prepare(ctx, request.Selections); e != nil {
			return nil, e
		}
		prepared.Prepare = nil
	}
	var result Object
	err := s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.Security.Authorize(ctx, actor, "content.publish", security.Resource{}); e != nil {
			return e
		}
		// A concurrent retry may have committed while this request prepared.
		if prior, found, e := s.releaseReceipt(ctx, actor, operationID, digest); e != nil {
			return e
		} else if found {
			result = prior
			return nil
		}
		queued, e := prepared.QueueAuthorizedRelease(ctx, actor, request.Selections, targets, request.Reason)
		if e != nil {
			return e
		}
		stored, e := cryptox.EncodeLegacyJSON(queued)
		if e != nil {
			return e
		}
		// The receipt shares the publish transaction: a failure here rolls the
		// release back rather than leaving an unresolvable operation behind.
		if _, e = s.DB.Exec(ctx, "INSERT INTO release_operations VALUES(?,?,?,?,?)", actor.AccountID, operationID, digest, string(stored), database.Now()); e != nil {
			return e
		}
		result = receiptView(queued, operationID)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// PublicationOperation re-reads a publish receipt so a caller whose response was
// lost can find the original release. Reading re-authorizes the current session.
func (s *Service) PublicationOperation(ctx context.Context, actor *security.Principal, operationID string) (Object, error) {
	if operationID == "" {
		return nil, apierr.New(400, "OPERATION_REQUIRED", "缺少发布操作号")
	}
	if _, e := s.Security.Authorize(ctx, actor, "content.publish", security.Resource{}); e != nil {
		return nil, e
	}
	row, e := s.DB.One(ctx, "SELECT result FROM release_operations WHERE actor_id=? AND operation_id=?", actor.AccountID, operationID)
	if e != nil {
		return nil, e
	}
	if row == nil {
		return nil, apierr.New(404, "OPERATION_NOT_FOUND", "尚未找到这次发布的回执，请先核对发布记录，不要直接重新发布")
	}
	stored, e := decode([]byte(row.String("result")))
	if e != nil {
		return nil, e
	}
	return receiptView(stored, operationID), nil
}
