package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mohammed-io/letsreview/internal/config"
	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/server"
	"github.com/mohammed-io/letsreview/internal/store"
)

// stderrFile routes writes to the process's current os.Stderr, so a JSON
// handler built at startup never pins a file object tests have swapped out.
type stderrFile struct{}

func (stderrFile) Write(p []byte) (int, error) { return os.Stderr.Write(p) }

// initLogging installs the process logger: slog with a JSON handler on
// stderr. Verbosity comes from --log-level (debug|info|warn|error), with
// LETSREVIEW_LOG as the environment fallback — an explicit flag wins. It
// runs before every command (root PersistentPreRun) so the CLI's own slog
// lines and the server package's diagnostics (server.SetLogger) share the
// one handler.
func initLogging(cmd *cobra.Command) {
	level := flagString(cmd, "log-level")
	if level == "" {
		level = os.Getenv("LETSREVIEW_LOG")
	}
	var lvl slog.Level
	switch strings.ToLower(level) {
	case "", "info":
		lvl = slog.LevelInfo
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		fmt.Fprintf(os.Stderr, "letsreview: unknown log level %q (want debug|info|warn|error); using info\n", level)
		lvl = slog.LevelInfo
	}
	logger := slog.New(slog.NewJSONHandler(stderrFile{}, &slog.HandlerOptions{Level: lvl}))
	slog.SetDefault(logger)
	server.SetLogger(logger)
}

// ---- letsreview doctor ----

// doctorPass is one pipeline pass's effective harness/model, resolved the
// same way a run would resolve it (flags + config here, env + compiled
// default via layergen.PickBin/PickModel).
type doctorPass struct {
	name  string
	bin   string
	model string
}

// doctorCheck is one named health check: a PASS/FAIL line plus optional
// detail lines and, on failure, a fix hint.
type doctorCheck struct {
	name   string
	ok     bool
	detail string
	hint   string
	lines  []string
}

type doctorReport struct {
	out    io.Writer
	checks []doctorCheck
	failed int
}

func (r *doctorReport) add(c doctorCheck) {
	r.checks = append(r.checks, c)
	verdict := "PASS"
	if !c.ok {
		verdict = "FAIL"
		r.failed++
	}
	fmt.Fprintf(r.out, "%-12s %-4s %s\n", c.name, verdict, c.detail)
	for _, line := range c.lines {
		fmt.Fprintf(r.out, "  %s\n", line)
	}
	if !c.ok && c.hint != "" {
		fmt.Fprintf(r.out, "  hint: %s\n", c.hint)
	}
}

// runDoctor performs the one-shot health report and returns errSilent when
// any check failed (so main exits 1). Every check runs independently: a
// failing config still lets the database, harness and server checks report.
func runDoctor(cmd *cobra.Command, stdout io.Writer, repo string) error {
	rep := &doctorReport{out: stdout}

	cfg, passes := doctorCheckConfig(rep, cmd, repo)
	doctorCheckDatabase(rep, cmd, cfg)
	doctorCheckHarnesses(rep, passes)
	doctorCheckServer(rep, cmd, cfg)
	doctorCheckEnvironment(rep)

	if rep.failed > 0 {
		fmt.Fprintf(stdout, "doctor: %d check(s) failed\n", rep.failed)
		return errSilent
	}
	fmt.Fprintln(stdout, "doctor: all checks passed")
	return nil
}

