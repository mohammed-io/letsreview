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
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
// default); all four passes default to agy + gemini-3.8-flash-low.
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

// StreamedRunner is implemented by runners that can surface raw harness
// stdout while the subprocess runs — the live CI-style pass log. The sink
// is per-invocation state: set it immediately before Run, clear after.
type StreamedRunner interface {
	AgentRunner
	SetOutputSink(w io.Writer)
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
	// OutputDir is the only directory the agent may write (logs, temp).
	OutputDir string
	// Timeout bounds the agent run. Default 30m.
	Timeout time.Duration

	// sandboxDir and appendBin are pinned by the staging funnel
	// (Options.runnersFor) once the run workspace exists: sandboxDir is
	// the run directory root, appendBin the resolved absolute
	// letsreview-append binary the sandbox staged configs declare. When
	// both are set, the codex argv builder declares the append MCP server
	// with inline -c overrides (QALAMIO-77 rev 2); unset keeps today's
	// argv (display-only configs, tests).
	sandboxDir string
	appendBin  string

	// pass names the pipeline pass this runner serves. It scopes the
	// staged prompt filename for attach delivery (opencode): the parallel
	// tier shares one inputs directory, so two passes must never stage
	// the same file. Set by execFor; zero-value runners fall back to a
	// generic name (test/display configs only).
	pass PassName

	// sink receives raw stdout while the subprocess runs (live pass
	// logs). Set via SetOutputSink; value semantics keep it out of
	// comparisons and copies never share it across invocations.
	sink io.Writer
}

// SetOutputSink wires the live stdout sink (StreamedRunner). Nil disables.
func (c *RunnerConfig) SetOutputSink(w io.Writer) { c.sink = w }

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
// to a guessed invocation shape. The prompt rides per the harness's
// PromptDelivery — inline in argv for fileRef (agy), piped to stdin for
// codex, staged into a file for opencode — so the returned argv never
// contains a bypass or auto-approval flag:
//
//	agy       -p <prompt> --model <m> --sandbox --disable-slash-commands --add-dir <staged> [--effort <e>] --print-timeout <Nm>
//	codex     exec -s read-only --ephemeral --ignore-rules --skip-git-repo-check -C <staged> -m <m>   (prompt rides stdin)
//	          [+ -c mcp_servers.letsreview-append.command=<bin>
//	             -c mcp_servers.letsreview-append.args=["serve","--sandbox","<run>"] when the funnel pinned the run]
//	opencode  run -m <m[#variant]> --format json -f <staged prompt> <pointer>   (prompt rides the staged file)
func (c RunnerConfig) argsFor(prompt string) ([]string, error) {
	caps, err := harnessCaps(c.Bin)
	if err != nil {
		return nil, err
	}
	args, _, _, err := c.deliveryPlan(caps, prompt)
	return args, err
}

// deliveryPlan resolves one rendered prompt's transport (QALAMIO-61): the
// argv, the bytes to pipe to the child's stdin (nil when unused), and for
// attach delivery the absolute staged prompt file that run() writes before
// launch. The budget checks bound the bytes that actually carry the
// prompt — argv for inline/fileRef, stdin for stdin — never a transport
// that no longer sees them.
func (c RunnerConfig) deliveryPlan(caps HarnessCaps, prompt string) (args []string, stdin io.Reader, attachPath string, err error) {
	if !caps.SupportsReasoning(c.Reasoning) {
		return nil, nil, "", fmt.Errorf("harness %s does not support reasoning %q", caps.Name, c.Reasoning)
	}
	switch caps.PromptDelivery {
	case PromptInline, PromptFileRef:
		// The prompt rides argv, so its size is bounded twice: ARG_MAX
		// and (agy) the ~192KB relay truncation. Past the budget the
		// output schema silently falls off and the model improvises a
		// wrong-shaped answer — fail loudly instead. Bulky payloads must
		// ride staged @-references (see bootstrap.go), never inline.
		if len(prompt) > maxAgyInlinePromptBytes {
			return nil, nil, "", fmt.Errorf("%s inline prompt is %d bytes (budget %d): stage bulky payloads as files instead", caps.Name, len(prompt), maxAgyInlinePromptBytes)
		}
		return caps.argv(c, prompt, ""), nil, "", nil
	case PromptStdin:
		// Stdin bypasses ARG_MAX entirely, so this bound is a runaway
		// guard (32x the argv budget), not a relay limit: a prompt past
		// it means payload bounding upstream failed.
		if len(prompt) > maxStdinPromptBytes {
			return nil, nil, "", fmt.Errorf("%s stdin prompt is %d bytes (budget %d): trim the staged payloads", caps.Name, len(prompt), maxStdinPromptBytes)
		}
		// The prompt never touches argv; run() pipes it to the child's
		// stdin, where codex exec appends it as a <stdin> block.
		return caps.argv(c, "", ""), strings.NewReader(prompt), "", nil
	case PromptAttach:
		// run() stages the full prompt as one 0600 file under the inputs
		// directory (the same dir agy's @refs live in); argv carries only
		// the staged path and a tiny pointer.
		path := filepath.Join(c.withDefaults().WorkspaceDir, c.stagedPromptName())
		return caps.argv(c, "", path), nil, path, nil
	default:
		return nil, nil, "", fmt.Errorf("harness %s declares unknown prompt delivery %q", caps.Name, caps.PromptDelivery)
	}
}

