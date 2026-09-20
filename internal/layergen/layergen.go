// Package layergen runs the change-stack layering pipeline: it renders the
// repo's review diff to a file, asks a configured AI agent CLI to group it
// into capability layers (and audit findings), and writes the resulting
// layers-output.json / findings-output.json that the server consumes via
// --layers-json / --findings-json.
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
	"strings"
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

// Runner defaults, overridable through the environment like the original
// pipeline script (LAYER_BIN / LAYER_MODEL).
const (
	DefaultBin   = "agy"
	DefaultModel = "gemini-3.8-flash-low"
	DefaultTime  = 30 * time.Minute
)

// RunnerConfig describes the AI agent CLI invocation.
type RunnerConfig struct {
	// Bin is the agent CLI to invoke. "agy" gets gemini-style flags; any
	// other value gets opencode-style flags. Default: LAYER_BIN or "agy".
	Bin string
	// Model id passed to the CLI. Default: LAYER_MODEL.
	Model string
	// DiffPath is the absolute path to the unified git diff file.
	DiffPath string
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
	return c
}

// argsFor mirrors the pipeline's two runner shapes:
//
//	agy       -p <prompt> --model <m> --add-dir <diff dir> --print-timeout <Nm> --dangerously-skip-permissions
//	opencode  run -m <m> -f <diff> <prompt>
func (c RunnerConfig) argsFor(prompt string) []string {
	if c.Bin == "agy" {
		return []string{
			"-p", prompt,
			"--model", c.Model,
			"--add-dir", filepath.Dir(c.DiffPath),
			"--print-timeout", fmt.Sprintf("%dm", int(c.Timeout.Minutes())),
			"--dangerously-skip-permissions",
		}
	}
	return []string{"run", "-m", c.Model, "-f", c.DiffPath, prompt}
}

// run executes the agent CLI with the prompt and returns raw stdout.
func (c RunnerConfig) run(ctx context.Context, prompt string) (string, error) {
	c = c.withDefaults()
	ctx, cancel := context.WithTimeout(ctx, c.Timeout+10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, c.Bin, c.argsFor(prompt)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		tail := lastLines(stderr.String(), 4)
		if tail == "" {
			tail = err.Error()
		}
		return "", fmt.Errorf("%s exited with error: %s", c.Bin, tail)
	}
	return stdout.String(), nil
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
