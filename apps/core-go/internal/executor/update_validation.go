package executor

import "context"

func (m *Manager) VerifyBindings(ctx context.Context) (map[string]string, error) {
	out := map[string]string{}
	for kind, b := range m.Bindings {
		if _, e := m.bindingForEnqueue(ctx, kind, b); e != nil {
			return nil, e
		}
		out[kind] = b.ExecutorDigest
	}
	return out, nil
}
