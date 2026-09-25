package mcp

import (
	"fmt"
	"strings"

	"github.com/mohammed-io/letsreview/internal/config"
	"github.com/mohammed-io/letsreview/internal/layergen"
)

// This file implements the clarify flow for request_code_review: when
// neither the tool call nor any config file selects an agent harness, the
// tool answers needs_input instead of starting a review, and every start
// echoes exactly what will run. The decision rules:
//
//   - Resolution order per value: explicit tool param > project config
//     ([harness.<pass>], then [harness]) > global config > layergen's
//     launch defaults. config.Load already merges project over global, so
//     one merged view is all this layer sees.
//   - The layers pass (the pipeline's first pass) drives the clarify gate
//     and the top-level harness/model echo; every pass is echoed in
//     passes[].
//   - Unknown harness names fail closed naming the supported options — the
//     same fail-closed rule internal/layergen enforces at launch, applied
//     here before any session is created. Model ids pass through
//     unvalidated, exactly as layergen launch passes them to the CLI.
//
// needs_input is a normal tool result (never an error): the calling agent
// relays the question to the user and re-calls with the chosen harness.

// clarifyQuestion is asked when no harness is configured anywhere.
const clarifyQuestion = "Which harness should run this review?"

// harnessRegistry mirrors the capability table in
// internal/layergen/runner_policy.go (agy, codex, opencode). layergen's own
// lookup is unexported and tied to launching pipelines, which the MCP layer
// must never do, so the clarify flow keeps a read-only mirror of the same
// rows, typed as layergen.HarnessCaps so an upstream change to the type
// shape breaks this build instead of drifting silently. Registry order is
// the order options are offered in needs_input.
var harnessRegistry = []layergen.HarnessCaps{
	{Name: "agy", StructuredOutput: true, ReadOnlySandbox: true},
	{Name: "codex", StructuredOutput: true, ReadOnlySandbox: true},
	{Name: "opencode", StructuredOutput: true},
}

// harnessOption is one entry of the needs_input option list. DefaultModel
// is the model the pipeline falls back to for any harness without an
// explicit one (layergen.DefaultModel).
type harnessOption struct {
	Name             string `json:"name"`
	DefaultModel     string `json:"defaultModel"`
	StructuredOutput bool   `json:"structuredOutput"`
	ReadOnlySandbox  bool   `json:"readOnlySandbox"`
}

// passPlan is one pipeline pass's echoed harness decision.
type passPlan struct {
	Name    string `json:"name"`
	Harness string `json:"harness"`
	Model   string `json:"model"`
}

// harnessPlan is the resolved harness/model decision echoed in the started
// response. Harness/Model carry the layers pass (the pipeline's first
// pass); Passes lists all four passes in pipeline order.
type harnessPlan struct {
	Harness string
	Model   string
	Passes  []passPlan
}

// configLayersHarness returns the harness the layers pass resolves to under
// config alone — pass override first, then shared. Empty means no config
// file selects a harness, which is the clarify gate.
func configLayersHarness(h config.Harness) string {
	if h.Layers.Name != "" {
		return h.Layers.Name
	}
	return h.Name
}

// needsInputResult builds the needs_input payload: one option per
// supported harness, in registry order.
func needsInputResult() map[string]any {
	options := make([]harnessOption, 0, len(harnessRegistry))
	for _, caps := range harnessRegistry {
		options = append(options, harnessOption{
			Name:             caps.Name,
			DefaultModel:     layergen.DefaultModel,
			StructuredOutput: caps.StructuredOutput,
			ReadOnlySandbox:  caps.ReadOnlySandbox,
		})
	}
	return map[string]any{
		"status":   "needs_input",
		"question": clarifyQuestion,
		"options":  options,
	}
}

// supportedHarnesses renders the registry names for fail-closed errors.
func supportedHarnesses() string {
	names := make([]string, 0, len(harnessRegistry))
	for _, caps := range harnessRegistry {
		names = append(names, caps.Name)
	}
	return strings.Join(names, ", ")
}

// lookupHarness validates one harness name against the registry. Unknown
// names fail closed with the supported list, mirroring layergen's launch
// error.
func lookupHarness(name string) (layergen.HarnessCaps, error) {
	for _, caps := range harnessRegistry {
		if caps.Name == name {
			return caps, nil
		}
	}
	return layergen.HarnessCaps{}, fmt.Errorf(
		"unknown harness %q; supported harnesses: %s (set one via the harness parameter or [harness] in .letsreview/config.toml)",
		name, supportedHarnesses())
}

// resolveHarnessPlan applies the documented precedence — explicit tool
// params, then the merged project/global config, then layergen's launch
// defaults — and validates every echoed harness name fail-closed. A
// harness or model parameter is the caller's explicit choice, so it
// overrides every config tier for all passes.
func resolveHarnessPlan(h config.Harness, harnessParam, modelParam string) (harnessPlan, error) {
	passes := []struct {
		label string
		pass  config.Pass
	}{
		{"layers", h.Layers},
		{"describe", h.Describe},
		{"security", h.Security},
		{"review", h.Review},
	}
	plan := harnessPlan{Passes: make([]passPlan, 0, len(passes))}
	for i, p := range passes {
		harness := firstNonEmpty(harnessParam, p.pass.Name, h.Name, layergen.DefaultBin)
		model := firstNonEmpty(modelParam, p.pass.Model, h.Model, layergen.DefaultModel)
		if _, err := lookupHarness(harness); err != nil {
			return harnessPlan{}, err
		}
		plan.Passes = append(plan.Passes, passPlan{Name: p.label, Harness: harness, Model: model})
		if i == 0 {
			// The layers pass decides clarify and the top-level echo.
			plan.Harness = harness
			plan.Model = model
		}
	}
	return plan, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
