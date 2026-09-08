// release performs explicit maintainer operations; it is never started by updater.
package main

import (
	"encoding/json"
	"fmt"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"os"
)

func run(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: release catalog CONFIG | verify DIRECTORY ROOT | mirror SOURCE DEST ROOT | sign FILE KEY SIGNATURE")
	}
	switch args[0] {
	case "fixture":
		if len(args) != 2 {
			return fmt.Errorf("fixture requires local measured configuration")
		}
		b, e := os.ReadFile(args[1])
		if e != nil {
			return e
		}
		var input updatefeed.TestFixtureBuild
		if e = json.Unmarshal(b, &input); e != nil {
			return e
		}
		return updatefeed.BuildTestFixture(input)
	case "catalog":
		if len(args) != 2 {
			return fmt.Errorf("catalog requires one configuration file")
		}
		b, e := os.ReadFile(args[1])
		if e != nil {
			return e
		}
		var input updatefeed.CatalogBuild
		if e = json.Unmarshal(b, &input); e != nil {
			return e
		}
		return updatefeed.BuildCatalog(input)
	case "verify":
		if len(args) != 3 {
			return fmt.Errorf("verify requires directory and independently trusted root")
		}
		return updatefeed.VerifyPreparedMirror(args[1], args[2])
	case "mirror":
		if len(args) != 4 {
			return fmt.Errorf("mirror requires source, destination and trusted root")
		}
		return updatefeed.SyncPreparedMirror(args[1], args[2], args[3])
	case "sign":
		if len(args) != 4 {
			return fmt.Errorf("sign requires payload, private key file and signature path")
		}
		return updatefeed.SignArtifact(args[1], args[2], args[3])
	default:
		return fmt.Errorf("unknown release action")
	}
}
func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "release operation failed:", err)
		os.Exit(1)
	}
	fmt.Println("release operation completed")
}
