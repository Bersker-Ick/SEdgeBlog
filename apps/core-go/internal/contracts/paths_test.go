package contracts

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"testing"
)

func TestNodePublicPathGolden(t *testing.T) {
	data, e := os.ReadFile("../../../../tests/fixtures/migration/path-vectors.json")
	if e != nil {
		t.Fatal(e)
	}
	var spec struct {
		Vectors []struct {
			ID                      string
			Bundle                  map[string]any
			Error                   *string
			Categories, Collections []map[string]any
		}
		Taxonomy []struct{ Name, Path string }
	}
	if e = json.Unmarshal(data, &spec); e != nil {
		t.Fatal(e)
	}
	normalize := func(v any) any { b, _ := json.Marshal(v); var out any; json.Unmarshal(b, &out); return out }
	for _, v := range spec.Vectors {
		t.Run(v.ID, func(t *testing.T) {
			e := ValidatePublicPaths(v.Bundle)
			if v.Error == nil && e != nil {
				t.Fatal(e)
			}
			if v.Error != nil && (e == nil || e.Error() != *v.Error) {
				t.Fatalf("expected %s got %v", *v.Error, e)
			}
			settings := pathMap(v.Bundle["settings"])
			contents := pathArray(v.Bundle["contents"])
			categories := CategoryEntries(contents, pathArray(settings["categoryDefinitions"]))
			collections := CollectionDefinitions(contents, pathMap(v.Bundle["extensions"]), pathInt(settings["pageSize"]))
			// Category membership/counts are the Go release contract. Locale-specific
			// reader order is still computed by the Astro shared implementation.
			sort.Slice(categories, func(i, j int) bool { return pathString(categories[i], "name") < pathString(categories[j], "name") })
			sort.Slice(v.Categories, func(i, j int) bool { return pathString(v.Categories[i], "name") < pathString(v.Categories[j], "name") })
			if !reflect.DeepEqual(normalize(categories), normalize(v.Categories)) {
				t.Fatalf("categories\nwant %#v\ngot %#v", v.Categories, categories)
			}
			if !reflect.DeepEqual(normalize(collections), normalize(v.Collections)) {
				t.Fatalf("collections\nwant %#v\ngot %#v", v.Collections, collections)
			}
		})
	}
	for _, v := range spec.Taxonomy {
		if got := TaxonomyPath("tags", v.Name); got != v.Path {
			t.Errorf("taxonomy %q want %s got %s", v.Name, v.Path, got)
		}
	}
}