// stagedPromptName is the inputs/ filename attach delivery stages the full
// rendered prompt under. It is pass-scoped because the parallel tier's
// passes share one inputs directory and stage concurrently.
func (c RunnerConfig) stagedPromptName() string {
	if c.pass == "" {
		return "prompt.txt"
	}
	return "prompt-" + string(c.pass) + ".txt"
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
// supported read-only-capable adapter whose own sandbox flags (agy
// --sandbox, codex -s read-only) restrict the model to the staged
// workspace, the binary must not come from the reviewed repository, and
// the child runs in its own process group inside the staged workspace
// directory. stdout/stderr are bounded, and error tails are
// secret-redacted.
func (c RunnerConfig) run(ctx context.Context, prompt string) (string, error) {
	c = c.withDefaults()
	caps, err := harnessCaps(c.Bin)
	if err != nil {
		return "", err
	}
	if err := rejectRepoRelativeBin(c.Bin, c.RepoPath); err != nil {
		return "", err
	}
	args, stdin, attachPath, err := c.deliveryPlan(caps, prompt)
	if err != nil {
		return "", err
	}
	if attachPath != "" {
		// Attach delivery: the full rendered prompt rides one staged 0600
		// file under the inputs directory; the argv pointer stays tiny.
		if _, err := stageFile(c.WorkspaceDir, filepath.Base(attachPath), []byte(prompt)); err != nil {
			return "", fmt.Errorf("stage prompt file: %w", err)
		}
	}

	ctx, cancel := context.WithTimeout(ctx, c.Timeout+10*time.Second)
	defer cancel()

	out, err := execBounded(ctx, c.Bin, args, filepath.Dir(c.WorkspaceDir), c.sink, stdin)
	if err != nil {
		return "", err
	}
	if caps.Name == "opencode" {
		out = unwrapOpencodeJSONL(out)
	}
	return out, nil
}

// execBounded runs bin with args in dir: the child starts in its own
// process group, stdout/stderr are bounded, the group is signalled on
// context completion (SIGTERM first via cmd.Cancel, SIGKILL after
// cmd.WaitDelay — a cancelled pass lets the harness flush before it dies),
// and error tails are secret-redacted. stream, when non-nil, receives raw
// stdout chunks while the subprocess runs (live pass logs). stdin, when
// non-nil, is piped to the child's standard input (stdin prompt delivery);
// the copy is bounded by the reader, never by argv.
func execBounded(ctx context.Context, bin string, args []string, dir string, stream io.Writer, stdin io.Reader) (string, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	sys := &syscall.SysProcAttr{}
	setProcessGroup(sys)
	cmd.SysProcAttr = sys
	// Run from the staged run directory, never the reviewed repository, so
	// harness project-config discovery (AGENTS.md, .mcp.json, hooks in the
	// working directory) cannot pick up untrusted repo files.
	cmd.Dir = dir
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var stdout, stderr limitedBuffer
	stdout.limit = maxStdoutBytes
	stderr.limit = maxStderrBytes
	if stream != nil {
		cmd.Stdout = io.MultiWriter(&stdout, stream)
	} else {
		cmd.Stdout = &stdout
	}
	cmd.Stderr = &stderr
	// Cancel gracefully: the whole group gets SIGTERM (cmd.Cancel fires on
	// ctx completion), and the stdlib escalates to SIGKILL after WaitDelay.
	cmd.Cancel = func() error { return terminateProcessGroup(cmd.Process.Pid) }
	cmd.WaitDelay = 3 * time.Second
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("%s: %w", bin, err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			// stderr first, but opencode (and friends) report provider
			// errors (quota, no-route) as JSON on stdout — fall back to
			// the stdout tail so failures carry a real cause.
			tail := lastLines(stderr.String(), 4)
			if tail == "" {
				tail = lastLines(stdout.String(), 4)
			}
			if tail == "" {
				tail = err.Error()
			}
			return "", fmt.Errorf("%s exited with error: %s", bin, redactSecrets(tail))
		}
	case <-ctx.Done():
		// cmd.Cancel already SIGTERMed the group; the stdlib escalates the
		// direct child to SIGKILL after WaitDelay. Descendants ignoring
		// SIGTERM are swept with a group-wide SIGKILL after the grace
		// window.
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			if pgid := cmd.Process.Pid; pgid > 0 {
				_ = killProcessGroup(pgid)
			}
			<-done
		}
		tail := lastLines(stderr.String(), 4)
		if tail == "" {
			// Provider errors (quota, no-route) ride stdout (opencode and
			// friends); the trap/exit output of a stopped harness does too.
			tail = lastLines(stdout.String(), 4)
		}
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
