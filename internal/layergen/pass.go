package layergen

import (
	"context"
	"fmt"
)

// Pass is one review pipeline pass behind the orchestrator's seam. The
// five implementations behave very differently — grouping with tolerant
// repair, prose with context staging, policy filters with corroboration,
// strict anchors with corroboration, soft-fail diagrams — but they share
// this one interface, and Pipeline orchestrates all five through it.
//
// Passes are stateless strategy objects: shared run state (manifest,
// evidence registry, state mirror, artifact accumulation) and the
// per-invocation environment (staged workspace, resolved runners) arrive
// with Run. Nothing is duplicated between a pass and the Pipeline.
type Pass interface {
	// Name is the pass's serialization identity: store rows, the API,
	// and persisted state key off it (PassName stays the wire format).
	Name() PassName
	// Title is the pass's human-readable display name (UI, progress).
	// Data, not logic: PassName.Title reads it from the pass registry.
	Title() string
	// Label is the pass's lowercase name in launch progress lines
	// ("running layering pass (AI agent)").
	Label() string
	// Run executes one invocation of the pass against env. Each pass
	// drives its own lifecycle (startPass … finishPass|failPass),
	// resolves its runner, builds its prompt, stages its payloads,
	// decodes and validates its output, and accumulates its result.
	// Diagrams enhances rather than gates: its Run always reports nil
	// and soft-fails the pass row instead.
	Run(ctx context.Context, env passEnv) error
}

// passEnv is the environment one pass invocation runs against: the
// pipeline whose shared state the pass reads and updates, the staged
// private workspace for this run, and the runner configs resolved for it.
// A retry stages a fresh one; no pass caches an environment across
// invocations.
type passEnv struct {
	p       *Pipeline
	st      stagedRun
	runners map[PassName]RunnerConfig
}

// fivePasses returns the five pass objects in pipeline order: layering
// first and alone, then describe, security, review, and diagrams in the
// concurrent tier.
func fivePasses() []Pass {
	return []Pass{
		LayeringPass{},
		DescribePass{},
		SecurityPass{},
		ReviewPass{},
		DiagramsPass{},
	}
}

// passByName indexes the five passes by serialization identity. It is the
// registry PassName.Title reads, so display names live only on the pass
// objects. Second-opinion runner names are absent and fall back to their
// raw name.
var passByName = func() map[PassName]Pass {
	m := make(map[PassName]Pass, 5)
	for _, pass := range fivePasses() {
		m[pass.Name()] = pass
	}
	return m
}()

// pass returns the pass implementation with the given name, or nil.
func (p *Pipeline) pass(name PassName) Pass {
	for _, pass := range p.impls {
		if pass.Name() == name {
			return pass
		}
	}
	return nil
}

// launchMsg is the progress line announcing a pass's launch.
func launchMsg(pass Pass) string {
	return fmt.Sprintf("running %s pass (AI agent)", pass.Label())
}
