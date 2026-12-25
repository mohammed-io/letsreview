package layergen

// WAL transport selection (QALAMIO-80, MCP-native since QALAMIO-78 rev
// 2): which harnesses report through the append-only result file and
// which stay on stdout.
//
// The shared review policy (prompts/review-policy.txt) is an absolute
// no-commands rule: reporting runs through the letsreview-append MCP
// server's add/del tools, wired per harness by the sandbox Bootstrap's
// staged MCP configs (or codex's inline argv overrides), so no shell
// exception is part of the design and letsreview stages no permission
// grants. The one harness-side prerequisite: headless agy auto-denies
// MCP tool calls it cannot prompt for, so the operator allows this one
// server once — `mcp(letsreview-append/*)` under permissions.allow in
// the agy settings — replacing the old command/unsandboxed pair.
// Inputs/ stays
// read-only under the existing __READ_FILE_EXCEPTIONS__ mechanism, and
// output/result.jsonl remains the only writable path — reachable only
// through the append server, which pins it to the run directory.
// Per harness:
//
//   - fileRef (agy): the staged .agents MCP config declares the append
//     server; the OUTPUT section names the add/del tools, and the pass
//     folds output/result.jsonl afterwards.
//   - attach (opencode): the staged opencode config declares the same
//     server; the pass folds whatever landed.
//   - stdin (codex): the harness runs read-only (-s read-only), so the
//     pass folds the stdout document with a logged reason; the inline
//     -c overrides still declare the server for forward compatibility.
//
// Test fakes expose no harness caps, so they take the stdout path — every
// existing canned-output test stays on the legacy transport, and
// extractJSON survives only as that fallback (plus the codex path).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// walCapable reports whether the runner behind r may receive the
// append-once-per-row OUTPUT contract: live fileRef and attach harnesses
// only. Stdin harnesses (codex, read-only) and test fakes get the
// single-JSON-document contract via withStdoutContract.
func walCapable(r AgentRunner) bool {
	caps, ok := runnerCaps(r)
	return ok && (caps.PromptDelivery == PromptFileRef || caps.PromptDelivery == PromptAttach)
}

// withPromptContract selects the invocation's OUTPUT contract: WAL-capable
// runners on WAL-folded invocations see the template's append-once-per-row
// section untouched; everyone else (read-only harnesses, test fakes, and
// WAL-capable runners on invocations the host folds from stdout —
// second-opinion corroboration reuses the stdout transport unchanged)
// gets the legacy single-document contract appended as an explicit
// override.
func withPromptContract(r AgentRunner, pass PassName, useWAL bool, prompt string) string {
	if useWAL && walCapable(r) {
		return prompt
	}
	return prompt + "\n\n" + stdoutContract(pass)
}

// stdoutContract renders the legacy single-JSON-document OUTPUT block for
// one pass: the contract stdout transports (test fakes, read-only codex)
// still answer under. The shapes mirror the stdout decoders
// (DecodeGrouping, DecodeDescribe, DecodeCandidates, DecodeDiagrams); the
// WAL row shapes in the templates mirror the fold inputs instead.
func stdoutContract(pass PassName) string {
	base := strings.Split(string(pass), "-")[0]
	switch base {
	case "layers":
		return stdoutLayersContract
	case "describe":
		return stdoutDescribeContract
	case "security":
		return stdoutSecurityContract
	case "review":
		return stdoutReviewContract
	case "diagrams":
		return stdoutDiagramsContract
	default:
		return stdoutReviewContract
	}
}

// The read-only override leads every legacy contract: it names why the
// tools are unavailable and reinstates the document discipline the shared
// policy otherwise delegates to the OUTPUT section.
const stdoutReadOnlyNote = `READ-ONLY HARNESS NOTE — Your harness cannot execute tools or write files:
ignore the append-tool instructions above. Instead emit ONE fenced JSON
block and nothing else — no preamble, no explanation, no text after the
fence — conforming EXACTLY to this schema (the document form of the row
fields above, without the "id"/"row" append envelope, wrapped as one
document):
`

