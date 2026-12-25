package layergen

// Review-only execution policy for agent harness subprocesses.
//
// The diff under review is untrusted input. A malicious change must not be
// able to turn a review pass into filesystem writes, data disclosure, or
// arbitrary command execution, so every real runner launch is guarded by
// three layers, enforced outside the prompt:
//
//  1. Adapter capabilities — only harnesses whose installed CLI exposes a
//     real permission-restriction facility may run (agy --sandbox,
//     codex -s read-only). Unknown harnesses and harnesses without such a
//     facility fail closed with an actionable error; there is never a
//     silent fallback to an OpenCode-shaped invocation or to any bypass /
//     auto-approval flag.
//  2. Input staging — agent-facing inputs live in a private per-run
//     directory (0700, contents 0600), so the agent never needs access to
//     the repository, the home directory, or a broad temp directory.
//  3. Bounded execution — the subprocess (and everything it spawns) runs
//     in its own process group inside the staged workspace directory with
//     bounded stdout/stderr and a per-pass timeout; review-only
//     restriction comes from the harness's own sandbox flags (agy
//     --sandbox, codex -s read-only), which the adapter validates.
//
// The prompt-level security policy (prompts/review-policy.txt) is defense
// in depth; it is never claimed to create a sandbox.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/mohammed-io/letsreview/internal/sandbox"
)

// ---------------------------------------------------------------------------
// Second-opinion configuration
// ---------------------------------------------------------------------------

// SecondOpinionMode controls when corroborating second-opinion models run.
type SecondOpinionMode string

const (
	SecondOpinionOff    SecondOpinionMode = "off"
	SecondOpinionAuto   SecondOpinionMode = "auto"
	SecondOpinionAlways SecondOpinionMode = "always"
)

// DefaultSecondOpinionMode is the documented default: no corroborating
// second-opinion models run unless explicitly requested (--second-opinion
// or SECOND_OPINION). The primary passes are agy only.
const DefaultSecondOpinionMode = SecondOpinionOff

// ParseSecondOpinionMode validates a --second-opinion value. Unknown modes
// are rejected rather than guessed.
func ParseSecondOpinionMode(s string) (SecondOpinionMode, error) {
	switch SecondOpinionMode(s) {
	case SecondOpinionOff, SecondOpinionAuto, SecondOpinionAlways:
		return SecondOpinionMode(s), nil
	case "":
		return DefaultSecondOpinionMode, nil
	default:
		return "", fmt.Errorf("unknown second-opinion mode %q (want off, auto, or always)", s)
	}
}

// Default second-opinion configurations. The primary passes stay
// agy + gemini-3.8-flash-low; second opinions are opt-in corroborators and
// never run unrequested. No astra on security — the corroborator defaults
// to the terra tier for both passes.
var (
	DefaultSecuritySecond = SecondOpinionConfig{Bin: "agy", Model: "gpt-5.6-terra", Reasoning: "medium"}
	DefaultReviewSecond   = SecondOpinionConfig{Bin: "agy", Model: "gpt-5.6-terra", Reasoning: "medium"}
)

// SecondOpinionConfig names the corroborating model for one analysis pass.
type SecondOpinionConfig struct {
	Bin       string
	Model     string
	Reasoning string
}

// ResolveSecondOpinion applies the documented precedence for one
// second-opinion pass: CLI flag, then the pass's environment variable, then
// the documented default. Bin and model must be configured as a pair —
// setting only one is rejected instead of silently half-defaulted. Reasoning
// accepts the empty string (harness default) or a supported effort level.
func ResolveSecondOpinion(flagBin, flagModel, flagReasoning, envBin, envModel, envReasoning, defBin, defModel, defReasoning string) (SecondOpinionConfig, error) {
	cfg := SecondOpinionConfig{
		Bin:       pickConfigured(flagBin, envBin, defBin),
		Model:     pickConfigured(flagModel, envModel, defModel),
		Reasoning: pickConfigured(flagReasoning, envReasoning, defReasoning),
	}
	userBin := flagBin != "" || envBin != ""
	userModel := flagModel != "" || envModel != ""
	if userBin != userModel {
		return SecondOpinionConfig{}, fmt.Errorf("second-opinion bin and model must be configured together (got bin=%q model=%q)", cfg.Bin, cfg.Model)
	}
	switch cfg.Reasoning {
	case "", "low", "medium", "high":
	default:
		return SecondOpinionConfig{}, fmt.Errorf("unsupported second-opinion reasoning %q (want low, medium, or high)", cfg.Reasoning)
	}
	return cfg, nil
}

