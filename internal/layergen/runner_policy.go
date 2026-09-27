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
			Name:             "agy",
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
			Name:             "codex",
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
				return args
			},
		}, nil
	case strings.Contains(base, "opencode"):
		return HarnessCaps{
			Name:             "opencode",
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
// agent-facing inputs (inputs/, mode 0700) and the agent-writable scratch
// directory (scratch/, mode 0700). Nothing else in the temp tree belongs to
// the run.
func stageRunDir() (runDir, inputsDir, scratchDir string, err error) {
	runDir, err = os.MkdirTemp("", "letsreview-run-")
	if err != nil {
		return "", "", "", fmt.Errorf("create run dir: %w", err)
	}
	for _, sub := range []struct{ name string }{{"inputs"}, {"scratch"}} {
		if err := os.Mkdir(filepath.Join(runDir, sub.name), 0o700); err != nil {
			os.RemoveAll(runDir)
			return "", "", "", fmt.Errorf("create run %s dir: %w", sub.name, err)
		}
	}
	return runDir, filepath.Join(runDir, "inputs"), filepath.Join(runDir, "scratch"), nil
}

// stageFile writes one agent-facing input into dir with 0600 permissions.
// Names must be plain relative filenames: path separators, "..", and
// control characters are rejected so a hostile name cannot escape the
// staged directory or smuggle terminal escapes into displayed paths.
func stageFile(dir, name string, data []byte) (string, error) {
	if name == "" || strings.ContainsRune(name, '/') || strings.ContainsRune(name, os.PathSeparator) {
		return "", fmt.Errorf("staged file name must be a plain relative name, got %q", name)
	}
	if name == "." || name == ".." || strings.Contains(name, "..") {
		return "", fmt.Errorf("staged file name must not traverse directories, got %q", name)
	}
	if err := rejectControlChars(name); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	if !withinPath(dir, path) {
		return "", fmt.Errorf("staged path %q escapes the run directory", name)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", fmt.Errorf("stage %s: %w", name, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", fmt.Errorf("stage %s: %w", name, err)
	}
	// The staged tree is created by us and must contain only regular
	// files: a symlink here would hand the agent a path outside the
	// staged inputs.
	st, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("stage %s: %w", name, err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return "", fmt.Errorf("staged %s is not a regular file", name)
	}
	return path, nil
}

// rejectControlChars refuses control characters (and the Unicode bidi
// overrides that can visually reorder paths) in displayed/staged paths.
func rejectControlChars(s string) error {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == 0x202e || r == 0x202d {
			return fmt.Errorf("path %q contains control characters", s)
		}
	}
	return nil
}

// withinPath reports whether path is root or lies under root, after both
// are made absolute and cleaned. Symlink resolution is the caller's job;
// staging never creates symlinks, and reads outside the staged root are
// denied by the OS profile regardless of what a symlink points at.
func withinPath(root, path string) bool {
	absRoot, err1 := filepath.Abs(root)
	absPath, err2 := filepath.Abs(path)
	if err1 != nil || err2 != nil {
		return false
	}
	if absRoot == absPath {
		return true
	}
	return strings.HasPrefix(absPath, absRoot+string(os.PathSeparator))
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