const stdoutLayersContract = stdoutReadOnlyNote + "```json\n" + `{
  "layers": [
    {
      "title": "string, 3-6 words, user-facing capability in domain language",
      "description": "string, 1-2 past-tense sentences enumerating what was added or updated",
      "files": [ { "id": "file-1" } ]
    }
  ]
}` + "\n```"

const stdoutDescribeContract = stdoutReadOnlyNote + "```json\n" + `{
  "files": [
    {
      "id": "file-1",
      "summary": "string, one line saying what changed in this file",
      "summaries": [ { "lines": [12, 27], "severity": "medium", "text": "string, 1-2 sentences of domain language" } ]
    }
  ],
  "summary": "Two sentences: what changed in domain language, then the top reviewer takeaway.",
  "empty": false
}` + "\n```" + `
Set top-level "empty": true only when genuinely none of the hunks need a
digest — an unmarked output with zero hunk summaries fails the pass.`

const stdoutSecurityContract = stdoutReadOnlyNote + "```json\n" + `{
  "schemaVersion": 2,
  "candidates": [
    {
      "kind": "security",
      "severity": "critical|major|minor|trivial",
      "confidence": "high|medium",
      "title": "short concrete issue",
      "detail": "attacker capability, controlled input or sequence, entry point, missing or bypassed guard, and impact",
      "primaryEvidence": "e-1",
      "supportingEvidence": ["e-2"],
      "preconditions": ["one sentence: what the attacker needs first"],
      "remediation": "smallest effective fix that preserves security controls",
      "verification": "how a reviewer can confirm the fix"
    }
  ]
}` + "\n```" + `
If — and only if — nothing qualifies, return schemaVersion 2 with an
empty candidates array and top-level "empty": true. An unmarked empty
result is treated as a failure, never as a secure diff.`

const stdoutReviewContract = stdoutReadOnlyNote + "```json\n" + `{
  "schemaVersion": 2,
  "candidates": [
    {
      "kind": "correctness|performance|simplification",
      "severity": "critical|major|minor|trivial",
      "confidence": "high|medium",
      "title": "short concrete issue or simplification",
      "detail": "the trigger, the changed cause, the visible impact, and the smallest fix",
      "primaryEvidence": "e-3",
      "primaryLine": 42,
      "supportingEvidence": ["e-4"],
      "verification": "how a reviewer confirms the defect or the unchanged behavior"
    }
  ]
}` + "\n```" + `
If — and only if — nothing qualifies, return schemaVersion 2 with an
empty candidates array and top-level "empty": true. An unmarked empty
result is treated as a failure, never as a clean diff.`

const stdoutDiagramsContract = stdoutReadOnlyNote + "```json\n" + `{
  "diagrams": [
    {
      "layerId": 3,
      "diagrams": [
        {
          "title": "string, 3-6 words naming the flow",
          "participants": ["Client", "Server"],
          "messages": [
            { "from": 0, "to": 1, "label": "string, one imperative statement" }
          ]
        }
      ]
    }
  ]
}` + "\n```" + `
Layers with no drawable flow are simply absent from the output — never emit
an empty diagrams array for a layerId. If — and only if — NO layer has a
drawable flow, return an empty diagrams array with top-level "empty": true;
an unmarked empty result is treated as a failure.`

// readWAL returns the run's result-file bytes, or nil when the file is
// missing or unreadable (hand-built test workspaces, never a staged run).
// A nil/blank WAL means the agent did not use the append path, and the
// pass falls back to its stdout document.
func readWAL(st stagedRun) []byte {
	if st.ResultPath == "" {
		return nil
	}
	raw, err := os.ReadFile(st.ResultPath)
	if err != nil {
		return nil
	}
	return raw
}

// walProbe peeks at the envelope plus the del target: enough to decide
// whether a line belongs to one pass's namespace without judging it.
type walProbe struct {
	Op string `json:"__op"`
	ID string `json:"id,omitempty"`
}

