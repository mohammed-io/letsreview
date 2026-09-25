package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withGlobal redirects the global config file to a path under t.TempDir.
// Empty content means "no global file". Returns the temp home so tests can
// also exercise ~ expansion via HOME.
func withGlobal(t *testing.T, content string) string {
	t.Helper()
	orig := globalConfigPath
	home := t.TempDir()
	path := filepath.Join(home, ".letsreview", "config.toml")
	if content != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatalf("mkdir global config dir: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write global config: %v", err)
		}
	}
	t.Cleanup(func() { globalConfigPath = orig })
	globalConfigPath = func() string { return path }
	return home
}

func withProject(t *testing.T, content string) (repo string) {
	t.Helper()
	repo = t.TempDir()
	if content == "" {
		return repo
	}
	dir := filepath.Join(repo, ".letsreview")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir project config dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write project config: %v", err)
	}
	return repo
}

func TestLoadProjectOverridesGlobal(t *testing.T) {
	repo := withProject(t, `
[server]
addr = "127.0.0.1:60000"

[harness]
model   = "project-model"
timeout = "45m"

[harness.layers]
name  = "agy"
model = "layers-model"

[second_opinion]
review_name = "opencode"
`)
	home := withGlobal(t, `
[server]
addr = "127.0.0.1:50000"

[db]
path = "~/global.db"

[harness]
name      = "codex"
model     = "shared-model"
reasoning = "low"
timeout   = "10m"

[harness.layers]
name = "opencode"

[second_opinion]
mode           = "auto"
security_name  = "codex"
security_model = "sec-model"
review_name    = "codex"
review_model   = "rev-model"
`)
	t.Setenv("HOME", home)

	cfg, err := Load(repo)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	// Project values win where set.
	if cfg.Server.Addr != "127.0.0.1:60000" {
		t.Errorf("addr = %q, want project override", cfg.Server.Addr)
	}
	if cfg.Harness.Model != "project-model" {
		t.Errorf("harness.model = %q, want project override", cfg.Harness.Model)
	}
	if cfg.Harness.Timeout != "45m" {
		t.Errorf("harness.timeout = %q, want project override", cfg.Harness.Timeout)
	}
	if cfg.Harness.Layers.Name != "agy" || cfg.Harness.Layers.Model != "layers-model" {
		t.Errorf("harness.layers = %+v, want project override", cfg.Harness.Layers)
	}
	if cfg.SecondOpinion.ReviewName != "opencode" {
		t.Errorf("second_opinion.review_name = %q, want project override", cfg.SecondOpinion.ReviewName)
	}
	// Global values survive where the project file is empty.
	if cfg.DB.Path != filepath.Join(home, "global.db") {
		t.Errorf("db.path = %q, want inherited global (expanded)", cfg.DB.Path)
	}
	if cfg.Harness.Name != "codex" {
		t.Errorf("harness.name = %q, want inherited global", cfg.Harness.Name)
	}
	if cfg.Harness.Reasoning != "low" {
		t.Errorf("harness.reasoning = %q, want inherited global", cfg.Harness.Reasoning)
	}
	if cfg.SecondOpinion.SecurityModel != "sec-model" {
		t.Errorf("second_opinion.security_model = %q, want inherited global", cfg.SecondOpinion.SecurityModel)
	}
}

func TestLoadInheritsGlobalWhereProjectEmpty(t *testing.T) {
	withGlobal(t, `
[db]
path = "~/global.db"

[harness]
name      = "codex"
model     = "shared-model"
reasoning = "low"
timeout   = "10m"

[harness.layers]
name = "opencode"

[second_opinion]
mode           = "auto"
security_name  = "codex"
security_model = "sec-model"
review_name    = "codex"
review_model   = "rev-model"
`)
	repo := withProject(t, `
[server]
addr = "127.0.0.1:60000"

[harness.layers]
model = "layers-model"
`)

	cfg, err := Load(repo)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.DB.Path != filepath.Join(homeDir(t), "global.db") {
		t.Errorf("db.path = %q, want inherited global with ~ expanded", cfg.DB.Path)
	}
	if cfg.Harness.Name != "codex" {
		t.Errorf("harness.name = %q, want inherited global", cfg.Harness.Name)
	}
	if cfg.Harness.Reasoning != "low" {
		t.Errorf("harness.reasoning = %q, want inherited global", cfg.Harness.Reasoning)
	}
	// Pass tables merge per field: project model, global name.
	if cfg.Harness.Layers.Name != "opencode" || cfg.Harness.Layers.Model != "layers-model" {
		t.Errorf("harness.layers = %+v, want merged per field", cfg.Harness.Layers)
	}
	if cfg.SecondOpinion.Mode != "auto" || cfg.SecondOpinion.SecurityName != "codex" ||
		cfg.SecondOpinion.SecurityModel != "sec-model" || cfg.SecondOpinion.ReviewModel != "rev-model" {
		t.Errorf("second_opinion = %+v, want inherited global", cfg.SecondOpinion)
	}
	// The project file set nothing here.
	if cfg.Harness.Security.Name != "" {
		t.Errorf("harness.security.name = %q, want empty", cfg.Harness.Security.Name)
	}
}

