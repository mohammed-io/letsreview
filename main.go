package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/mcp"
	"github.com/mohammed-io/letsreview/internal/server"
)

const defaultAddr = "127.0.0.1:55492"

// errSilent ends a command with exit code 1 after the message was already
// printed.
var errSilent = errors.New("")

type projectResponse struct {
	ID       string `json:"id"`
	RepoPath string `json:"repoPath"`
	Repo     string `json:"repo"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	rootCmd := newRootCmd(ctx)
	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

func newRootCmd(ctx context.Context) *cobra.Command {
	rootCmd := &cobra.Command{
		Use:   "letsreview <repo>",
		Short: "Local web UI for reviewing AI-generated code changes",
		Long: "letsreview opens a browser UI for reviewing Git diffs, collecting line feedback,\n" +
			"and handing that feedback back to an AI agent through MCP.\n\n" +
			"Use `letsreview layers <repo>` to generate capability layers with the AI pipeline.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			addr, _ := cmd.Flags().GetString("addr")
			open, _ := cmd.Flags().GetBool("open")
			layersJSON, _ := cmd.Flags().GetString("layers-json")
			findingsJSON, _ := cmd.Flags().GetString("findings-json")
			baseRef, _ := cmd.Flags().GetString("base")
			generate, _ := cmd.Flags().GetBool("generate-layers")
			return runServer(ctx, cmd.OutOrStdout(), addr, args[0], open, layersJSON, findingsJSON, baseRef, generate)
		},
	}

	rootCmd.Flags().StringP("addr", "a", defaultAddr, "address to listen on")
	rootCmd.Flags().Bool("open", false, "open browser automatically (opt-in; default is silent)")
	rootCmd.Flags().String("layers-json", "", "layer grouping JSON (layers-output.json) — groups the diff into capability layers")
	rootCmd.Flags().String("findings-json", "", "findings JSON (findings-output.json) — findings, diagrams and blast radius")
	rootCmd.Flags().String("base", "", "base ref or range to review (e.g. main...HEAD) instead of the working tree")
	rootCmd.Flags().Bool("generate-layers", false, "generate layers+findings with the AI pipeline at startup (slow; needs LAYER_BIN)")

	layersCmd := &cobra.Command{
		Use:   "layers <repo>",
		Short: "Generate capability layers + findings for a repo with the AI pipeline",
		Long: "Renders the repo's review diff (working tree, or --base range) and asks the\n" +
			"configured AI agent CLI (LAYER_BIN, default agy; LAYER_MODEL selects the model)\n" +
			"to group it into capability layers and audit findings.\n\n" +
			"Writes layers-output.json and findings-output.json, ready for\n" +
			"`letsreview <repo> --layers-json ... --findings-json ...`.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			absRepo, err := filepath.Abs(args[0])
			if err != nil {
				return fmt.Errorf("resolve repo path: %w", err)
			}
			baseRef, _ := cmd.Flags().GetString("base")
			outDir, _ := cmd.Flags().GetString("out")
			if outDir == "" {
				outDir = defaultLayersDir(absRepo)
			}
			bin, _ := cmd.Flags().GetString("bin")
			model, _ := cmd.Flags().GetString("model")
			return runLayers(ctx, cmd.OutOrStdout(), absRepo, baseRef, outDir, bin, model)
		},
	}
	layersCmd.Flags().String("base", "", "base ref or range to review (e.g. main...HEAD) instead of the working tree")
	layersCmd.Flags().StringP("out", "o", "", "output directory (default: ~/.local/share/letsreview/layers/<projectID>)")
	layersCmd.Flags().String("bin", "", "agent CLI to run (default: LAYER_BIN or agy)")
	layersCmd.Flags().String("model", "", "model id (default: LAYER_MODEL or gemini-3.8-flash-low)")

	findingsCmd := &cobra.Command{
		Use:   "findings <repo>",
		Short: "Read AI review findings for a repo from the running server",
		Long: "Prints the pipeline findings (id, severity, file:line, title, detail) for the\n" +
			"project backed by <repo>. Reads from the running letsreview server.\n" +
			"Use --json for machine-readable output, --severity to filter\n" +
			"(comma-separated: critical,major,minor,trivial).",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			absRepo, err := filepath.Abs(args[0])
			if err != nil {
				return fmt.Errorf("resolve repo path: %w", err)
			}
			addr, _ := cmd.Flags().GetString("addr")
			asJSON, _ := cmd.Flags().GetBool("json")
			severity, _ := cmd.Flags().GetString("severity")
			return runFindings(cmd.Context(), cmd.OutOrStdout(), addr, absRepo, severity, asJSON)
		},
	}
	findingsCmd.Flags().StringP("addr", "a", defaultAddr, "address of the running letsreview server")
	findingsCmd.Flags().Bool("json", false, "output raw JSON")
	findingsCmd.Flags().String("severity", "", "filter by severity: comma-separated critical,major,minor,trivial")

	commentsCmd := &cobra.Command{
		Use:   "comments <repo>",
		Short: "Read reviewer comments for a repo from the running server",
		Long: "Prints the human reviewer's comments (with resolved status) from the\n" +
			"project's latest review session. This is what the AI agent acts on after a\n" +
			"submit review. Use --json for machine-readable output.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			absRepo, err := filepath.Abs(args[0])
			if err != nil {
				return fmt.Errorf("resolve repo path: %w", err)
			}
			addr, _ := cmd.Flags().GetString("addr")
			asJSON, _ := cmd.Flags().GetBool("json")
			return runComments(cmd.Context(), cmd.OutOrStdout(), addr, absRepo, asJSON)
		},
	}
	commentsCmd.Flags().StringP("addr", "a", defaultAddr, "address of the running letsreview server")
	commentsCmd.Flags().Bool("json", false, "output raw JSON")

	mcpCmd := &cobra.Command{
		Use:   "mcp",
		Short: "Run as MCP server over stdio",
		RunE: func(cmd *cobra.Command, args []string) error {
			addr, _ := cmd.Flags().GetString("addr")
			srv := mcp.NewMCPServer(addr)
			srv.Run(ctx, os.Stdin, cmd.OutOrStdout())
			return nil
		},
	}
	mcpCmd.Flags().StringP("addr", "a", defaultAddr, "address to listen on")

	stopCmd := &cobra.Command{
		Use:   "stop",
		Short: "Stop the running letsreview server",
		RunE: func(cmd *cobra.Command, args []string) error {
			return stopServer(cmd.OutOrStdout())
		},
	}

	rootCmd.AddCommand(mcpCmd, stopCmd, layersCmd, findingsCmd, commentsCmd)
	return rootCmd
}

func runServer(ctx context.Context, stdout io.Writer, addr string, repoPath string, open bool, layersJSON string, findingsJSON string, baseRef string, generate bool) error {
	absRepo, err := filepath.Abs(repoPath)
	if err != nil {
		return fmt.Errorf("resolve repo path: %w", err)
	}

	listener, err := net.Listen("tcp", addr)
	if err != nil {
		project, joinErr := registerProject(ctx, addr, absRepo)
		if joinErr != nil {
			return fmt.Errorf("listen on %s: %w; join existing server: %v", addr, err, joinErr)
		}
		printProject(stdout, addr, project, open)
		return heartbeatLoop(ctx, addr, project.ID)
	}

	// Startup generation runs only in the owning process, after the listener
	// is bound; joining processes never trigger the pipeline.
	if generate && layersJSON == "" {
		outDir := defaultLayersDir(absRepo)
		fmt.Fprintf(stdout, "generating layers with the AI pipeline (this can take a few minutes)…\n")
		res, genErr := layergen.Generate(ctx, layergen.Options{
			RepoPath: absRepo,
			BaseRef:  baseRef,
			OutDir:   outDir,
			Progress: func(msg string) { fmt.Fprintln(stdout, msg) },
		})
		if genErr != nil {
			fmt.Fprintf(stdout, "layer generation failed — serving without layers: %v\n", genErr)
		} else {
			layersJSON = res.LayersPath
			findingsJSON = res.FindingsPath
		}
	}

	opts := []server.Option{}
	if layersJSON != "" {
		opts = append(opts, server.WithLayersJSON(layersJSON))
	}
	if findingsJSON != "" {
		opts = append(opts, server.WithFindingsJSON(findingsJSON))
	}
	if baseRef != "" {
		opts = append(opts, server.WithBaseRef(baseRef))
	}
	app, err := server.New(absRepo, opts...)
	if err != nil {
		listener.Close()
		return fmt.Errorf("start letsreview: %w", err)
	}

	pidPath := pidFilePath()
	if err := appendPIDFile(pidPath, os.Getpid(), addr); err != nil {
		listener.Close()
		return fmt.Errorf("write pid file: %w", err)
	}

	project := projectResponse{ID: projectID(absRepo), RepoPath: absRepo, Repo: filepath.Base(absRepo)}
	printProject(stdout, listener.Addr().String(), project, open)

	err = app.ServeWithShutdown(ctx, listener)
	removePIDEntry(pidPath, os.Getpid())
	return err
}

func runLayers(ctx context.Context, stdout io.Writer, absRepo string, baseRef string, outDir string, bin string, model string) error {
	res, err := layergen.Generate(ctx, layergen.Options{
		RepoPath: absRepo,
		BaseRef:  baseRef,
		OutDir:   outDir,
		Bin:      bin,
		Model:    model,
		Progress: func(msg string) { fmt.Fprintln(stdout, msg) },
	})
	if err != nil {
		if res.LayersPath != "" {
			fmt.Fprintf(stdout, "layers ready, but findings failed: %v\n", err)
			fmt.Fprintf(stdout, "serve with:\n  letsreview %s --layers-json %s\n", absRepo, res.LayersPath)
			return errSilent
		}
		return err
	}
	fmt.Fprintf(stdout, "generated:\n  %s\n  %s\n", res.LayersPath, res.FindingsPath)
	fmt.Fprintf(stdout, "serve with:\n  letsreview %s --layers-json %s --findings-json %s\n", absRepo, res.LayersPath, res.FindingsPath)
	return nil
}

// defaultLayersDir keeps generated review artifacts out of the repo they
// describe (a layers-output.json inside the repo would join its own diff).
func defaultLayersDir(absRepo string) string {
	return filepath.Join(homeDataDir(), "letsreview", "layers", projectID(absRepo))
}

// ---- reading review data back (findings + comments) ----

type apiFinding struct {
	ID       string   `json:"id"`
	Severity string   `json:"severity"`
	File     string   `json:"file"`
	Line     int      `json:"line"`
	Title    string   `json:"title"`
	Detail   string   `json:"detail"`
	Status   string   `json:"status"`
	Labels   []string `json:"labels"`
	LayerID  int      `json:"layerId"`
}

type apiComment struct {
	ID        string `json:"id"`
	FilePath  string `json:"filePath"`
	StartLine int    `json:"startLine"`
	EndLine   int    `json:"endLine"`
	Body      string `json:"body"`
	Resolved  bool   `json:"resolved"`
}

func fetchJSON(ctx context.Context, addr string, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://%s%s", addr, path), nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach letsreview at %s (start one with: letsreview <repo>): %w", addr, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("GET %s returned %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

var severityRank = map[string]int{"critical": 0, "major": 1, "minor": 2, "trivial": 3}

func runFindings(ctx context.Context, stdout io.Writer, addr string, absRepo string, severity string, asJSON bool) error {
	var payload struct {
		Findings []apiFinding `json:"findings"`
	}
	path := "/api/projects/" + projectID(absRepo) + "/change-stack/overview"
	if err := fetchJSON(ctx, addr, path, &payload); err != nil {
		return err
	}

	want := map[string]bool{}
	for _, s := range strings.Split(severity, ",") {
		if s = strings.ToLower(strings.TrimSpace(s)); s != "" {
			if _, ok := severityRank[s]; !ok {
				return fmt.Errorf("unknown severity %q (use critical, major, minor, trivial)", s)
			}
			want[s] = true
		}
	}
	findings := payload.Findings
	if len(want) > 0 {
		findings = nil
		for _, f := range payload.Findings {
			if want[f.Severity] {
				findings = append(findings, f)
			}
		}
	}

	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(findings)
	}

	if len(findings) == 0 {
		fmt.Fprintln(stdout, "no findings match (is the server running with --findings-json?)")
		return nil
	}
	counts := map[string]int{}
	for _, f := range findings {
		counts[f.Severity]++
	}
	fmt.Fprintf(stdout, "%d findings", len(findings))
	for _, sev := range []string{"critical", "major", "minor", "trivial"} {
		if counts[sev] > 0 {
			fmt.Fprintf(stdout, ", %d %s", counts[sev], sev)
		}
	}
	fmt.Fprintln(stdout)
	for rank := 0; rank < 4; rank++ {
		for _, f := range findings {
			if severityRank[f.Severity] != rank {
				continue
			}
			fmt.Fprintf(stdout, "\n[%s] %s:%d  %s — %s\n", strings.ToUpper(f.Severity), f.File, f.Line, f.ID, f.Title)
			if f.Detail != "" {
				fmt.Fprintf(stdout, "    %s\n", f.Detail)
			}
			meta := []string{}
			if f.Status != "" {
				meta = append(meta, "status: "+f.Status)
			}
			if len(f.Labels) > 0 {
				meta = append(meta, "labels: "+strings.Join(f.Labels, ", "))
			}
			if f.LayerID != 0 {
				meta = append(meta, fmt.Sprintf("layer %d", f.LayerID))
			}
			if len(meta) > 0 {
				fmt.Fprintf(stdout, "    (%s)\n", strings.Join(meta, "; "))
			}
		}
	}
	return nil
}

func runComments(ctx context.Context, stdout io.Writer, addr string, absRepo string, asJSON bool) error {
	base := "/api/projects/" + projectID(absRepo)
	var sessions []struct {
		ID        string `json:"id"`
		Title     string `json:"title"`
		CreatedAt string `json:"createdAt"`
	}
	if err := fetchJSON(ctx, addr, base+"/sessions", &sessions); err != nil {
		return err
	}
	if len(sessions) == 0 {
		return fmt.Errorf("no review sessions for this repo yet — comment in the UI first")
	}
	latest := sessions[0]
	for _, s := range sessions[1:] {
		if s.CreatedAt > latest.CreatedAt {
			latest = s
		}
	}

	var payload struct {
		SessionID string       `json:"sessionId"`
		Comments  []apiComment `json:"comments"`
	}
	if err := fetchJSON(ctx, addr, base+"/sessions/"+latest.ID+"/agent-payload", &payload); err != nil {
		return err
	}

	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(payload)
	}

	unresolved := 0
	for _, c := range payload.Comments {
		if !c.Resolved {
			unresolved++
		}
	}
	fmt.Fprintf(stdout, "session %s: %d comments, %d unresolved\n", payload.SessionID, len(payload.Comments), unresolved)
	for _, c := range payload.Comments {
		state := "open"
		if c.Resolved {
			state = "resolved"
		}
		loc := fmt.Sprintf("%s:%d", c.FilePath, c.StartLine)
		if c.EndLine > c.StartLine {
			loc = fmt.Sprintf("%s:%d-%d", c.FilePath, c.StartLine, c.EndLine)
		}
		fmt.Fprintf(stdout, "\n#%s [%s] %s\n  %s\n", c.ID, state, loc, c.Body)
	}
	return nil
}

func homeDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return os.TempDir()
	}
	return filepath.Join(home, ".local", "share")
}

func registerProject(ctx context.Context, addr string, repoPath string) (projectResponse, error) {
	payload, err := json.Marshal(map[string]string{"repoPath": repoPath})
	if err != nil {
		return projectResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://%s/api/projects", addr), bytes.NewReader(payload))
	if err != nil {
		return projectResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return projectResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(resp.Body)
		return projectResponse{}, fmt.Errorf("POST /api/projects returned %d: %s", resp.StatusCode, body)
	}
	var project projectResponse
	if err := json.NewDecoder(resp.Body).Decode(&project); err != nil {
		return projectResponse{}, err
	}
	return project, nil
}

func heartbeatLoop(ctx context.Context, addr string, projectID string) error {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := heartbeat(ctx, addr, projectID); err != nil {
				return err
			}
		}
	}
}

func heartbeat(ctx context.Context, addr string, projectID string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://%s/api/projects/%s/heartbeat", addr, projectID), nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("POST heartbeat returned %d: %s", resp.StatusCode, body)
	}
	return nil
}

func printProject(stdout io.Writer, addr string, project projectResponse, open bool) {
	url := fmt.Sprintf("http://%s?project=%s", addr, project.ID)
	fmt.Fprintf(stdout, "letsreview is running at %s\n", url)
	fmt.Fprintf(stdout, "reviewing %s\n", project.RepoPath)
	if open {
		openBrowser(url)
	}
}

var openBrowser = func(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("cmd", "/c", "start", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	cmd.Start()
}

func projectID(absRepo string) string {
	sum := md5.Sum([]byte(absRepo))
	return hex.EncodeToString(sum[:])
}

var pidFilePath = defaultPIDFilePath

func defaultPIDFilePath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "share", "letsreview", "server.pid")
}

func appendPIDFile(path string, pid int, addr string) error {
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	entry := fmt.Sprintf("%d %s\n", pid, addr)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(entry)
	return err
}

type pidEntry struct {
	PID  int
	Addr string
}

func readAllPIDEntries(path string) ([]pidEntry, error) {
	if path == "" {
		return nil, errors.New("no pid file path")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var entries []pidEntry
	for _, line := range splitLines(string(data)) {
		parts := splitBy(line, ' ')
		if len(parts) < 1 {
			continue
		}
		pid, err := strconv.Atoi(parts[0])
		if err != nil {
			continue
		}
		addr := defaultAddr
		if len(parts) >= 2 && parts[1] != "" {
			addr = parts[1]
		}
		entries = append(entries, pidEntry{PID: pid, Addr: addr})
	}
	if len(entries) == 0 {
		return nil, errors.New("empty pid file")
	}
	return entries, nil
}

func removePIDEntry(path string, pid int) {
	if path == "" {
		return
	}
	entries, err := readAllPIDEntries(path)
	if err != nil {
		return
	}
	var remaining []string
	for _, e := range entries {
		if e.PID != pid {
			remaining = append(remaining, fmt.Sprintf("%d %s", e.PID, e.Addr))
		}
	}
	if len(remaining) == 0 {
		os.Remove(path)
		return
	}
	os.WriteFile(path, []byte(strings.Join(remaining, "\n")+"\n"), 0644)
}

func readPIDFile(path string) (pidEntry, error) {
	entries, err := readAllPIDEntries(path)
	if err != nil {
		return pidEntry{}, err
	}
	return entries[0], nil
}

func isProcessAlive(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = proc.Signal(syscall.Signal(0))
	return err == nil
}

func stopServer(stdout io.Writer) error {
	path := pidFilePath()
	if path == "" {
		return errors.New("cannot determine pid file path")
	}
	entries, err := readAllPIDEntries(path)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintln(stdout, "no letsreview server is running")
			return nil
		}
		return fmt.Errorf("read pid file: %w", err)
	}

	var alive []pidEntry
	for _, entry := range entries {
		if !isProcessAlive(entry.PID) {
			fmt.Fprintf(stdout, "stale pid %d skipped (not running)\n", entry.PID)
			continue
		}
		alive = append(alive, entry)
	}

	if len(alive) == 0 {
		os.Remove(path)
		fmt.Fprintln(stdout, "stale pid file removed (no live servers)")
		return nil
	}

	for _, entry := range alive {
		proc, err := os.FindProcess(entry.PID)
		if err != nil {
			fmt.Fprintf(stdout, "find process %d: %v\n", entry.PID, err)
			continue
		}
		if err := proc.Signal(syscall.SIGTERM); err != nil {
			fmt.Fprintf(stdout, "SIGTERM to %d: %v\n", entry.PID, err)
			continue
		}
		if err := waitExit(proc, 5*time.Second); err != nil {
			fmt.Fprintf(stdout, "server (pid %d) did not exit cleanly, killing\n", entry.PID)
			proc.Signal(syscall.SIGKILL)
		}
		fmt.Fprintf(stdout, "server (pid %d) stopped\n", entry.PID)
	}

	os.Remove(path)
	return nil
}

func waitExit(proc *os.Process, timeout time.Duration) error {
	done := make(chan error, 1)
	go func() {
		_, err := proc.Wait()
		done <- err
	}()
	select {
	case <-done:
		return nil
	case <-time.After(timeout):
		return errors.New("timeout")
	}
}

func splitLines(s string) []string {
	var lines []string
	for _, l := range splitBy(s, '\n') {
		if l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

func splitBy(s string, sep byte) []string {
	var parts []string
	for {
		i := indexOf(s, sep)
		if i < 0 {
			parts = append(parts, s)
			return parts
		}
		parts = append(parts, s[:i])
		s = s[i+1:]
	}
}

func indexOf(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}
