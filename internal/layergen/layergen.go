// Package layergen runs the change-stack review pipeline: it renders the
// repo's review diff to a file, asks configured AI agent harnesses for three
// passes — fast layering, whole-diff security analysis, strict code review —
// and writes the resulting layers-output.json / security-output.json /
// review-output.json plus the merged findings-output.json that the server
// consumes via --layers-json / --findings-json.
package layergen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// jsonIndent re-indents compact or mixed JSON for stable, diffable output.
func jsonIndent(w *strings.Builder, data []byte) error {
	var buf bytes.Buffer
	if err := json.Indent(&buf, data, "", "  "); err != nil {
		return err
	}
	w.Write(buf.Bytes())
	w.WriteString("\n")
	return nil
}

// Runner defaults. Every pass resolves its harness/model through the same
// precedence (per-pass flag > shared flag > per-pass env > shared env >
// default); all three passes default to agy + gemini-3.8-flash-low.
const (
	DefaultBin   = "agy"
	DefaultModel = "gemini-3.8-flash-low"
	DefaultTime  = 30 * time.Minute

	// DefaultLayersBin/Model select the layering pass harness. Currently
	// the same agy/gemini default as the other passes; override with
	// --layers-bin/--layers-model (LAYERS_BIN/LAYERS_MODEL).
	DefaultLayersBin   = DefaultBin
	DefaultLayersModel = DefaultModel
)

// AgentRunner runs one pipeline pass: it receives the fully-rendered prompt
// and returns the agent's raw stdout, which must contain the pass's JSON
// object (usually inside a fenced block). RunnerConfig is the subprocess
// implementation; tests inject fakes through this interface.
type AgentRunner interface {
	Run(ctx context.Context, prompt string) (string, error)
}

// RunnerConfig describes the AI agent CLI invocation.
type RunnerConfig struct {
	// Bin selects the agent harness CLI. Only harnesses whose installed
	// CLI can enforce review-only execution are supported (agy, codex);
	// unknown harnesses fail closed. Default: LAYER_BIN or "agy".
	Bin string
	// Model id passed to the CLI. Default: LAYER_MODEL.
	Model string
	// DiffPath is the absolute path to the staged unified diff file
	// inside the private run directory.
	DiffPath string
	// WorkspaceDir is the staged inputs directory the harness is allowed
	// to read (agy --add-dir, codex -C). Defaults to DiffPath's directory.
	WorkspaceDir string
	// RepoPath, when set, is the reviewed repository: agent binaries
	// resolved inside it are rejected.
	RepoPath string
	// Reasoning optionally selects a reasoning effort (e.g. for
	// second-opinion passes). Validated against the harness's supported
	// values; empty means the harness default.
	Reasoning string
	// ScratchDir is the only directory the agent may write (logs, temp).
	ScratchDir string
	// Timeout bounds the agent run. Default 30m.
	Timeout time.Duration
}

func (c RunnerConfig) withDefaults() RunnerConfig {
	if c.Bin == "" {
		c.Bin = os.Getenv("LAYER_BIN")
	}
	if c.Bin == "" {
		c.Bin = DefaultBin
	}
	if c.Model == "" {
		c.Model = os.Getenv("LAYER_MODEL")
	}
	if c.Model == "" {
		c.Model = DefaultModel
	}
	if c.Timeout <= 0 {
		c.Timeout = DefaultTime
	}
	if c.WorkspaceDir == "" {
		c.WorkspaceDir = filepath.Dir(c.DiffPath)
	}
	return c
}

// argsFor builds the review-only CLI invocation for the configured
// harness. The harness must be explicitly supported (see harnessCaps);
// unsupported or unknown harnesses return an error instead of falling back
// to a guessed invocation shape. The returned argv never contains a bypass
// or auto-approval flag:
//
//	agy    -p <prompt> --model <m> --sandbox --disable-slash-commands --add-dir <staged> [--effort <e>] --print-timeout <Nm>
//	codex  exec -s read-only --ephemeral --ignore-rules --skip-git-repo-check -C <staged> -m <m> <prompt>
func (c RunnerConfig) argsFor(prompt string) ([]string, error) {
	caps, err := harnessCaps(c.Bin)
	if err != nil {
		return nil, err
	}
	if !caps.SupportsReasoning(c.Reasoning) {
		return nil, fmt.Errorf("harness %s does not support reasoning %q", caps.Name, c.Reasoning)
	}
	return caps.argv(c, prompt), nil
}

