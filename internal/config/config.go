// Package config loads letsreview's TOML configuration from two files: the
// global ~/.letsreview/config.toml and the per-project
// <repo>/.letsreview/config.toml.
//
// The merged result slots into the CLI's precedence chain between the
// explicitly-set flags above and the environment variables below:
//
//	flag > project file > global file > env > default
//
// The package stays standalone on purpose: it never imports
// internal/layergen or internal/store, so harness names are only checked
// for emptiness here. Validating them against the harness capability table
// (agy, codex, opencode) and applying env/default tiers is the caller's
// job — main.go feeds the values into the existing layergen seam, which
// already fails closed on unsupported harnesses at launch.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// Config is the effective configuration after merging the global and
// project files. Zero values mean "not configured"; callers keep their
// existing env/default behavior underneath the config tier.
type Config struct {
	Server        Server        `toml:"server"`
	DB            DB            `toml:"db"`
	Harness       Harness       `toml:"harness"`
	SecondOpinion SecondOpinion `toml:"second_opinion"`
}

// Server configures the local web server.
type Server struct {
	// Addr is the host:port the HTTP server listens on. Empty keeps the
	// built-in default (127.0.0.1:55492).
	Addr string `toml:"addr"`
}

// DB configures the persistent review store.
type DB struct {
	// Path is the SQLite database file. A leading ~ expands to the home
	// directory and ":memory:" opens an ephemeral in-memory database.
	// Empty defers to internal/store's own resolution (LETSREVIEW_DB env,
	// then ~/.letsreview/letsreview.db).
	Path string `toml:"path"`
}

// Harness configures the agent harnesses that run the review passes.
type Harness struct {
	// Name / Model / Reasoning / Timeout are the shared defaults for every
	// pass. Name must be a harness whose CLI the pipeline can sandbox
	// (agy, codex, opencode) — enforced fail-closed at launch by
	// internal/layergen. Reasoning "" means the harness default; Timeout
	// parses as a Go duration ("30m") and bounds each pass.
	Name      string `toml:"name"`
	Model     string `toml:"model"`
	Reasoning string `toml:"reasoning"`
	Timeout   string `toml:"timeout"`

	// Per-pass overrides; every zero field inherits the shared value.
	Layers   Pass `toml:"layers"`
	Describe Pass `toml:"describe"`
	Security Pass `toml:"security"`
	Review   Pass `toml:"review"`
	Diagrams Pass `toml:"diagrams"`
}

// Pass is one pipeline pass's harness override (name and model, the keys
// the pipeline can vary per pass).
type Pass struct {
	Name  string `toml:"name"`
	Model string `toml:"model"`
}

// SecondOpinion configures the corroborating second-opinion models.
type SecondOpinion struct {
	// Mode is off, auto, or always; the caller validates it together with
	// the flag/env tiers via layergen.ParseSecondOpinionMode.
	Mode string `toml:"mode"`
	// Security / Review name the corroborating harness + model for the
	// security and review passes. Pairs; empty inherits downward to env
	// and the documented defaults.
	Security Pass `toml:"security"`
	Review   Pass `toml:"review"`
}

// globalConfigPath returns the global config file's location. It is a
// variable so tests can redirect ~/.letsreview/config.toml.
var globalConfigPath = func() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".letsreview", "config.toml")
}

// Load reads the global and per-project config files and returns their
// merge: project values override global values, and empty fields inherit
// the global value. A missing file contributes nothing — it is never an
// error — while malformed TOML or unknown keys are hard errors naming the
// offending file.
func Load(projectRepoPath string) (Config, error) {
	cfg := Config{}
	if p := globalConfigPath(); p != "" {
		if err := mergeFile(&cfg, p); err != nil {
			return Config{}, err
		}
	}
	if projectRepoPath != "" {
		if err := mergeFile(&cfg, filepath.Join(projectRepoPath, ".letsreview", "config.toml")); err != nil {
			return Config{}, err
		}
	}
	cfg.DB.Path = expandHome(cfg.DB.Path)
	return cfg, nil
}

// HarnessesBySource collects every harness name set in the global or the
// project config file — the shared [harness] name, any per-pass
// [harness.<pass>] name, and any configured second-opinion pair name — and
// maps each name to the files that set it, highest precedence first
// (project, then global; deduplicated). A missing file contributes
// nothing; a malformed file surfaces as an error so callers can point at
// it. Names are returned in first-appearance order.
func HarnessesBySource(projectRepoPath string) ([]string, map[string][]string, error) {
	type src struct {
		path string
		cfg  Config
	}
	var files []src
	if projectRepoPath != "" {
		p := filepath.Join(projectRepoPath, ".letsreview", "config.toml")
		cfg := Config{}
		if err := mergeFile(&cfg, p); err != nil {
			return nil, nil, err
		}
		files = append(files, src{p, cfg})
	}
	if p := globalConfigPath(); p != "" {
		cfg := Config{}
		if err := mergeFile(&cfg, p); err != nil {
			return nil, nil, err
		}
		files = append(files, src{p, cfg})
	}
	var order []string
	bySrc := map[string][]string{}
	add := func(name, path string) {
		if name == "" {
			return
		}
		if _, ok := bySrc[name]; !ok {
			order = append(order, name)
		}
		for _, p := range bySrc[name] {
			if p == path {
				return
			}
		}
		bySrc[name] = append(bySrc[name], path)
	}
	for _, f := range files {
		add(f.cfg.Harness.Name, f.path)
		add(f.cfg.Harness.Layers.Name, f.path)
		add(f.cfg.Harness.Describe.Name, f.path)
		add(f.cfg.Harness.Security.Name, f.path)
		add(f.cfg.Harness.Review.Name, f.path)
		add(f.cfg.SecondOpinion.Security.Name, f.path)
		add(f.cfg.SecondOpinion.Review.Name, f.path)
	}
	return order, bySrc, nil
}

