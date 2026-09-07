package capacity

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
)

func TestNodeCapacityGolden(t *testing.T) {
	raw, e := os.ReadFile("../../../../tests/fixtures/migration/capacity-vectors.json")
	if e != nil {
		t.Fatal(e)
	}
	var vectors []struct {
		Name               string
		Files              []build.File
		Count              int
		Bytes              int64
		Stage              string
		AvailableDiskBytes *int64
		Targets            []providers.Target
		Reports            []map[string]any
	}
	if e = json.Unmarshal(raw, &vectors); e != nil {
		t.Fatal(e)
	}
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			files := v.Files
			if v.Count > 0 {
				files = []build.File{}
				for i := 0; i < v.Count; i++ {
					files = append(files, build.File{Path: fmt.Sprintf("file-%05d.bin", i), Bytes: v.Bytes, SHA256: strings.Repeat("b", 64)})
				}
			}
			reports, e := CapacityReportsForFiles(files, v.Targets, FileOptions{ArtifactSHA256: strings.Repeat("a", 64), Stage: v.Stage, AvailableDiskBytes: v.AvailableDiskBytes})
			if e != nil {
				t.Fatal(e)
			}
			b, _ := json.Marshal(reports)
			var actual []map[string]any
			_ = json.Unmarshal(b, &actual)
			for _, r := range actual {
				delete(r, "checkedAt")
			}
			if !reflect.DeepEqual(actual, v.Reports) {
				a, _ := json.MarshalIndent(actual, "", "  ")
				want, _ := json.MarshalIndent(v.Reports, "", "  ")
				t.Fatalf("want %s\ngot %s", want, a)
			}
		})
	}
}
