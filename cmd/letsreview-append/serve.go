package main

// MCP stdio server mode (QALAMIO-78 rev 2): `letsreview-append serve
// --sandbox DIR` serves this run's WAL as exactly two MCP tools over
// stdio. Protocol handling rides the official Go SDK
// (github.com/modelcontextprotocol/go-sdk): JSON-RPC framing, the
// initialize handshake, protocol-version negotiation, tool listing and
// dispatch, ping, and the newline-delimited stdio transport are the
// library's. This file owns the row contract: the two tool schemas (the
// instruction surface the agent sees), the StampRow → AppendRow(s)
// append core shared with the stdin CLI, and the rejection semantics —
// a rejected call appends zero bytes and returns the reason.
//
// The per-harness configs staged by the sandbox bootstrap (QALAMIO-77)
// launch the binary in this mode, so the model reaches the append
// affordance as native tools and never carries the transport baggage
// (__op discriminator, line framing) the stdin CLI puts on its caller.
// The server is per-run and standalone: it shares nothing with the main
// letsreview MCP server (internal/mcp, mark3labs/mcp-go) — the append
// binary uses the official SDK for protocol handling, the one
// dependency AGENTS.md's stdlib-first rule grants this command.
//
// Row-level rejections ride an MCP result with isError ("error:
// <reason>", "ok <seq>", "ok <first>-<last> (N rows)") so the model can
// fix and resend in-band; protocol-level mistakes (unknown tool,
// malformed frame, oversize line) are the SDK's JSON-RPC errors. Only
// protocol traffic rides stdout; the SDK logs nothing by default and
// the harness-supplied stderr carries flag misuse and serve failures.

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/version"
)

// appendServerName is the MCP serverInfo name; the staged harness configs
// declare the same id (sandbox.AppendServerName).
const appendServerName = "letsreview-append"

// runServe parses serve flags, pins the writable result path inside the
// run directory, and serves MCP over stdin/stdout until the client
// disconnects. Exit codes follow the CLI's contract: 0 on clean
// disconnect, 1 on serve failure, 2 on flag misuse.
func runServe(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("letsreview-append serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sandboxDir := fs.String("sandbox", "", "sandbox run directory holding output/result.jsonl (default: current directory)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: letsreview-append serve [--sandbox DIR]")
		return 2
	}
	dir, err := resolveSandboxDir(*sandboxDir)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	resultPath, err := resolveResultPath(dir)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	// The SDK owns the wire: serve over stdin/stdout until the client
	// disconnects, a nil error meaning clean exit.
	if err := newAppendServer(resultPath).Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		fmt.Fprintf(stderr, "serve: %v\n", err)
		return 1
	}
	return 0
}

// appendMCPServer owns one run's WAL-serving state: the pinned result
// path every append lands on.
type appendMCPServer struct {
	resultPath string
}

// newAppendServer builds the MCP server for one run: exactly two tools,
// add and del, wired to the run's pinned result path. The SDK owns
// everything protocol-shaped; the schemas below carry the row contract.
func newAppendServer(resultPath string) *mcp.Server {
	s := &appendMCPServer{resultPath: resultPath}
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    appendServerName,
		Version: version.Version,
	}, nil)
	// Server.AddTool (not the generic AddTool) is deliberate: the input
	// schemas are hand-written JSON so the agent-facing contract is
	// exactly as designed, and row validation is StampRow's job — the
	// same checks the raw arguments must pass before any bytes move.
	srv.AddTool(&mcp.Tool{
		Name:        "add",
		Description: addDescription,
		InputSchema: json.RawMessage(addInputSchema),
	}, s.handleAdd)
	srv.AddTool(&mcp.Tool{
		Name:        "del",
		Description: delDescription,
		InputSchema: json.RawMessage(delInputSchema),
	}, s.handleDel)
	return srv
}

// handleAdd is the add tool's MCP face: raw arguments ride StampRow for
// the shape contract and the shared append core for storage.
func (s *appendMCPServer) handleAdd(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	text, isErr := s.addRows(argumentsRaw(req))
	return toolResult(text, isErr), nil
}

// handleDel is the del tool's MCP face.
func (s *appendMCPServer) handleDel(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	text, isErr := s.delRow(argumentsRaw(req))
	return toolResult(text, isErr), nil
}

// argumentsRaw normalizes the call's arguments to a JSON object: absent
// or empty arguments mean {} so the row checks name what is missing.
func argumentsRaw(req *mcp.CallToolRequest) json.RawMessage {
	if len(bytes.TrimSpace(req.Params.Arguments)) == 0 {
		return json.RawMessage("{}")
	}
	return req.Params.Arguments
}

// toolResult wraps one append report into the MCP result the model
// reads: "ok ..." text, or isError text for a rejection it must fix.
// The handler error stays nil — a rejection is tool output, not a
// protocol failure; the SDK owns protocol errors.
func toolResult(text string, isError bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
		IsError: isError,
	}
}

