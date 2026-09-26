package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDebugHarnessesBySource(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	global := filepath.Join(home, ".letsreview", "config.toml")
	os.MkdirAll(filepath.Dir(global), 0o700)
	os.WriteFile(global, []byte("[harness]\nname = \"globalmiss\"\n\n[second_opinion.security]\nname  = \"secmiss\"\nmodel = \"m\"\n"), 0o600)
	repo := t.TempDir()
	project := filepath.Join(repo, ".letsreview", "config.toml")
	os.MkdirAll(filepath.Dir(project), 0o700)
	os.WriteFile(project, []byte("[harness.review]\nname = \"projmiss\"\n"), 0o600)

	names, bySrc, err := HarnessesBySource(repo)
	t.Logf("err=%v names=%v bySrc=%v", err, names, bySrc)
	cfg, err := Load(repo)
	t.Logf("load err=%v sec=%+v harness=%+v", err, cfg.SecondOpinion, cfg.Harness)
}