func pickConfigured(flagVal, envVal, fallback string) string {
	if flagVal != "" {
		return flagVal
	}
	if envVal != "" {
		return envVal
	}
	return fallback
}

// ---------------------------------------------------------------------------
// Adapter capabilities
// ---------------------------------------------------------------------------

// PromptDelivery names how one harness receives the rendered prompt
// (QALAMIO-61). Bulky payload slots decide their transport through it:
//
//	inline  whole prompt as one argv argument — bounded by ARG_MAX and
//	        (agy) the ~192KB relay truncation; the small-prompt fallback
//	        for every harness
//	fileRef bulky payloads staged as 0600 files under inputs/, the prompt
//	        carries @inputs/<name> references the agent reads with file
//	        tools (agy)
//	attach  whole prompt staged as one 0600 file the harness reads via a
//	        CLI flag (-f), keeping argv independent of prompt size
//	        (opencode run)
//	stdin   whole prompt piped to the child's stdin — argv stays
//	        prompt-free (codex exec appends it as a <stdin> block)
type PromptDelivery string

const (
	PromptInline  PromptDelivery = "inline"
	PromptFileRef PromptDelivery = "fileRef"
	PromptAttach  PromptDelivery = "attach"
	PromptStdin   PromptDelivery = "stdin"
)

// attachPromptPointer is the tiny argv message that accompanies attach
// delivery: the real instructions ride the staged -f file, so the command
// line stays independent of prompt size.
const attachPromptPointer = "Follow the instructions in the attached prompt file."

// HarnessCaps declares what one installed agent harness can enforce. The
// values below come from the installed CLIs' own help text (agy 1.2.8,
// codex exec --help); flags differ by version, so this table deliberately
// lists only facilities those versions actually expose.
type HarnessCaps struct {
	// Name is the canonical harness name.
	Name string
	// StructuredOutput reports whether the harness can enforce a JSON
	// schema on the final answer (agy --json-schema, codex --output-schema).
	StructuredOutput bool
	// ReadOnlySandbox reports whether the harness CLI has a real
	// permission-restriction facility (agy --sandbox, codex -s read-only).
	ReadOnlySandbox bool
	// PromptDelivery decides how the rendered prompt reaches the model
	// (see the PromptDelivery type). RunnerConfig.run branches on it;
	// bootstrap delivery helpers resolve it through runnerCaps.
	PromptDelivery PromptDelivery
	// ReasoningValues lists the reasoning efforts the harness accepts
	// ("" means the harness default and is always allowed).
	ReasoningValues []string
	// argv builds the harness command line. prompt is the full prompt for
	// inline/fileRef delivery, attachPath the staged prompt file for
	// attach delivery; stdin delivery uses neither — run() pipes the
	// prompt to the child's stdin. It must never include a bypass or
	// auto-approval flag.
	argv func(c RunnerConfig, prompt string, attachPath string) []string
}

// SupportsReasoning reports whether effort is valid for this harness.
func (h HarnessCaps) SupportsReasoning(effort string) bool {
	if effort == "" {
		return true
	}
	for _, v := range h.ReasoningValues {
		if v == effort {
			return true
		}
	}
	return false
}