// doctorCheckConfig parses the global (+ project, when a repo is given)
// config files and reports the effective harness/model per pass. A missing
// global config fails the check — it is the documented first setup step —
// while a missing project config is only a note (config.Load treats a
// missing file as contributing nothing).
func doctorCheckConfig(rep *doctorReport, cmd *cobra.Command, repo string) (config.Config, []doctorPass) {
	var lines []string
	globalFound := false
	if home, err := os.UserHomeDir(); err == nil {
		p := filepath.Join(home, ".letsreview", "config.toml")
		switch _, statErr := os.Stat(p); {
		case statErr == nil:
			globalFound = true
			lines = append(lines, fmt.Sprintf("global config: %s", p))
		case os.IsNotExist(statErr):
			lines = append(lines, fmt.Sprintf("global config: not found at %s", p))
		default:
			lines = append(lines, fmt.Sprintf("global config: %s unreadable (%v)", p, statErr))
		}
	}
	if repo != "" {
		p := filepath.Join(repo, ".letsreview", "config.toml")
		if _, err := os.Stat(p); err == nil {
			lines = append(lines, fmt.Sprintf("project config: %s", p))
		} else {
			lines = append(lines, fmt.Sprintf("project config: none at %s (global file only)", p))
		}
	}

	cfg, err := config.Load(repo)
	passes := doctorEffectivePasses(cmd, &cfg)
	if err != nil {
		// toml errors already carry the input line; the path prefix makes
		// it file:line.
		rep.add(doctorCheck{
			name:   "config",
			detail: err.Error(),
			hint:   "fix the reported line, or regenerate the template with: letsreview init -g",
			lines:  lines,
		})
		return cfg, passes
	}
	for _, p := range passes {
		lines = append(lines, fmt.Sprintf("%-8s %s/%s", p.name, p.bin, p.model))
	}
	if !globalFound {
		rep.add(doctorCheck{
			name:   "config",
			detail: "no config file found — defaults in effect",
			hint:   "run: letsreview init -g  (writes the editable ~/.letsreview/config.toml)",
			lines:  lines,
		})
		return cfg, passes
	}
	detail := "global config parsed"
	if repo != "" {
		detail = "global + project config parsed"
	}
	rep.add(doctorCheck{name: "config", ok: true, detail: detail, lines: lines})
	return cfg, passes
}

// doctorEffectivePasses resolves the per-pass harness/model exactly like
// the pipeline does: pickTier (per-pass flag > shared flag > per-pass
// config > shared config) inside pipelineOptions, then layergen's
// PickBin/PickModel (per-pass env > shared env > compiled default).
func doctorEffectivePasses(cmd *cobra.Command, cfg *config.Config) []doctorPass {
	gen, err := pipelineOptions(cmd, cfg)
	if err != nil {
		// The config check already reported the invalid value; resolve the
		// env/default tiers so the harness check still runs.
		gen = layergen.Options{}
	}
	passes := []doctorPass{}
	add := func(name, bin, model, passBinEnv, passModelEnv, fbBin, fbModel string) {
		passes = append(passes, doctorPass{
			name:  name,
			bin:   layergen.PickBin(bin, gen.Bin, os.Getenv(passBinEnv), os.Getenv("LAYER_BIN"), fbBin),
			model: layergen.PickModel(model, gen.Model, os.Getenv(passModelEnv), os.Getenv("LAYER_MODEL"), fbModel),
		})
	}
	add("layers", gen.LayersBin, gen.LayersModel, "LAYERS_BIN", "LAYERS_MODEL", layergen.DefaultLayersBin, layergen.DefaultLayersModel)
	add("describe", gen.DescribeBin, gen.DescribeModel, "DESCRIBE_BIN", "DESCRIBE_MODEL", layergen.DefaultBin, layergen.DefaultModel)
	add("security", gen.SecurityBin, gen.SecurityModel, "SECURITY_BIN", "SECURITY_MODEL", layergen.DefaultBin, layergen.DefaultModel)
	add("review", gen.ReviewBin, gen.ReviewModel, "REVIEW_BIN", "REVIEW_MODEL", layergen.DefaultBin, layergen.DefaultModel)
	return passes
}