// Run implements AgentRunner.
func (c RunnerConfig) Run(ctx context.Context, prompt string) (string, error) {
	return c.run(ctx, prompt)
}

// PickBin resolves the binary for one pipeline pass: the per-pass flag wins,
// then the shared flag, then the per-pass env, then the shared env, then the
// pass fallback (fast opencode default for layering, shared agy default
// otherwise).
func PickBin(passBin, genericBin, passEnv, genericEnv, fallback string) string {
	if passBin != "" {
		return passBin
	}
	if genericBin != "" {
		return genericBin
	}
	if v := os.Getenv(passEnv); v != "" {
		return v
	}
	if v := os.Getenv(genericEnv); v != "" {
		return v
	}
	if fallback != "" {
		return fallback
	}
	return DefaultBin
}

// PickModel resolves the model id for one pipeline pass with the same
// precedence as PickBin.
func PickModel(passModel, genericModel, passEnv, genericEnv, fallback string) string {
	if passModel != "" {
		return passModel
	}
	if genericModel != "" {
		return genericModel
	}
	if v := os.Getenv(passEnv); v != "" {
		return v
	}
	if v := os.Getenv(genericEnv); v != "" {
		return v
	}
	if fallback != "" {
		return fallback
	}
	return DefaultModel
}

// run executes the agent CLI with the prompt and returns raw stdout.
//
// Enforcement happens here, outside the prompt: the harness must be a
// supported read-only-capable adapter, the binary must not come from the
// reviewed repository, the child runs in its own process group inside the
// staged workspace directory, and on darwin it is wrapped in sandbox-exec
// with reads limited to the staged inputs and harness paths, writes
// limited to the per-run scratch directory, and sockets denied inbound.
// stdout/stderr are bounded, and error tails are secret-redacted.
func (c RunnerConfig) run(ctx context.Context, prompt string) (string, error) {
	c = c.withDefaults()
	caps, err := harnessCaps(c.Bin)
	if err != nil {
		return "", err
	}
	if err := rejectRepoRelativeBin(c.Bin, c.RepoPath); err != nil {
		return "", err
	}
	args, err := c.argsFor(prompt)
	if err != nil {
		return "", err
	}

	bin, argv := c.Bin, args
	spec, err := c.sandboxSpec(caps)
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "darwin" {
		runDir := filepath.Dir(c.WorkspaceDir)
		bin, argv, err = wrapSandbox(c.Bin, args, spec, runDir)
		if err != nil {
			return "", err
		}
	} else if os.Getenv("LETREVIEW_DISABLE_OS_SANDBOX") != "1" {
		// No enforcement facility on this platform: fail closed rather
		// than launching an unsandboxed agent against untrusted input.
		return "", fmt.Errorf("cannot enforce review-only execution on %s: no OS containment facility wired up; supported: darwin (sandbox-exec)", runtime.GOOS)
	}

	ctx, cancel := context.WithTimeout(ctx, c.Timeout+10*time.Second)
	defer cancel()

	return execBounded(ctx, bin, argv, filepath.Dir(c.WorkspaceDir))
}

// execBounded runs bin with args in dir: the child starts in its own
// process group, stdout/stderr are bounded, the group is killed on context
// completion (so harness descendants die with the pass), and error tails
// are secret-redacted.
func execBounded(ctx context.Context, bin string, args []string, dir string) (string, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	sys := &syscall.SysProcAttr{}
	setProcessGroup(sys)
	cmd.SysProcAttr = sys
	// Run from the staged run directory, never the reviewed repository, so
	// harness project-config discovery (AGENTS.md, .mcp.json, hooks in the
	// working directory) cannot pick up untrusted repo files.
	cmd.Dir = dir
	var stdout, stderr limitedBuffer
	stdout.limit = maxStdoutBytes
	stderr.limit = maxStderrBytes
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("%s: %w", bin, err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			tail := lastLines(stderr.String(), 4)
			if tail == "" {
				tail = err.Error()
			}
			return "", fmt.Errorf("%s exited with error: %s", bin, redactSecrets(tail))
		}
	case <-ctx.Done():
		// Kill the whole process group: the harness and any tool
		// subprocesses it spawned.
		if pgid := cmd.Process.Pid; pgid > 0 {
			_ = killProcessGroup(pgid)
		}
		<-done
		tail := lastLines(stderr.String(), 4)
		msg := "canceled or timed out"
		if ctx.Err() == context.DeadlineExceeded {
			msg = "timed out"
		}
		if tail != "" {
			msg += "; " + redactSecrets(tail)
		}
		return "", fmt.Errorf("%s %s", bin, msg)
	}
	return stdout.String(), nil
}