// harnessCaps resolves a configured binary to its capability set. Unknown
// or unsupported harnesses return an actionable error — they never fall
// back to a guessed invocation shape.
func harnessCaps(bin string) (HarnessCaps, error) {
	base := strings.ToLower(filepath.Base(bin))
	switch {
	case strings.Contains(base, "agy"):
		return HarnessCaps{
			Name:             sandbox.HarnessAgy,
			StructuredOutput: true,
			ReadOnlySandbox:  true,
			PromptDelivery:   PromptFileRef,
			ReasoningValues:  []string{"low", "medium", "high"},
			argv: func(c RunnerConfig, prompt string, attachPath string) []string {
				args := []string{
					"-p", prompt,
					"--model", c.Model,
					"--sandbox",
					"--disable-slash-commands",
					"--add-dir", c.WorkspaceDir,
					"--print-timeout", fmt.Sprintf("%dm", int(c.Timeout.Minutes())),
				}
				if c.Reasoning != "" {
					args = append(args, "--effort", c.Reasoning)
				}
				return args
			},
		}, nil
	case strings.Contains(base, "codex"):
		return HarnessCaps{
			Name:             sandbox.HarnessCodex,
			StructuredOutput: true,
			ReadOnlySandbox:  true,
			// codex exec reads the prompt from stdin and appends it as a
			// <stdin> block, so the full prompt never rides argv (its
			// per-argument size is capped by the OS, unlike a pipe).
			PromptDelivery: PromptStdin,
			// codex has no dedicated reasoning flag; effort rides the
			// config override (-c model_reasoning_effort=...).
			ReasoningValues: []string{"low", "medium", "high", "xhigh"},
			argv: func(c RunnerConfig, prompt string, attachPath string) []string {
				args := []string{
					"exec",
					"-s", "read-only",
					"--ephemeral",
					"--ignore-rules",
					"--skip-git-repo-check",
					"-C", c.WorkspaceDir,
					"-m", c.Model,
				}
				if c.Reasoning != "" {
					args = append(args, "-c", "model_reasoning_effort="+c.Reasoning)
				}
				args = append(args, codexMCPOverrides(c)...)
				return args
			},
		}, nil
	case strings.Contains(base, "opencode"):
		return HarnessCaps{
			Name:             sandbox.HarnessOpencode,
			StructuredOutput: true,
			// No sandbox facility: opencode runs prompts without tool
			// restrictions unless the operator configures them. Review
			// passes inline all inputs and the shared policy forbids the
			// model from executing anything; still, prefer agy/codex
			// when the diff is untrusted.
			ReadOnlySandbox: false,
			// The full prompt rides one staged file attached via -f
			// (verified live: attached content reaches the model); argv
			// carries only the staged path and a tiny pointer.
			PromptDelivery: PromptAttach,
			// Effort rides model variants (provider/model#variant): a set
			// --reasoning appends the variant unless the model id
			// already carries one. Verified live: #low and #minimal
			// accepted, garbage variants rejected with no-route.
			ReasoningValues: []string{"minimal", "low", "medium", "high"},
			argv: func(c RunnerConfig, prompt string, attachPath string) []string {
				model := c.Model
				if c.Reasoning != "" && !strings.Contains(model, "#") {
					model += "#" + c.Reasoning
				}
				return []string{
					"run",
					"-m", model,
					"--format", "json",
					"-f", attachPath,
					attachPromptPointer,
				}
			},
		}, nil
	default:
		return HarnessCaps{}, fmt.Errorf(
			"harness %q cannot enforce review-only execution and fails closed; supported harnesses: agy (1.2.8+: --sandbox), codex (exec -s read-only), opencode (run --format json, no sandbox facility). "+
				"Install a supported harness or point --*-bin at one", bin)
	}
}

// codexMCPOverrides declares the letsreview-append MCP server on the codex
// command line (QALAMIO-77 rev 2). Codex stages no config file —
// relocating CODEX_HOME would move auth — so the argv carries the server
// as inline -c TOML overrides, pinned to the same resolved binary the
// staged configs declare:
//
//	-c mcp_servers.letsreview-append.command=/abs/bin
//	-c mcp_servers.letsreview-append.args=["serve","--sandbox","/runDir"]
//
// The -c value is parsed as TOML with a literal-string fallback
// (codex-cli --help): an absolute path never parses as TOML, so the
// unquoted command rides the documented string fallback, while the args
// value is an inline TOML array. Two -c flags sharing the
// mcp_servers.<name> table merge — verified live against codex-cli
// 0.157.1 via `codex mcp get letsreview-append -c ...`, which shows
// command and args together; the single-inline-table form
// `-c mcp_servers.<name>={ command = "...", args = [...] }` works too,
// but the split form matches the docs' own dotted-leaf examples.
// Overrides ride only when the staging funnel pinned the run (display-only
// configs and tests leave the fields empty, keeping today's argv).
func codexMCPOverrides(c RunnerConfig) []string {
	if c.sandboxDir == "" || c.appendBin == "" {
		return nil
	}
	argsJSON, err := json.Marshal(sandbox.AppendServeArgs(c.sandboxDir))
	if err != nil {
		return nil // []string marshaling cannot fail; guarded for symmetry
	}
	return []string{
		"-c", "mcp_servers." + sandbox.AppendServerName + ".command=" + c.appendBin,
		"-c", "mcp_servers." + sandbox.AppendServerName + ".args=" + string(argsJSON),
	}
}

