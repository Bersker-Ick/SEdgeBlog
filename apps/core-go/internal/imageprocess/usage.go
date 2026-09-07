package imageprocess

import (
	"runtime"
	"syscall"
)

func PeakRSSKiB() int64 {
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) != nil {
		return 0
	}
	rss := int64(usage.Maxrss)
	if runtime.GOOS == "darwin" {
		rss /= 1024
	}
	return rss
}