// doctorCheckDatabase opens the review store at the resolved tiers and
// reports schema version, lock state, backups and file size, closing it
// before returning. store.Open doubles as the version-match proof: a
// database written by a newer letsreview is refused (ErrNewerSchema) and a
// database owned by a running server fails fast (ErrDatabaseLocked).
func doctorCheckDatabase(rep *doctorReport, cmd *cobra.Command, cfg config.Config) {
	// Same tiers as the sweep/prune/mcp commands: --db > config [db].path >
	// LETSREVIEW_DB > the store default (~/.letsreview/letsreview.db).
	dbPath := flagString(cmd, "db")
	if dbPath == "" {
		dbPath = cfg.DB.Path
	}
	if dbPath == "" {
		resolved, err := server.DefaultStorePath()
		if err != nil {
			rep.add(doctorCheck{name: "database", detail: fmt.Sprintf("resolve database path: %v", err), hint: "set HOME, or point --db at a writable file"})
			return
		}
		dbPath = resolved
	}

	db, err := store.Open(dbPath)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNewerSchema):
			rep.add(doctorCheck{
				name:   "database",
				detail: fmt.Sprintf("%s was written by a newer letsreview: %v", dbPath, err),
				hint:   "upgrade the letsreview binary (an older binary must never guess at a newer schema)",
			})
		case errors.Is(err, store.ErrDatabaseLocked):
			detail := fmt.Sprintf("%s is in use: %v", dbPath, err)
			if pid, ok := lockHolderPID(dbPath); ok {
				detail = fmt.Sprintf("%s is locked by pid %d: %v", dbPath, pid, err)
			}
			rep.add(doctorCheck{
				name:   "database",
				detail: detail,
				hint:   "the database is single-owner: stop the server (letsreview stop) or join it with: letsreview -a <addr> <repo>",
			})
		default:
			rep.add(doctorCheck{
				name:   "database",
				detail: fmt.Sprintf("open %s: %v", dbPath, err),
				hint:   "check the path and permissions, or point --db at a writable location",
			})
		}
		return
	}
	defer db.Close()

	detail := ""
	ver, err := db.Version()
	if err != nil {
		detail = fmt.Sprintf("schema version unreadable (%v)", err)
	} else {
		// A successful Open IS the version match: guardSchema refuses any
		// database whose schema outruns this binary's migration set.
		detail = fmt.Sprintf("schema v%d (accepted by this binary)", ver)
	}
	if db.InMemory() {
		detail += ", in-memory database"
	} else {
		detail += ", lock acquired (no other holder)"
	}
	backups, _ := filepath.Glob(dbPath + ".backup-*")
	if len(backups) > 0 {
		detail += fmt.Sprintf(", %d pre-migration backup(s) (newest %s)", len(backups), filepath.Base(backups[len(backups)-1]))
	} else {
		detail += ", no backups yet (written automatically before each migration)"
	}
	detail += fmt.Sprintf(", size on disk %s", formatBytes(dbFileSize(dbPath)))
	rep.add(doctorCheck{name: "database", ok: true, detail: detail})
}