func TestLoadWithoutFilesIsEmptyConfig(t *testing.T) {
	withGlobal(t, "")
	repo := withProject(t, "")

	cfg, err := Load(repo)
	if err != nil {
		t.Fatalf("Load with no files: %v", err)
	}
	if cfg != (Config{}) {
		t.Errorf("expected zero Config, got %+v", cfg)
	}

	// A repo path that does not exist at all is equally fine.
	cfg, err = Load(filepath.Join(repo, "missing", "sub"))
	if err != nil {
		t.Fatalf("Load with missing repo: %v", err)
	}
	if cfg != (Config{}) {
		t.Errorf("expected zero Config, got %+v", cfg)
	}
}

func TestLoadMalformedTOMLErrorNamesPathAndLine(t *testing.T) {
	withGlobal(t, "")
	repo := withProject(t, "[harness]\nname = \n")

	_, err := Load(repo)
	if err == nil {
		t.Fatal("expected malformed TOML to be a hard error")
	}
	wantPath := filepath.Join(repo, ".letsreview", "config.toml")
	if !strings.Contains(err.Error(), wantPath) {
		t.Errorf("error %q must name the config path %s", err, wantPath)
	}
	if !strings.Contains(err.Error(), "line 2") {
		t.Errorf("error %q must name the offending line", err)
	}
}

func TestLoadUnknownKeyIsHardError(t *testing.T) {
	withGlobal(t, "")
	repo := withProject(t, "[harness]\nnam = \"agy\"\n")

	_, err := Load(repo)
	if err == nil {
		t.Fatal("expected unknown key to be a hard error")
	}
	if !strings.Contains(err.Error(), "harness.nam") {
		t.Errorf("error %q must name the unknown key", err)
	}
	if !strings.Contains(err.Error(), "config.toml") {
		t.Errorf("error %q must name the config file", err)
	}
}

func TestLoadExpandsHomeInDBPath(t *testing.T) {
	home := withGlobal(t, "[db]\npath = \"~/.letsreview/letsreview.db\"\n")
	t.Setenv("HOME", home)
	repo := withProject(t, "[db]\npath = \"~/data/reviews.db\"\n")

	cfg, err := Load(repo)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DB.Path != filepath.Join(home, "data", "reviews.db") {
		t.Errorf("db.path = %q, want ~ expanded against HOME", cfg.DB.Path)
	}

	// ":memory:" is a store directive and must pass through untouched.
	repo = withProject(t, "[db]\npath = \":memory:\"\n")
	cfg, err = Load(repo)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DB.Path != ":memory:" {
		t.Errorf("db.path = %q, want :memory: untouched", cfg.DB.Path)
	}

	// Bare ~ expands to the home directory itself.
	repo = withProject(t, "[db]\npath = \"~\"\n")
	cfg, err = Load(repo)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DB.Path != home {
		t.Errorf("db.path = %q, want %s", cfg.DB.Path, home)
	}
}

// TestDefaultTOMLDecodesCleanly pins the shipped template: it must survive
// the strict decode (unknown keys, empty per-pass tables) and carry the
// documented defaults, since `letsreview init` writes it verbatim.
func TestDefaultTOMLDecodesCleanly(t *testing.T) {
	home := withGlobal(t, DefaultTOML())
	t.Setenv("HOME", home)
	repo := withProject(t, "")

	cfg, err := Load(repo)
	if err != nil {
		t.Fatalf("default template must decode: %v", err)
	}
	if cfg.Server.Addr != "127.0.0.1:55492" {
		t.Errorf("addr = %q", cfg.Server.Addr)
	}
	if cfg.DB.Path != filepath.Join(home, ".letsreview", "letsreview.db") {
		t.Errorf("db.path = %q", cfg.DB.Path)
	}
	if cfg.Harness.Name != "agy" || cfg.Harness.Model != "gemini-3.8-flash-low" {
		t.Errorf("harness = %q/%q", cfg.Harness.Name, cfg.Harness.Model)
	}
	if cfg.Harness.Reasoning != "" || cfg.Harness.Timeout != "30m" {
		t.Errorf("reasoning/timeout = %q/%q", cfg.Harness.Reasoning, cfg.Harness.Timeout)
	}
	for _, p := range []Pass{cfg.Harness.Layers, cfg.Harness.Describe, cfg.Harness.Security, cfg.Harness.Review} {
		if p != (Pass{}) {
			t.Errorf("default pass override should be empty, got %+v", p)
		}
	}
	if cfg.SecondOpinion.Mode != "off" {
		t.Errorf("second_opinion.mode = %q", cfg.SecondOpinion.Mode)
	}
	if cfg.SecondOpinion.SecurityName != "agy" || cfg.SecondOpinion.SecurityModel != "gpt-5.6-terra" ||
		cfg.SecondOpinion.ReviewName != "agy" || cfg.SecondOpinion.ReviewModel != "gpt-5.6-terra" {
		t.Errorf("second_opinion = %+v", cfg.SecondOpinion)
	}
}

func homeDir(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("home dir: %v", err)
	}
	return home
}
