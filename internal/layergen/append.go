package layergen

// WAL append affordance (QALAMIO-78): the single row-level write path the
// agent calls. Two transports share one core: the stdin CLI carries one
// or more compact JSON objects per line (rows arrive pre-stamped with
// __op), and the MCP stdio server (serve mode) takes add/del tool calls
// whose rows arrive unstamped — StampRow validates them and stamps the
// host-owned operation before the line reaches AppendRows. Every row
// carries a model-provided non-empty "id" (required on the MCP surface;
// fold drops id-less rows with a diagnostic on the CLI path) — it is the
// identity fold upserts and retracts by (QALAMIO-79 rev 2).
//
// The tool is deliberately dumb: it checks transport shape only (non-empty,
// valid UTF-8, parses as a JSON object, carries __op add|del, within size
// bounds) and appends the compacted lines to output/result.jsonl. It
// never reads the staged manifest and judges no semantics — unknown
// fields, forged ids, bad enums, and oversized text are fold's job
// (QALAMIO-79), which re-runs the per-pass validators authoritatively and
// drops bad rows with progress diagnostics.
//
// A call is all-or-nothing: every line validates before the result file
// is opened, so a rejection appends zero bytes and the agent fixes the
// named line and resends. The caller reports ok <seq> (single row) or
// ok <first>-<last> (N rows); seq is advisory (exact for sequential
// callers, best-effort under concurrent writers) while line integrity is
// exact (one O_APPEND write per call).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"unicode/utf8"
)

// MaxAppendRowBytes bounds one WAL line. Real rows stay far under it;
// this is a runaway guard against WAL flooding, not a tight fit.
const MaxAppendRowBytes = 64 << 10

// MaxAppendBatchBytes bounds one append invocation's input: enough for a
// whole pass of rows (hundreds of small grouping rows) while capping
// memory on hostile stdin.
const MaxAppendBatchBytes = 1 << 20

// appendAddRow is one candidate upsert: the required operation marker,
// the required model-provided row id, plus the v2 candidate fields.
// Candidate is embedded by value so strict decoding sees every promoted
// field (unknown fields rejected); if Candidate gains a field the shape
// follows without drift. Shared with fold, which decodes stored lines
// into it and upserts by the id.
type appendAddRow struct {
	Op string `json:"__op"`
	ID string `json:"id"`
	Candidate
}

// appendDelRow is one retract-by-id tombstone. Shared with fold, which
// resolves targets against log history.
type appendDelRow struct {
	Op string `json:"__op"`
	ID string `json:"id"`
}

// appendMu serializes the count-then-append sequence inside this process
// so sequential callers get exact sequence numbers. Cross-process writers
// still keep whole lines (single O_APPEND write) but may report duplicate
// seq values; fold never reads seq.
var appendMu sync.Mutex

// AppendRow validates one WAL row's shape and appends it to resultPath as
// exactly one compact line (json.Compact + "\n") with O_APPEND and fsync.
//
// On success it returns the 1-based sequence number. On failure it
// returns an actionable error and writes zero bytes.
func AppendRow(resultPath string, rowRaw []byte) (int, error) {
	first, _, err := AppendRows(resultPath, rowRaw)
	return first, err
}

// AppendRows validates every non-blank line of batchRaw and appends them
// to resultPath as compact lines in one O_APPEND write plus fsync. Blank
// lines are skipped (a heredoc always ends with a newline).
//
// On success it returns the first 1-based sequence number and the row
// count. On any failure it returns an error naming the offending row
// ("row M: <reason>") and writes zero bytes: validation runs to
// completion before the result file is opened.
func AppendRows(resultPath string, batchRaw []byte) (firstSeq, count int, err error) {
	if len(batchRaw) > MaxAppendBatchBytes {
		return 0, 0, fmt.Errorf("batch is %d bytes, exceeds the %d-byte limit; split it across calls", len(batchRaw), MaxAppendBatchBytes)
	}
	if !utf8.Valid(batchRaw) {
		return 0, 0, fmt.Errorf("batch is not valid UTF-8")
	}
	type rawRow struct {
		no  int
		raw []byte
	}
	var rows []rawRow
	for _, line := range bytes.Split(batchRaw, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		rows = append(rows, rawRow{no: len(rows) + 1, raw: line})
	}
	if len(rows) == 0 {
		return 0, 0, fmt.Errorf("no rows: send one compact JSON object per line")
	}
	lines := make([][]byte, 0, len(rows))
	for _, r := range rows {
		line, err := shapeRow(r.raw)
		if err != nil {
			if len(rows) == 1 {
				return 0, 0, err
			}
			return 0, 0, fmt.Errorf("row %d: %w", r.no, err)
		}
		lines = append(lines, line)
	}
	first, err := writeLines(resultPath, lines)
	if err != nil {
		return 0, 0, err
	}
	return first, len(lines), nil
}

