// Command letsreview-append is the single allowlisted write affordance
// for pipeline agents (QALAMIO-78): it shape-checks rows and appends them
// to the sandbox's output/result.jsonl. Dual-mode, one shared append
// core:
//
//	letsreview-append [--sandbox DIR] < rows.jsonl  # stdin CLI (scripts, tests, debugging)
//	letsreview-append serve [--sandbox DIR]         # MCP stdio server (harness-wired)
//
// Input convention is stdin (not argv): rows ride byte-identical with no
// shell quoting layer, and the write path never inherits the argv relay
// size limits that motivated the WAL pipeline. One invocation appends a
// whole batch, all-or-nothing: any bad line rejects the call with the
// line named and nothing written.
//
// Serve mode (QALAMIO-78 rev 2) exposes exactly two MCP tools, add and
// del: the model supplies plain rows with an id it chooses, and the
// server stamps the __op discriminator into the stored lines itself.
// Protocol handling rides the official MCP Go SDK
// (github.com/modelcontextprotocol/go-sdk); only protocol traffic rides
// stdout, and diagnostics go to stderr.
//
// DIR defaults to the current directory; agent harnesses start inside the
// staged run directory, so no flag is needed there. The CLI reports
// "ok <seq>" (a single row) or "ok <first>-<last> (N rows)" on stdout
// (exit 0), or "error: <reason>" on stderr (exit 1, nothing appended).
// The server reports the same strings as tool-call text results. Flag
// misuse exits 2.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/sandbox"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	// serve is an explicit subcommand: bare invocation stays the stdin
	// CLI, so existing scripts and tests keep their exact contract. It
	// serves on the process's own stdin/stdout (the MCP stdio transport).
	if len(args) > 0 && args[0] == "serve" {
		return runServe(args[1:], stderr)
	}
	fs := flag.NewFlagSet("letsreview-append", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sandboxDir := fs.String("sandbox", "", "sandbox run directory holding inputs/ and output/ (default: current directory)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: letsreview-append [--sandbox DIR] < rows.jsonl")
		return 2
	}
	dir, err := resolveSandboxDir(*sandboxDir)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	resultPath, err := resolveResultPath(dir)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	// Cap memory on hostile stdin; the limit sits past the batch bound
	// so oversize input still reaches validation and gets its
	// actionable message instead of a silent cut.
	raw, err := io.ReadAll(io.LimitReader(stdin, layergen.MaxAppendBatchBytes+1))
	if err != nil {
		fmt.Fprintf(stderr, "error: read rows: %v\n", err)
		return 1
	}
	first, count, err := layergen.AppendRows(resultPath, raw)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if count == 1 {
		fmt.Fprintf(stdout, "ok %d\n", first)
	} else {
		fmt.Fprintf(stdout, "ok %d-%d (%d rows)\n", first, first+count-1, count)
	}
	return 0
}

// resolveResultPath pins the tool's only writable path inside dir: the
// result WAL under output/. Anything outside that layout is refused
// before any bytes move. The staged manifest is fold's business; the
// tool never reads it.
func resolveResultPath(dir string) (resultPath string, err error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve sandbox directory: %w", err)
	}
	st, err := os.Stat(abs)
	if err != nil || !st.IsDir() {
		return "", fmt.Errorf("sandbox %q is not a directory", dir)
	}
	resultPath = filepath.Join(abs, "output", sandbox.ResultFilename)
	if !sandbox.WithinPath(abs, resultPath) {
		return "", fmt.Errorf("sandbox %q escapes its run directory", dir)
	}
	return resultPath, nil
}
