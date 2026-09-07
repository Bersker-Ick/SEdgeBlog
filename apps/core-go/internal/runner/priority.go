package runner

import "time"

// Interactive jobs have a bounded head start. Waiting time grows without a
// priority cap, so a build waiting 90 seconds outranks a newly arrived render.
// Pool reservation still prevents smaller work from bypassing that aged job.
func queuePriorityTime(r Record) time.Time {
	weight := 1
	switch r.Request.Kind {
	case "render":
		weight = 4
	case "inspect":
		weight = 3
	case "media", "scan", "upload":
		weight = 2
	}
	return r.CreatedAt.Add(-time.Duration(weight) * 30 * time.Second)
}
func queueBefore(a, b Record) bool {
	left, right := queuePriorityTime(a), queuePriorityTime(b)
	if !left.Equal(right) {
		return left.Before(right)
	}
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.Key < b.Key
}