// Row-id conventions (QALAMIO-79 rev 2): ids are model-chosen, but the
// prompts and tool schemas teach one convention per pass namespace so
// the shared log stays attributable — grouping rows use the manifest
// file id ("file-N"), the grouping-summary row uses "summary", describe
// rows prefix "describe:", diagram rows prefix "layer-", and candidate
// rows pick a short unique id ("sec-1", "rev-2"). walHasPassRows reads
// those conventions to attribute dels; adds attribute through
// foldRowKind (explicit "row" field or shape inference — live agents
// skip the discriminator). Fold never parses ids.
const layersSummaryRowID = "summary"
const describeSummaryRowID = "describe:summary"

var manifestFileIDRe = regexp.MustCompile(`^file-[1-9][0-9]*$`)

// walIsManifestFileID reports whether an id matches the manifest file id
// shape ("file-N") the grouping namespace uses.
func walIsManifestFileID(id string) bool {
	return manifestFileIDRe.MatchString(id)
}

// walIsCandidateRowID reports whether a del id fits the candidate
// namespaces (security/review share the free-id bucket): anything not
// claimed by the layers/describe/diagram conventions.
func walIsCandidateRowID(id string) bool {
	return id != "" && !walIsManifestFileID(id) && id != layersSummaryRowID &&
		!strings.HasPrefix(id, "describe:") && !strings.HasPrefix(id, "layer-")
}

// walHasPassRows reports whether the WAL bytes carry at least one row in
// the pass's namespace (second-opinion names map to their base pass). A
// namespace with no in-namespace rows — read-only harnesses, failures
// before the first call — is the caller's decision: WAL-capable passes
// fail naming the gap (walMissingRowsError), stdout transports parse
// their document. An agent that appended in-namespace rows owns
// the fold result, drops and all. Del tombstones count via the row-id
// conventions: retracting every add leaves the pass's namespace present
// in the log (adds always precede their dels), and the fold of a
// fully-retracted namespace is a valid empty result.
func walHasPassRows(raw []byte, pass PassName) bool {
	if len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	base := strings.Split(string(pass), "-")[0]
	found := false
	foldLines(raw, func(_ int, line []byte) {
		if found {
			return
		}
		var probe walProbe
		if err := json.Unmarshal(line, &probe); err != nil {
			return
		}
		switch probe.Op {
		case "add":
			// Adds attribute through the same kind routing the folds use:
			// the explicit "row" field, or shape inference when the model
			// skipped it (foldRowKind documents the live evidence).
			kind, _ := foldRowKind(line)
			switch base {
			case "layers":
				found = kind == "grouping" || kind == "grouping-summary"
			case "describe":
				found = kind == "describe" || kind == "describe-summary"
			case "security", "review":
				found = kind == ""
			case "diagrams":
				found = kind == "diagram"
			}
		case "del":
			switch base {
			case "layers":
				found = probe.ID == layersSummaryRowID || walIsManifestFileID(probe.ID)
			case "describe":
				found = strings.HasPrefix(probe.ID, "describe:")
			case "security", "review":
				found = walIsCandidateRowID(probe.ID)
			case "diagrams":
				found = strings.HasPrefix(probe.ID, "layer-")
			}
		}
	})
	return found
}

// walMissingRowsError is the pass failure when a WAL-capable runner
// produced no rows for the pass: the result file is the only source of
// truth, so there is nothing to fold and nothing to parse. The message
// names the operator prerequisite when the runner is agy (the append MCP
// server is staged into the run tree; a connection failure shows in the
// harness transcript).
func walMissingRowsError(r AgentRunner, pass PassName) error {
	if caps, ok := runnerCaps(r); ok && caps.Name == "agy" {
		return fmt.Errorf("%s: no rows for this pass in output/result.jsonl — the agent appended nothing; if it could not reach the letsreview-append MCP server, check the harness transcript for the connection error (the run stages the server under .agents/)", pass)
	}
	return fmt.Errorf("%s: no rows for this pass in output/result.jsonl — the agent appended nothing", pass)
}
