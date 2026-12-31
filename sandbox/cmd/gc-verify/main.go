// Command gc-verify downloads and verifies the newest signed Groundcrew
// release.env using Sigstore cosign and pinned repository identity values.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/can-can/groundcrew/sandbox/internal/relverify"
)

func main() {
	auto := flag.Bool("auto", false, "enforce automatic-update gates (skip list, GC_MANUAL_BELOW, unknown lines)")
	current := flag.String("current", "", "currently installed Groundcrew version")
	skipFile := flag.String("skip-file", "", "path to file listing returned versions to skip in automatic mode")
	releaseURL := flag.String("release-url", os.Getenv("GC_RELEASE_URL"), "optional direct release.env URL")
	apiURL := flag.String("api-url", os.Getenv("GC_RELEASES_API_URL"), "optional GitHub Releases API URL")
	cosignBin := flag.String("cosign", os.Getenv("GC_COSIGN_BIN"), "path to cosign binary")
	trustedRoot := flag.String("trusted-root", os.Getenv("GC_TRUSTED_ROOT"), "optional Sigstore trusted_root.json path")
	flag.Parse()

	rel, err := relverify.Resolve(context.Background(), relverify.Options{
		CurrentVersion: *current,
		Auto:           *auto,
		SkipFile:       *skipFile,
		ReleaseURL:     *releaseURL,
		ReleasesAPIURL: *apiURL,
		CosignBin:      *cosignBin,
		TrustedRoot:    *trustedRoot,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "groundcrew: %v\n", err)
		os.Exit(relverify.ExitCode(err))
	}
	fmt.Print(rel.FormatEnv())
}