// lockHolderPID best-effort reads the pid the current owner stamped into
// the database's lock sidecar ("<db>.lock").
func lockHolderPID(dbPath string) (int, bool) {
	raw, err := os.ReadFile(dbPath + ".lock")
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

// harnessProbeBudget bounds each `<bin> --version` probe. A variable so
// tests can shrink it instead of sleeping past five seconds.
var harnessProbeBudget = 5 * time.Second

// doctorCheckHarnesses checks every effective pass harness against PATH.
// Found on PATH = PASS — the check's contract is binary presence, never
// version capture. A `<bin> --version` probe decorates found harnesses;
// one that hangs or errors within the probe budget is still reported
// PASS, with the version shown as unknown.
func doctorCheckHarnesses(rep *doctorReport, passes []doctorPass) {
	seen := map[string]bool{}
	for _, p := range passes {
		if seen[p.bin] {
			continue
		}
		seen[p.bin] = true
		path, err := exec.LookPath(p.bin)
		if err != nil {
			rep.add(doctorCheck{
				name:   fmt.Sprintf("harness %s", p.bin),
				detail: "not found in PATH",
				hint:   fmt.Sprintf("install %s, or point the pass flags / config [harness] name at an installed harness", p.bin),
			})
			continue
		}
		detail := path
		if v := harnessVersion(p.bin); v != "" {
			detail = fmt.Sprintf("%s (%s)", path, v)
		} else {
			detail = fmt.Sprintf("%s (version unknown — no response within %s)", path, harnessProbeBudget)
		}
		rep.add(doctorCheck{name: fmt.Sprintf("harness %s", p.bin), ok: true, detail: detail})
	}
}

// harnessVersion probes `<bin> --version` within harnessProbeBudget and
// returns the first output line. Timeouts and failures return "" — doctor
// never blocks on a hung CLI and the harness stays a PASS.
func harnessVersion(bin string) string {
	ctx, cancel := context.WithTimeout(context.Background(), harnessProbeBudget)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil || ctx.Err() != nil {
		return ""
	}
	line := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
	if len(line) > 120 {
		line = line[:120]
	}
	return line
}

// doctorCheckServer probes the running server's /api/health with a 2s
// timeout and reports its version when the response carries one.
func doctorCheckServer(rep *doctorReport, cmd *cobra.Command, cfg config.Config) {
	addr := resolveAddr(cmd, &cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/api/health", nil)
	if err != nil {
		rep.add(doctorCheck{name: "server", detail: fmt.Sprintf("bad address %s: %v", addr, err), hint: "pass -a <host:port>"})
		return
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		rep.add(doctorCheck{
			name:   "server",
			detail: fmt.Sprintf("no letsreview server answering at %s", addr),
			hint:   "start one with: letsreview <repo>  (then join it from other repos with: letsreview -a <addr> <repo>)",
		})
		return
	}
	defer resp.Body.Close()
	var body struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&body)
	if resp.StatusCode != http.StatusOK {
		rep.add(doctorCheck{
			name:   "server",
			detail: fmt.Sprintf("%s answered %d at /api/health", addr, resp.StatusCode),
			hint:   "restart the server (letsreview stop, then letsreview <repo>)",
		})
		return
	}
	detail := fmt.Sprintf("running at %s", addr)
	if body.Status != "" {
		detail += fmt.Sprintf(" (status %s)", body.Status)
	}
	if body.Version != "" {
		detail += fmt.Sprintf(", version %s", body.Version)
	}
	rep.add(doctorCheck{name: "server", ok: true, detail: detail})
}

// doctorCheckEnvironment verifies the git tooling and, when it exists, the
// ~/.letsreview directory's permissions (it holds the review database).
func doctorCheckEnvironment(rep *doctorReport) {
	var lines []string
	ok := true
	gitMissing := false

	path, err := exec.LookPath("git")
	if err != nil {
		ok = false
		gitMissing = true
		lines = append(lines, "git not found in PATH")
	} else if v := harnessVersion("git"); v != "" { // same 2s-budget probe
		lines = append(lines, fmt.Sprintf("git at %s (%s)", path, strings.TrimPrefix(v, "git version ")))
	} else {
		lines = append(lines, "git at "+path)
	}

	if home, err := os.UserHomeDir(); err != nil {
		lines = append(lines, "home directory not resolvable — skipped ~/.letsreview check")
	} else {
		dir := filepath.Join(home, ".letsreview")
		st, err := os.Stat(dir)
		switch {
		case os.IsNotExist(err):
			lines = append(lines, fmt.Sprintf("%s does not exist yet (created on first run)", dir))
		case err != nil:
			ok = false
			lines = append(lines, fmt.Sprintf("%s unreadable: %v", dir, err))
		case st.Mode().Perm()&0o077 != 0:
			ok = false
			lines = append(lines, fmt.Sprintf("%s permissions %o are too open (it holds the review database)", dir, st.Mode().Perm()))
		default:
			lines = append(lines, fmt.Sprintf("%s permissions %o", dir, st.Mode().Perm()))
		}
	}

	env := doctorCheck{name: "environment", ok: ok, detail: "git + ~/.letsreview", lines: lines}
	switch {
	case !ok && gitMissing:
		env.hint = "install git (the CLI and pipeline read repositories through it)"
	case !ok:
		env.hint = "tighten the flagged path: chmod 700 ~/.letsreview"
	}
	rep.add(env)
}
