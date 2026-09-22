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
//  3. OS-level containment — on darwin the subprocess (and everything it
//     spawns) runs under sandbox-exec with a generated profile: reads are
//     limited to the staged inputs plus harness/system paths, writes are
//     limited to a per-run scratch directory, and inbound sockets are
//     denied. Hosted-inference runners keep outbound network for the
//     configured provider transport; local-only runners get no network.
//
// The prompt-level security policy (prompts/review-policy.txt) is defense
// in depth; it is never claimed to create a sandbox.

import (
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

// DefaultSecondOpinionMode is the documented default: second opinions run
// only for Go-detected sensitive surfaces or qualifying primary candidates
// (the trigger rules arrive with the execution work in a later task).
const DefaultSecondOpinionMode = SecondOpinionAuto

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
// agy + gemini-3.8-flash-low; second opinions are corroborators with their
// own defaults, never silent fallbacks.
var (
	DefaultSecuritySecond = SecondOpinionConfig{Bin: "agy", Model: "gpt-6-astra", Reasoning: "high"}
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
	// ReasoningValues lists the reasoning efforts the harness accepts
	// ("" means the harness default and is always allowed).
	ReasoningValues []string
	// HostedInference reports whether reaching the configured model
	// provider requires outbound network access. Local-only runners keep
	// network denied at the OS level.
	HostedInference bool
	// argv builds the harness command line. It must never include a
	// bypass or auto-approval flag.
	argv func(c RunnerConfig, prompt string) []string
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
			ReasoningValues:  []string{"low", "medium", "high"},
			HostedInference:  true,
			argv: func(c RunnerConfig, prompt string) []string {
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
			// codex has no CLI reasoning-effort flag; the model choice
			// carries it, so only the harness default ("") is accepted.
			ReasoningValues: nil,
			HostedInference: true,
			argv: func(c RunnerConfig, prompt string) []string {
				return []string{
					"exec",
					"-s", "read-only",
					"--ephemeral",
					"--ignore-rules",
					"--skip-git-repo-check",
					"-C", c.WorkspaceDir,
					"-m", c.Model,
					prompt,
				}
			},
		}, nil
	default:
		return HarnessCaps{}, fmt.Errorf(
			"harness %q cannot enforce review-only execution and fails closed; supported harnesses: agy (1.2.8+: --sandbox), codex (exec -s read-only). "+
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

// rejectRepoRelativeBin refuses agent binaries that live inside the
// repository under review: untrusted repo content must never select the
// executable (nor its plugins, hooks, or MCP config).
func rejectRepoRelativeBin(bin, repoPath string) error {
	if bin == "" || repoPath == "" {
		return nil
	}
	absBin, err := filepath.Abs(bin)
	if err != nil {
		return fmt.Errorf("resolve agent bin: %w", err)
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
// OS-level containment (darwin sandbox-exec)
// ---------------------------------------------------------------------------

// sandboxSpec describes the containment profile for one runner launch.
type sandboxSpec struct {
	// ReadRoots are absolute directory prefixes the agent may read.
	ReadRoots []string
	// WriteRoots are absolute directory prefixes the agent may write.
	WriteRoots []string
	// ExecRoots are absolute directory prefixes the agent may execute.
	ExecRoots []string
	// AllowNetwork permits outbound network (hosted inference transport).
	// When false, all networking is denied.
	AllowNetwork bool
}

// System read roots every harness needs on darwin.
var darwinSystemReadRoots = []string{
	"/usr", "/bin", "/sbin", "/Library", "/System",
	"/etc", "/private/etc", "/private/var/db", "/private/var/run", "/dev",
}

// agentConfigReadRoots returns the harness-owned config roots under home
// that the installed CLI must be able to read (auth, model catalogs).
// Writes stay denied: a malicious diff must not poison future harness
// configuration.
func agentConfigReadRoots() []string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	return []string{
		filepath.Join(home, ".agy"),
		filepath.Join(home, ".codex"),
		filepath.Join(home, ".config"),
		filepath.Join(home, ".local"),
		filepath.Join(home, "Library", "Application Support"),
	}
}

// darwinReadDenyRoots are the broad prefixes reads are denied under.
// An UNFILTERED (deny file-read-data) crashes sandbox-exec on current
// macOS (SIGABRT at apply time), but filtered denies are safe. Anything
// outside these prefixes falls through to (allow default); everything
// sensitive an agent could reach lives under one of them.
var darwinReadDenyRoots = []string{
	"/Users", "/private/var", "/var", "/private/tmp", "/tmp",
	"/Volumes", "/opt", "/Applications", "/home",
}

// sbplPath renders a literal path filter value. Raw quotes: these are
// plain filesystem paths, and %q would double-escape any backslash.
func sbplPath(dir string) string {
	return `"` + filepath.Clean(dir) + `"`
}

// profile renders the sandbox-exec profile. SBPL rules are last-match-wins,
// so each filtered deny comes first and the allowlisted roots follow it:
// the agent reads and executes only the allowed roots, writes only the
// scratch root, binds no sockets, and reaches the network only when the
// configured transport needs it.
func (s sandboxSpec) profile() string {
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n")
	for _, root := range darwinReadDenyRoots {
		fmt.Fprintf(&b, "(deny file-read-data (subpath %s))\n", sbplPath(root))
	}
	for _, root := range s.ReadRoots {
		fmt.Fprintf(&b, "(allow file-read-data (subpath %s))\n", sbplPath(resolveRealPath(root)))
	}
	b.WriteString("(allow file-read-metadata)\n")
	b.WriteString("(deny file-write*)\n")
	for _, root := range s.WriteRoots {
		fmt.Fprintf(&b, "(allow file-write* (subpath %s))\n", sbplPath(resolveRealPath(root)))
	}
	b.WriteString("(deny process-exec*)\n")
	for _, root := range s.ExecRoots {
		fmt.Fprintf(&b, "(allow process-exec (subpath %s))\n", sbplPath(resolveRealPath(root)))
	}
	b.WriteString("(deny network-bind)\n(deny network-inbound)\n")
	if s.AllowNetwork {
		// Hosted inference needs the provider transport, including DNS.
		b.WriteString("(allow network-outbound)\n")
		b.WriteString(`(allow network-outbound (remote unix-socket (path-literal "/private/var/run/mDNSResponder")))` + "\n")
	} else {
		b.WriteString("(deny network-outbound)\n")
	}
	return b.String()
}

// wrapSandbox prefixes the harness command with sandbox-exec using the
// generated profile. darwin-only: platforms without an enforcement
// facility must fail closed instead of launching unsandboxed.
func wrapSandbox(bin string, args []string, spec sandboxSpec, runDir string) (string, []string, error) {
	if os.Getenv("LETREVIEW_DISABLE_OS_SANDBOX") == "1" {
		// Explicit operator override for environments where sandbox-exec
		// is unavailable (CI containers). Never the default; the harness
		// facility (--sandbox / -s read-only) still applies.
		return bin, args, nil
	}
	profilePath := filepath.Join(runDir, "sandbox-profile.sb")
	if err := os.WriteFile(profilePath, []byte(spec.profile()), 0o600); err != nil {
		return "", nil, fmt.Errorf("write sandbox profile: %w", err)
	}
	wrapper, err := exec.LookPath("sandbox-exec")
	if err != nil {
		return "", nil, fmt.Errorf("cannot enforce review-only execution: sandbox-exec not found; set LETREVIEW_DISABLE_OS_SANDBOX=1 only on machines you control")
	}
	// -f takes the profile file (-p would inline it as a string).
	return wrapper, append([]string{"-f", profilePath, bin}, args...), nil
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