// resolveRealPath returns the symlink-resolved form of dir so profile
// regexes match kernel-resolved paths (/var/... is a symlink to
// /private/var/... on macOS; a mismatched prefix silently denies
// everything). Falls back to the cleaned input when resolution fails.
func resolveRealPath(dir string) string {
	if dir == "" {
		return dir
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved
	}
	return filepath.Clean(dir)
}

// sandboxSpec builds the OS containment profile for this launch. Reads:
// staged inputs, the harness binary's own directory, agent config roots,
// and system paths. Writes: the per-run scratch directory only. Exec: /bin,
// /usr/bin, and the harness's own directory. Network stays open only for
// hosted-inference harnesses (the configured provider transport); a
// blanket ban would break the configured provider, which the policy
// forbids.
func (c RunnerConfig) sandboxSpec(caps HarnessCaps) (sandboxSpec, error) {
	binDir := ""
	if resolved, err := filepath.Abs(c.Bin); err == nil {
		binDir = filepath.Dir(resolved)
	}
	readRoots := append([]string{resolveRealPath(c.WorkspaceDir), resolveRealPath(c.ScratchDir)}, darwinSystemReadRoots...)
	readRoots = append(readRoots, agentConfigReadRoots()...)
	if binDir != "" {
		readRoots = append(readRoots, resolveRealPath(binDir))
	}
	writeRoots := []string{}
	if c.ScratchDir != "" {
		writeRoots = append(writeRoots, resolveRealPath(c.ScratchDir))
	}
	execRoots := []string{"/bin", "/usr/bin"}
	if binDir != "" {
		execRoots = append(execRoots, resolveRealPath(binDir))
	}
	return sandboxSpec{
		ReadRoots:    readRoots,
		WriteRoots:   writeRoots,
		ExecRoots:    execRoots,
		AllowNetwork: caps.HostedInference,
	}, nil
}

// maxStdoutBytes bounds captured model output; maxStderrBytes bounds the
// buffer error tails are sliced from. Both prevent a hostile agent from
// exhausting memory with unbounded streams.
const (
	maxStdoutBytes = 32 << 20
	maxStderrBytes = 64 << 10
)

// limitedBuffer caps the bytes a subprocess can push into memory. Once the
// limit is hit further writes are counted but dropped.
type limitedBuffer struct {
	buf      bytes.Buffer
	limit    int
	overflow int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.limit {
		room := b.limit - b.buf.Len()
		if room > 0 {
			b.buf.Write(p[:room])
		}
		b.overflow += len(p) - max(0, room)
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) String() string {
	if b.overflow > 0 {
		return b.buf.String() + fmt.Sprintf("\n[output truncated: %d bytes dropped]", b.overflow)
	}
	return b.buf.String()
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

var fenceRe = regexp.MustCompile("(?s)```(?:json)?\\s*(.*?)```")

// extractJSON pulls the first parsable JSON object out of model output,
// preferring fenced blocks (last fence first, like the pipeline script),
// falling back to the outermost {...} in the raw text.
func extractJSON(text string) ([]byte, error) {
	matches := fenceRe.FindAllStringSubmatch(text, -1)
	for i := len(matches) - 1; i >= 0; i-- {
		body := matches[i][1]
		if obj, ok := sliceObject(body); ok {
			return obj, nil
		}
	}
	if obj, ok := sliceObject(text); ok {
		return obj, nil
	}
	return nil, errors.New("no JSON object found in model output")
}

// sliceObject returns the {...} span from the first { to the last } if it
// parses as JSON.
func sliceObject(s string) ([]byte, bool) {
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start == -1 || end <= start {
		return nil, false
	}
	obj := []byte(s[start : end+1])
	if !json.Valid(obj) {
		return nil, false
	}
	return obj, true
}
