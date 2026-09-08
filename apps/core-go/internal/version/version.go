// Package version exposes immutable release identity embedded at build time.
// Environment variables and mutable image tags do not alter this identity.
package version

var Version = "development"
var Commit = "unknown"

func JSON() map[string]string {
	return map[string]string{"releaseVersion": Version, "commit": Commit}
}
