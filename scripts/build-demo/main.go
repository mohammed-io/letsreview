// Command build-demo generates the web UI's offline demo stack
// (internal/server/web/public/demo.json) from a unified diff file plus the
// review pipeline's layers-output.json / findings-output.json.
//
// It runs the exact same internal/changestack builder the server uses for
// live data, so the bundled demo renders identically to a real session.
//
// Usage (from the repository root):
//
//	go run ./scripts/build-demo \
//	  -diff diff-example2 \
//	  -layers coderabit-change-stack-ui-clone/layers-output.json \
//	  -findings coderabit-change-stack-ui-clone/findings-output.json \
//	  -out internal/server/web/public/demo.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/mohammed-io/letsreview/internal/changestack"
)

func main() {
	diffPath := flag.String("diff", "diff-example2", "path to the unified diff file")
	layersPath := flag.String("layers", "", "path to layers-output.json")
	findingsPath := flag.String("findings", "", "path to findings-output.json")
	outPath := flag.String("out", "internal/server/web/public/demo.json", "output path")
	repoName := flag.String("repo", "ooom", "repository name for the identity card")
	branch := flag.String("branch", "feature/ui-ux", "branch name for the identity card")
	userName := flag.String("user", "mohammed-io", "author name for the identity card")
	flag.Parse()

	raw, err := os.ReadFile(*diffPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read diff: %v\n", err)
		os.Exit(1)
	}

	var layers *changestack.LayersJSON
	if *layersPath != "" {
		layers, err = changestack.LoadLayersJSON(*layersPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
	}
	findings, err := changestack.LoadFindingsJSON(*findingsPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}

	stack := changestack.Build(string(raw), layers, findings, changestack.RepoMeta{
		Repo:     *repoName,
		Branch:   *branch,
		UserName: *userName,
	})

	encoded, err := json.Marshal(stack)
	if err != nil {
		fmt.Fprintf(os.Stderr, "encode: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*outPath, encoded, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "write %s: %v\n", *outPath, err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "demo stack written to %s (%d layers, %d findings, %d concerns)\n",
		*outPath, len(stack.Layers), len(stack.Findings), len(stack.Concerns))
}
