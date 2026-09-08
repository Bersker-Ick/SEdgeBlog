package updater

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"github.com/google/uuid"
)

type failingDownloadFeed struct {
	*testFeed
	err error
}

func (f *failingDownloadFeed) Download(context.Context, string, string) (updatefeed.Bundle, error) {
	return updatefeed.Bundle{}, f.err
}
func (f *failingDownloadFeed) RevalidateBundle(context.Context, updatefeed.Bundle) (updatefeed.Bundle, error) {
	return updatefeed.Bundle{}, f.err
}

func TestDownloadLocalFailureReceipts(t *testing.T) {
	for _, tc := range []struct {
		name          string
		err           error
		code, message string
	}{
		{"storage", updatefeed.ErrLocalStorage, "LOCAL_STORAGE_UNAVAILABLE", "宿主存储不足或不可写，请释放空间后重试"},
		{"docker", updatefeed.ErrLocalImageImport, "LOCAL_IMAGE_IMPORT_FAILED", "镜像已下载，但无法导入宿主 Docker，请检查 Docker 状态后重试"},
		{"source", errors.New("unavailable"), "SOURCE_UNAVAILABLE", "下载未完成，请检查更新来源"},
		{"manifest changed", updatefeed.ErrExpectedReleaseChanged, "PLAN_STALE", "计划已失效，请重新检查并生成计划"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _, actor, plan := fixture(t)
			e.Feed = &failingDownloadFeed{e.Feed.(*testFeed), fmt.Errorf("private-daemon-secret: %w", tc.err)}
			id := uuid.NewString()
			if _, err := e.Download(context.Background(), id, plan.PlanID, plan.Digest, actor); err != nil {
				t.Fatal(err)
			}
			waitFinished(t, e)
			o, err := e.Operation(id, actor)
			if err != nil {
				t.Fatal(err)
			}
			if o.Phase != "failed" || o.Error == nil || o.Error.Code != tc.code || o.Error.Message != tc.message {
				t.Fatalf("incorrect failure receipt: %+v", o)
			}
			if strings.Contains(o.Error.Message, "private") || !contains(o.RecoveryActions, "retry-download") {
				t.Fatal("failure lost safe retry guidance")
			}
		})
	}
}
