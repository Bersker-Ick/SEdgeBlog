package assets

import (
	"context"
	"errors"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
)

// FrozenMediaExecutor selects an operator-retained image recipe without
// changing the public execution kind, controller, epoch, or durable task store.
// The manager persists these limits and digests on the newly linked task.
type FrozenMediaExecutor struct {
	Manager *executor.Manager
	Binding executor.TemplateBinding
}

func (e FrozenMediaExecutor) Enqueue(ctx context.Context, kind, input string) (string, error) {
	return e.EnqueueLinked(ctx, kind, input, nil)
}

func (e FrozenMediaExecutor) EnqueueLinked(ctx context.Context, kind, input string, link func(context.Context, string) error) (string, error) {
	if kind != "media" || e.Manager == nil {
		return "", errors.New("frozen image executor requires a media manager binding")
	}
	return e.Manager.EnqueueFrozenLinked(ctx, "media", input, e.Binding, link)
}

func (e FrozenMediaExecutor) Await(ctx context.Context, id string) (string, error) {
	if e.Manager == nil {
		return "", errors.New("frozen image executor manager unavailable")
	}
	return e.Manager.Await(ctx, id)
}

var _ Executor = FrozenMediaExecutor{}
var _ linkedExecutor = FrozenMediaExecutor{}