// harnessDisplayName returns the canonical harness name for display, or
// the binary base name when the harness is unsupported (validation
// elsewhere fails closed on those before any launch).
func harnessDisplayName(bin string) string {
	if caps, err := harnessCaps(bin); err == nil {
		return caps.Name
	}
	return filepath.Base(bin)
}

// unwrapOpencodeJSONL extracts the model's answer text from opencode's
// --format json event stream: one JSON object per line, answer text in
// {"type":"text","part":{"text":"..."}} events. Lines that are not text
// events are ignored. An empty result returns the raw output untouched so
// the normal parsers report the real failure instead of a confusing
// empty-input error.
func unwrapOpencodeJSONL(out string) string {
	var b strings.Builder
	found := false
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var ev struct {
			Type string `json:"type"`
			Part struct {
				Text string `json:"text"`
			} `json:"part"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		if ev.Type == "text" && ev.Part.Text != "" {
			b.WriteString(ev.Part.Text)
			found = true
		}
	}
	if !found {
		return out
	}
	return b.String()
}

// rejectRepoRelativeBin refuses agent binaries that live inside the
// repository under review: untrusted repo content must never select the
// executable (nor its plugins, hooks, or MCP config). A bare binary name
// resolves through PATH (never the server's working directory), so starting
// the server from inside the reviewed repo can't falsely trip the check;
// only the binary that would actually execute counts.
func rejectRepoRelativeBin(bin, repoPath string) error {
	if bin == "" || repoPath == "" {
		return nil
	}
	absBin := bin
	if strings.ContainsRune(bin, os.PathSeparator) {
		resolved, err := filepath.Abs(bin)
		if err != nil {
			return fmt.Errorf("resolve agent bin: %w", err)
		}
		absBin = resolved
	} else if resolved, err := exec.LookPath(bin); err == nil {
		absBin = resolved
	}
	absRepo, err := filepath.Abs(repoPath)
	if err != nil {
		return nil // repo path problems surface elsewhere
	}
	if withinPath(absRepo, absBin) {
		return fmt.Errorf("refusing to run agent binary %s from inside the reviewed repository", bin)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Input staging
// ---------------------------------------------------------------------------

// stageRunDir creates the private per-run directory holding the staged
// agent-facing inputs (inputs/, mode 0700) and the agent-writable output
// directory (output/, mode 0700). It delegates to sandbox.Bootstrap — the
// single lifecycle owner — so the tree layout (including the pre-created
// empty output/result.jsonl) always matches the staging funnel. Nothing
// else in the temp tree belongs to the run.
func stageRunDir() (runDir, inputsDir, outputDir string, err error) {
	sb, err := sandbox.Bootstrap(nil)
	if err != nil {
		return "", "", "", err
	}
	return sb.Dir, sb.InputsDir, sb.OutputDir, nil
}

// stageFile writes one agent-facing input into dir with 0600 permissions.
// It delegates to sandbox.StageFile: names must be plain relative
// filenames, and path separators, "..", and control characters are
// rejected so a hostile name cannot escape the staged directory or smuggle
// terminal escapes into displayed paths.
func stageFile(dir, name string, data []byte) (string, error) {
	return sandbox.StageFile(dir, name, data)
}

// rejectControlChars refuses control characters (and the Unicode bidi
// overrides that can visually reorder paths) in displayed/staged paths.
// It delegates to sandbox.RejectControlChars, the single owner of the
// path-safety checks.
func rejectControlChars(s string) error {
	return sandbox.RejectControlChars(s)
}

// withinPath reports whether path is root or lies under root, after both
// are made absolute and cleaned. It delegates to sandbox.WithinPath.
// Symlink resolution is the caller's job; staging never creates symlinks,
// and reads outside the staged root are denied by the OS profile
// regardless of what a symlink points at.
func withinPath(root, path string) bool {
	return sandbox.WithinPath(root, path)
}

// ---------------------------------------------------------------------------
// Output bounding and secret redaction
// ---------------------------------------------------------------------------

// redactSecrets masks secret-shaped values before they reach error
// messages or logs. Only the shape of the assignment is kept.
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(api[_-]?key|token|secret|password|passwd|authorization)\s*[:=]\s*\S+`),
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
	regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`),
}

func redactSecrets(s string) string {
	for _, re := range secretPatterns {
		s = re.ReplaceAllStringFunc(s, func(string) string {
			return "[REDACTED]"
		})
	}
	return s
}