// Tool input schemas: the instruction surface the agent sees. They carry
// the row contract (required id, no __op, batch form) because the staged
// MCP wiring replaces the prompt archaeology the shell path needed. The
// SDK requires every input schema to declare type "object"; add's row
// and batch forms are the two oneOf branches under it.
const (
	addInputSchema = `{
  "type": "object",
  "oneOf": [
    {
      "type": "object",
      "description": "One row: your finding fields plus the required id.",
      "properties": {
        "id": {
          "type": "string",
          "minLength": 1,
          "description": "Row id you choose: a non-empty string, unique within this pass. A later add reusing an id upserts it; del retracts by id."
        }
      },
      "required": ["id"],
      "additionalProperties": true
    },
    {
      "type": "object",
      "description": "Batch: append several rows in one all-or-nothing call.",
      "properties": {
        "rows": {
          "type": "array",
          "minItems": 1,
          "items": {
            "type": "object",
            "properties": {
              "id": { "type": "string", "minLength": 1 }
            },
            "required": ["id"],
            "additionalProperties": true
          }
        }
      },
      "required": ["rows"],
      "additionalProperties": false
    }
  ]
}`
	delInputSchema = `{
  "type": "object",
  "properties": {
    "id": {
      "type": "string",
      "minLength": 1,
      "description": "The id of the row to retract — exactly the id you used in add."
    }
  },
  "required": ["id"],
  "additionalProperties": true
}`
)

const (
	addDescription = "Append result rows to this pass's append-only log. One compact JSON object per row: " +
		"your finding fields plus a required \"id\" — a non-empty string you choose, unique within this pass " +
		"(a later add reusing an id upserts it; del retracts by id). The server owns the row envelope. " +
		"Rows are stored as sent (unknown fields kept) and are " +
		"semantically validated later at fold time, not here — but transport shape is enforced now: JSON object, " +
		"non-empty string id, at most 64 KiB per row. A rejected row appends nothing and returns the reason. " +
		"For a batch, pass {\"rows\":[<row>,<row>,...]}: the whole batch lands or nothing does. " +
		"Returns \"ok <seq>\" for a single row or \"ok <first>-<last> (N rows)\" for a batch."

	delDescription = "Retract one previously added row: pass {\"id\":\"<id>\"} with the id you used in add. " +
		"The server appends a del tombstone — log history is never edited. Retracting an id you never added " +
		"is accepted here and reported as a dropped row at fold time. Returns \"ok <seq>\"."
)

// addRows validates and appends the add call's rows through the shared
// core: a single row object (fields plus id) or {"rows":[...]} for a
// batch. All-or-nothing either way; nothing is appended when any row
// fails its shape check.
func (s *appendMCPServer) addRows(args json.RawMessage) (string, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(args, &fields); err != nil {
		return "error: add arguments must be one row object or {\"rows\":[...]}", true
	}
	if raw, ok := fields["rows"]; ok {
		var rows []json.RawMessage
		if err := json.Unmarshal(raw, &rows); err != nil {
			return "error: \"rows\" must be an array of row objects", true
		}
		if len(rows) == 0 {
			return "error: no rows: send one row object per element", true
		}
		lines := make([][]byte, 0, len(rows))
		for i, r := range rows {
			line, err := layergen.StampRow(r, "add")
			if err != nil {
				return fmt.Sprintf("error: row %d: %v", i+1, err), true
			}
			lines = append(lines, line)
		}
		first, count, err := layergen.AppendRows(s.resultPath, bytes.Join(lines, []byte{'\n'}))
		if err != nil {
			return "error: " + err.Error(), true
		}
		return fmt.Sprintf("ok %d-%d (%d rows)", first, first+count-1, count), false
	}
	line, err := layergen.StampRow(args, "add")
	if err != nil {
		return "error: " + err.Error(), true
	}
	seq, err := layergen.AppendRow(s.resultPath, line)
	if err != nil {
		return "error: " + err.Error(), true
	}
	return fmt.Sprintf("ok %d", seq), false
}

// delRow stamps and appends one del tombstone for the call's id. The
// shape check (present, non-empty, string id) is the same StampRow
// contract add uses; whether the id names a real row is fold's business.
func (s *appendMCPServer) delRow(args json.RawMessage) (string, bool) {
	line, err := layergen.StampRow(args, "del")
	if err != nil {
		return "error: " + err.Error(), true
	}
	seq, err := layergen.AppendRow(s.resultPath, line)
	if err != nil {
		return "error: " + err.Error(), true
	}
	return fmt.Sprintf("ok %d", seq), false
}

// resolveSandboxDir resolves the --sandbox flag value or the process's
// working directory, matching the stdin CLI's default.
func resolveSandboxDir(flagValue string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("resolve working directory: %w", err)
	}
	return cwd, nil
}