// mergeFile decodes the TOML file at path strictly (unknown keys are
// rejected, so typos fail loudly) and merges its set fields into cfg.
func mergeFile(cfg *Config, path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read config %s: %w", path, err)
	}
	var file Config
	md, err := toml.NewDecoder(bytes.NewReader(raw)).Decode(&file)
	if err != nil {
		// toml.ParseError messages already carry the input line
		// ("toml: line 2 (last key ...)"), so prefixing the path yields
		// the file:line the user needs.
		return fmt.Errorf("%s: %w", path, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, 0, len(undecoded))
		for _, k := range undecoded {
			keys = append(keys, k.String())
		}
		return fmt.Errorf("%s: unknown config key(s): %s", path, strings.Join(keys, ", "))
	}
	mergeInto(cfg, file)
	return nil
}

// mergeInto applies src's non-empty fields over dst, so a project file can
// override single fields of a fully-populated global file.
func mergeInto(dst *Config, src Config) {
	if src.Server.Addr != "" {
		dst.Server.Addr = src.Server.Addr
	}
	if src.DB.Path != "" {
		dst.DB.Path = src.DB.Path
	}
	if src.Harness.Name != "" {
		dst.Harness.Name = src.Harness.Name
	}
	if src.Harness.Model != "" {
		dst.Harness.Model = src.Harness.Model
	}
	if src.Harness.Reasoning != "" {
		dst.Harness.Reasoning = src.Harness.Reasoning
	}
	if src.Harness.Timeout != "" {
		dst.Harness.Timeout = src.Harness.Timeout
	}
	mergePass(&dst.Harness.Layers, &src.Harness.Layers)
	mergePass(&dst.Harness.Describe, &src.Harness.Describe)
	mergePass(&dst.Harness.Security, &src.Harness.Security)
	mergePass(&dst.Harness.Review, &src.Harness.Review)
	if src.SecondOpinion.Mode != "" {
		dst.SecondOpinion.Mode = src.SecondOpinion.Mode
	}
	mergePass(&dst.SecondOpinion.Security, &src.SecondOpinion.Security)
	mergePass(&dst.SecondOpinion.Review, &src.SecondOpinion.Review)
}

func mergePass(dst, src *Pass) {
	if src.Name != "" {
		dst.Name = src.Name
	}
	if src.Model != "" {
		dst.Model = src.Model
	}
}

// expandHome resolves a leading ~ to the user's home directory.
func expandHome(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~"+string(filepath.Separator)) {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	if path == "~" {
		return home
	}
	return filepath.Join(home, path[2:])
}

// DefaultTOML is the default config file template. `letsreview init`
// writes it verbatim, so it doubles as the key reference; it decodes
// cleanly under the strict rules Load enforces.
func DefaultTOML() string {
	return `[server]
addr = "127.0.0.1:55492"          # host:port the web UI listens on

[db]
path = "~/.letsreview/letsreview.db"  # ~ expands; ":memory:" = ephemeral

# Shared defaults for every pipeline pass (layers, describe, security,
# review).
[harness]
name      = "agy"                    # agy | codex | opencode — claude is not supported
model     = "gemini-3.8-flash-low"   # model id the harness CLI accepts
reasoning = ""                       # low | medium | high — empty = harness default
timeout   = "30m"

# Per-pass overrides. Only name / model may be set here; anything left
# commented inherits from [harness] above. Uncomment to diverge one pass.
[harness.layers]
# name  = "agy"   # agy | codex | opencode — claude is not supported
# model = "gemini-3.8-flash-low"

[harness.describe]
# name  = "agy"   # agy | codex | opencode — claude is not supported
# model = "gemini-3.8-flash-low"

[harness.security]
# name  = "agy"   # agy | codex | opencode — claude is not supported
# model = "gemini-3.8-flash-low"

[harness.review]
# name  = "codex" # agy | codex | opencode — claude is not supported
# model = "gpt-5.6-terra"

# Corroborating second-opinion models for the security and review passes.
# mode: auto runs a second opinion only when a pass warrants corroboration;
# always forces it on every run. Pairs must be complete or not set at all.
[second_opinion]
mode = "off"                       # auto | always | off

[second_opinion.security]
# name  = "agy"   # agy | codex | opencode — claude is not supported
# model = "gpt-5.6-terra"

[second_opinion.review]
# name  = "agy"   # agy | codex | opencode — claude is not supported
# model = "gpt-5.6-terra"
`
}

// WriteDefault writes DefaultTOML() to path and reports whether the file
// was written. Missing parent directories are created with mode 0700; a
// fresh file gets mode 0644. An existing file is never overwritten — the
// one hard rule — unless force is set, so user edits always win: without
// force the call returns an error naming the path. written is true exactly
// when the file was created or overwritten (false always pairs with a
// non-nil error).
func WriteDefault(path string, force bool) (written bool, err error) {
	if !force {
		_, err := os.Stat(path)
		if err == nil {
			return false, fmt.Errorf("%s already exists; use --force to overwrite", path)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("check %s: %w", path, err)
		}
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, fmt.Errorf("create %s: %w", dir, err)
	}
	if err := os.WriteFile(path, []byte(DefaultTOML()), 0o644); err != nil {
		return false, fmt.Errorf("write %s: %w", path, err)
	}
	return true, nil
}
