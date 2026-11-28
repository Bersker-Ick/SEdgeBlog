package publishing

import (
	"context"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
)

func TestQueueFailsClosedWhenNoBuildDeviceIsOnline(t *testing.T) {
	service := &Service{
		PublishingTheme: func(context.Context) (Object, error) { return Object{}, nil },
		RequireBuildDevice: func(context.Context) error {
			return apierr.New(409, "BUILDER_UNAVAILABLE", "没有在线设备")
		},
	}
	_, e := service.Queue(context.Background(), nil, nil)
	if e == nil {
		t.Fatal("queue without a build device succeeded")
	}
	if api, ok := e.(interface{ ErrorCode() string }); !ok || api.ErrorCode() != "BUILDER_UNAVAILABLE" {
		t.Fatalf("unexpected error: %v (%T)", e, e)
	}
}
