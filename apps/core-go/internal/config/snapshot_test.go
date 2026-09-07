package config

import "testing"

func TestSnapshotRefreshIntervalConfiguration(t *testing.T) {
	for _, entry := range []struct {
		input string
		want  int64
		valid bool
	}{{"", 900, true}, {"30", 30, true}, {"0", 0, true}, {"-1", 0, false}, {"nonsense", 0, false}, {"9223372036854776", 0, false}} {
		t.Run(entry.input, func(t *testing.T) {
			t.Setenv("SNAPSHOT_INTERVAL_SECONDS", entry.input)
			t.Setenv("SEDGE_TARGETS_FILE", "")
			c, e := Load()
			if entry.valid {
				if e != nil || c.HTTP.SnapshotIntervalSeconds == nil || *c.HTTP.SnapshotIntervalSeconds != entry.want {
					t.Fatal(c.HTTP.SnapshotIntervalSeconds, e)
				}
			} else if e == nil {
				t.Fatal("invalid interval accepted")
			}
		})
	}
}