// shapeRow enforces the transport shape of one WAL line and returns its
// canonical compact form. Pure: no filesystem access, no manifest, no
// semantic judgment — fold decides what rows mean.
func shapeRow(rowRaw []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(rowRaw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("row is empty: send one compact JSON object per line")
	}
	if len(trimmed) > MaxAppendRowBytes {
		return nil, fmt.Errorf("row is %d bytes, exceeds the %d-byte limit", len(trimmed), MaxAppendRowBytes)
	}
	if trimmed[0] != '{' {
		return nil, fmt.Errorf("row must be a JSON object, not an array or scalar")
	}
	var probe struct {
		Op string `json:"__op"`
	}
	if err := json.Unmarshal(trimmed, &probe); err != nil {
		return nil, fmt.Errorf("row is not valid JSON: %v", err)
	}
	switch probe.Op {
	case "add", "del":
	default:
		return nil, fmt.Errorf(`row needs "__op":"add" or "__op":"del"`)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err != nil {
		return nil, fmt.Errorf("row is not valid JSON: %v", err)
	}
	return compact.Bytes(), nil
}

// StampRow enforces the MCP surface's transport shape for one
// model-supplied row and returns its canonical compact line with the
// host-owned operation stamped first: {"__op":"<op>",...row fields}. The
// model never writes __op — a row that carries one is rejected outright,
// because the discriminator is what makes the log host-owned bytes and a
// forged second key could override the stamp. op must be "add" or "del";
// the row must be a JSON object within MaxAppendRowBytes carrying a
// required non-empty string id (the model-provided identity fold keys
// on). Pure: no filesystem access, no semantic judgment — unknown fields
// are kept as sent and fold still decides what rows mean. The stamped
// line feeds AppendRows/AppendRow unchanged, so the MCP surface shares
// the CLI's exact append core, rejection contract, and seq reporting.
func StampRow(rowRaw []byte, op string) ([]byte, error) {
	switch op {
	case "add", "del":
	default:
		return nil, fmt.Errorf("unknown operation %q", op)
	}
	trimmed := bytes.TrimSpace(rowRaw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("row is empty: send one JSON object carrying at least an id")
	}
	if len(trimmed) > MaxAppendRowBytes {
		return nil, fmt.Errorf("row is %d bytes, exceeds the %d-byte limit", len(trimmed), MaxAppendRowBytes)
	}
	if trimmed[0] != '{' {
		return nil, fmt.Errorf("row must be a JSON object, not an array or scalar")
	}
	if !json.Valid(trimmed) {
		return nil, fmt.Errorf("row is not valid JSON")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return nil, fmt.Errorf("row must be a JSON object: %v", err)
	}
	if _, ok := fields["__op"]; ok {
		return nil, fmt.Errorf(`row must not carry "__op": the server stamps the operation`)
	}
	var id string
	if raw, ok := fields["id"]; !ok || json.Unmarshal(raw, &id) != nil || id == "" {
		return nil, fmt.Errorf(`row needs a non-empty string "id": you choose it, unique within this pass; del retracts by it`)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err != nil {
		return nil, fmt.Errorf("row is not valid JSON: %v", err)
	}
	body := compact.Bytes()
	stamped := make([]byte, 0, len(body)+len(`{"__op":"","`)+len(op))
	stamped = append(stamped, `{"__op":"`...)
	stamped = append(stamped, op...)
	stamped = append(stamped, '"')
	if len(body) == 2 { // empty object; unreachable with required id, kept for robustness
		return append(stamped, '}'), nil
	}
	stamped = append(stamped, ',')
	stamped = append(stamped, body[1:]...)
	return stamped, nil
}

// writeLines appends already-validated compact lines to resultPath in one
// O_APPEND write plus fsync and returns the first 1-based sequence
// number.
func writeLines(resultPath string, lines [][]byte) (int, error) {
	appendMu.Lock()
	defer appendMu.Unlock()
	seq := 1
	if raw, err := os.ReadFile(resultPath); err == nil {
		seq = bytes.Count(raw, []byte{'\n'}) + 1
	} else if !os.IsNotExist(err) {
		return 0, fmt.Errorf("read result file: %w", err)
	}
	f, err := os.OpenFile(resultPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return 0, fmt.Errorf("open result file: %w", err)
	}
	var buf bytes.Buffer
	for _, line := range lines {
		buf.Write(line)
		buf.WriteByte('\n')
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		f.Close()
		return 0, fmt.Errorf("append result rows: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return 0, fmt.Errorf("sync result file: %w", err)
	}
	if err := f.Close(); err != nil {
		return 0, fmt.Errorf("close result file: %w", err)
	}
	return seq, nil
}
