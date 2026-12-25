package main

// MCP stdio surface tests (QALAMIO-78 rev 2). Protocol handling rides
// the official SDK, so behavior is driven the way harnesses drive it: a
// real mcp client over the SDK's in-memory transports exercises the same
// tool surface the binary serves, and one end-to-end test drives the
// built binary over real stdio pipes. What stays pinned is ours — exact
// stored bytes, the ok/error reports, and rejections appending zero
// bytes; wire framing and error codes are the SDK's contract now.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mohammed-io/letsreview/internal/sandbox"
	"github.com/mohammed-io/letsreview/internal/version"
)

// testBin is the built append binary used by the end-to-end stdio test.
var testBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "letsreview-append-bin-")
	if err != nil {
		os.Stderr.WriteString(err.Error())
		os.Exit(1)
	}
	testBin = filepath.Join(dir, sandbox.AppendServerName)
	build := exec.Command("go", "build", "-o", testBin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		os.Stderr.WriteString("build " + sandbox.AppendServerName + ": " + string(out))
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// startSession connects a real SDK client to a fresh server instance
// over the SDK's in-memory transports: identical tool surface, no
// process plumbing.
func startSession(t *testing.T, sb *sandbox.Sandbox) *mcp.ClientSession {
	t.Helper()
	srvConn, cliConn := mcp.NewInMemoryTransports()
	srv := newAppendServer(sb.ResultPath)
	ctx := context.Background()
	go func() { _ = srv.Run(ctx, srvConn) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "serve-test", Version: "v0"}, nil)
	session, err := client.Connect(ctx, cliConn, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// callTool performs one tools/call and returns the single text block
// with its isError flag.
func callTool(t *testing.T, session *mcp.ClientSession, name string, args json.RawMessage) (text string, isError bool) {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("tools/call %s: %v", name, err)
	}
	if len(res.Content) != 1 {
		t.Fatalf("result must carry exactly one content block, got %d", len(res.Content))
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content must be text, got %T", res.Content[0])
	}
	return tc.Text, res.IsError
}

func resultFileBytes(t *testing.T, sb *sandbox.Sandbox) string {
	t.Helper()
	raw, err := os.ReadFile(sb.ResultPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestServeInitializePinsServerIdentity(t *testing.T) {
	sb := stageSandbox(t)
	session := startSession(t, sb)
	init := session.InitializeResult()
	if init.ServerInfo.Name != appendServerName {
		t.Fatalf("serverInfo.name = %q, want %q", init.ServerInfo.Name, appendServerName)
	}
	if init.ServerInfo.Version != version.Version {
		t.Fatalf("serverInfo.version = %q, want %q", init.ServerInfo.Version, version.Version)
	}
	if init.ProtocolVersion == "" {
		t.Fatal("initialize must negotiate a protocol version")
	}
}

func TestServeListsExactlyAddAndDel(t *testing.T) {
	sb := stageSandbox(t)
	session := startSession(t, sb)
	list, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Tools) != 2 {
		t.Fatalf("want exactly 2 tools, got %d", len(list.Tools))
	}
	tools := map[string]*mcp.Tool{}
	for _, tool := range list.Tools {
		tools[tool.Name] = tool
	}
	add, ok := tools["add"]
	if !ok {
		t.Fatalf("missing add tool: %v", list.Tools)
	}
	del, ok := tools["del"]
	if !ok {
		t.Fatalf("missing del tool: %v", list.Tools)
	}
	// The schemas are the instruction surface: they must carry the row
	// contract (required id) in the text the agent sees — and no
	// protocol baggage: the model never learns the __op field exists.
	if !strings.Contains(add.Description, "id") {
		t.Fatalf("add description must carry the row contract: %s", add.Description)
	}
	if strings.Contains(add.Description, "__op") {
		t.Fatalf("add description must not teach the __op discriminator: %s", add.Description)
	}
	if !strings.Contains(del.Description, "id") {
		t.Fatalf("del description must carry the row contract: %s", del.Description)
	}
	var addSchema struct {
		Type  string `json:"type"`
		OneOf []struct {
			Properties struct {
				ID struct {
					Type string `json:"type"`
				} `json:"id"`
				Rows struct {
					Items struct {
						Required []string `json:"required"`
					} `json:"items"`
				} `json:"rows"`
			} `json:"properties"`
			Required []string `json:"required"`
		} `json:"oneOf"`
	}
	if err := marshalRoundTrip(add.InputSchema, &addSchema); err != nil {
		t.Fatalf("add inputSchema: %v", err)
	}
	if addSchema.Type != "object" || len(addSchema.OneOf) != 2 {
		t.Fatalf("add schema must be an object with row and batch branches, got %+v", addSchema)
	}
	rowBranch, batchBranch := addSchema.OneOf[0], addSchema.OneOf[1]
	if len(rowBranch.Required) != 1 || rowBranch.Required[0] != "id" || rowBranch.Properties.ID.Type != "string" {
		t.Fatalf("add row branch must require a string id, got %+v", rowBranch)
	}
	if len(batchBranch.Required) != 1 || batchBranch.Required[0] != "rows" ||
		len(batchBranch.Properties.Rows.Items.Required) != 1 ||
		batchBranch.Properties.Rows.Items.Required[0] != "id" {
		t.Fatalf("add batch branch must require rows whose items require id, got %+v", batchBranch)
	}
	var delSchema struct {
		Required []string `json:"required"`
	}
	if err := marshalRoundTrip(del.InputSchema, &delSchema); err != nil {
		t.Fatalf("del inputSchema: %v", err)
	}
	if len(delSchema.Required) != 1 || delSchema.Required[0] != "id" {
		t.Fatalf("del must require id, got %+v", delSchema.Required)
	}
}

// marshalRoundTrip re-marshals the client-side schema view (a decoded
// map) and decodes it into a typed struct for assertions.
func marshalRoundTrip(v any, dst any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

func TestServeAddAppendsExactCompactLine(t *testing.T) {
	sb := stageSandbox(t)
	session := startSession(t, sb)
	if text, isErr := callTool(t, session, "add", json.RawMessage(`{"id":"f-1","kind":"correctness","title":"Lost update on the exit path"}`)); isErr || text != "ok 1" {
		t.Fatalf("first add = (%q, isError %v), want (ok 1, false)", text, isErr)
	}
	if text, isErr := callTool(t, session, "add", json.RawMessage(`{ "id" : "f-2" , "title" : "padded" }`)); isErr || text != "ok 2" {
		t.Fatalf("second add = (%q, isError %v), want (ok 2, false)", text, isErr)
	}
	// The server stamps __op first and stores the row compact, field
	// order preserved from the call's arguments.
	want := "{\"__op\":\"add\",\"id\":\"f-1\",\"kind\":\"correctness\",\"title\":\"Lost update on the exit path\"}\n" +
		"{\"__op\":\"add\",\"id\":\"f-2\",\"title\":\"padded\"}\n"
	if got := resultFileBytes(t, sb); got != want {
		t.Fatalf("file bytes = %q, want %q", got, want)
	}
}

func TestServeAddBatchAppendsAllOrNothing(t *testing.T) {
	sb := stageSandbox(t)
	session := startSession(t, sb)
	if text, isErr := callTool(t, session, "add", json.RawMessage(`{"rows":[{"id":"a","n":1},{"id":"b","n":2}]}`)); isErr || text != "ok 1-2 (2 rows)" {
		t.Fatalf("batch add = (%q, isError %v), want (ok 1-2 (2 rows), false)", text, isErr)
	}
	// Row 2 of the second batch has no id: the whole batch is rejected
	// and nothing more is appended.
	if text, isErr := callTool(t, session, "add", json.RawMessage(`{"rows":[{"id":"c","n":3},{"n":4}]}`)); !isErr || !strings.Contains(text, "row 2") {
		t.Fatalf("bad batch = (%q, isError %v), want error naming row 2", text, isErr)
	}
	want := "{\"__op\":\"add\",\"id\":\"a\",\"n\":1}\n{\"__op\":\"add\",\"id\":\"b\",\"n\":2}\n"
	if got := resultFileBytes(t, sb); got != want {
		t.Fatalf("file bytes = %q, want %q", got, want)
	}
}

func TestServeDelStampsTombstone(t *testing.T) {
	sb := stageSandbox(t)
	session := startSession(t, sb)
	if text, isErr := callTool(t, session, "add", json.RawMessage(`{"id":"f-1","title":"t"}`)); isErr || text != "ok 1" {
		t.Fatalf("add = (%q, isError %v), want (ok 1, false)", text, isErr)
	}
	if text, isErr := callTool(t, session, "del", json.RawMessage(`{"id":"f-1"}`)); isErr || text != "ok 2" {
		t.Fatalf("del = (%q, isError %v), want (ok 2, false)", text, isErr)
	}
	want := "{\"__op\":\"add\",\"id\":\"f-1\",\"title\":\"t\"}\n{\"__op\":\"del\",\"id\":\"f-1\"}\n"
	if got := resultFileBytes(t, sb); got != want {
		t.Fatalf("file bytes = %q, want %q", got, want)
	}
}

func TestServeRejectsHostileRowsWithNothingAppended(t *testing.T) {
	tests := []struct {
		name   string
		tool   string
		args   string
		wantIn string
	}{
		{"missing id", "add", `{"kind":"security"}`, "id"},
		{"empty id", "add", `{"id":""}`, "id"},
		{"non-string id", "add", `{"id":42}`, "id"},
		{"null id", "add", `{"id":null}`, "id"},
		{"forged __op", "add", `{"id":"x","__op":"del"}`, "__op"},
		{"oversize row", "add", `{"id":"x","blob":"` + strings.Repeat("y", 64<<10) + `"}`, "exceeds"},
		{"array row", "add", `["nope"]`, "row object"},
		{"scalar row", "del", `"nope"`, "JSON object"},
		{"empty arguments", "add", `{}`, "id"},
		{"del missing id", "del", `{}`, "id"},
		{"rows not array", "add", `{"rows":"nope"}`, "array"},
		{"empty rows", "add", `{"rows":[]}`, "no rows"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sb := stageSandbox(t)
			session := startSession(t, sb)
			text, isErr := callTool(t, session, tc.tool, json.RawMessage(tc.args))
			if !isErr {
				t.Fatalf("hostile row must answer isError, got %q", text)
			}
			if !strings.HasPrefix(text, "error: ") || !strings.Contains(text, tc.wantIn) {
				t.Fatalf("error text = %q, want prefix %q and substring %q", text, "error: ", tc.wantIn)
			}
			if got := resultFileBytes(t, sb); got != "" {
				t.Fatalf("rejected row appended %q, want nothing", got)
			}
		})
	}
}

func TestServeUnknownToolIsProtocolError(t *testing.T) {
	sb := stageSandbox(t)
	session := startSession(t, sb)
	// Unknown tools are the SDK's JSON-RPC error, not an isError result:
	// the harness owns protocol mistakes, the model owns row mistakes.
	_, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "exec",
		Arguments: json.RawMessage(`{}`),
	})
	if err == nil || !strings.Contains(err.Error(), `unknown tool "exec"`) {
		t.Fatalf("unknown tool err = %v, want unknown-tool protocol error", err)
	}
	if got := resultFileBytes(t, sb); got != "" {
		t.Fatalf("protocol error appended %q, want nothing", got)
	}
}

// TestServeEndToEndStdio drives the built binary over real stdio pipes
// exactly the way a staged harness config launches it: `serve --sandbox
// DIR`, MCP tools only, clean exit on client disconnect.
func TestServeEndToEndStdio(t *testing.T) {
	sb := stageSandbox(t)
	var stderr strings.Builder
	cmd := exec.Command(testBin, "serve", "--sandbox", sb.Dir)
	cmd.Stderr = &stderr
	client := mcp.NewClient(&mcp.Implementation{Name: "serve-test", Version: "v0"}, nil)
	session, err := client.Connect(context.Background(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if text, isErr := callTool(t, session, "add", json.RawMessage(`{"id":"e2e-1","kind":"security","title":"t"}`)); isErr || text != "ok 1" {
		t.Fatalf("add = (%q, isError %v), want (ok 1, false)", text, isErr)
	}
	if text, isErr := callTool(t, session, "del", json.RawMessage(`{"id":"e2e-1"}`)); isErr || text != "ok 2" {
		t.Fatalf("del = (%q, isError %v), want (ok 2, false)", text, isErr)
	}
	want := "{\"__op\":\"add\",\"id\":\"e2e-1\",\"kind\":\"security\",\"title\":\"t\"}\n{\"__op\":\"del\",\"id\":\"e2e-1\"}\n"
	if got := resultFileBytes(t, sb); got != want {
		t.Fatalf("file bytes = %q, want %q", got, want)
	}
	// Close initiates the client-side shutdown: stdin closes, the server
	// sees EOF and exits 0; the transport waits for the process.
	session.Close()
	if cmd.ProcessState == nil || !cmd.ProcessState.Success() {
		t.Fatalf("server must exit cleanly on disconnect, state = %v", cmd.ProcessState)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr must stay silent in a clean session, got %q", stderr.String())
	}
}

func TestServeFlags(t *testing.T) {
	t.Run("positional args are flag misuse", func(t *testing.T) {
		var stderr strings.Builder
		if code := runServe([]string{"extra"}, &stderr); code != 2 {
			t.Fatalf("exit = %d, want 2", code)
		}
	})
	t.Run("bad flag is flag misuse", func(t *testing.T) {
		var stderr strings.Builder
		if code := runServe([]string{"--nope"}, &stderr); code != 2 {
			t.Fatalf("exit = %d, want 2", code)
		}
	})
	t.Run("missing sandbox dir fails", func(t *testing.T) {
		var stderr strings.Builder
		code := runServe([]string{"--sandbox", "/nonexistent/letsreview-run"}, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), "not a directory") {
			t.Fatalf("exit = %d stderr = %q, want 1 naming the bad directory", code, stderr.String())
		}
	})
	t.Run("run routes serve to the server", func(t *testing.T) {
		var stdout, stderr strings.Builder
		code := run([]string{"serve", "--sandbox", "/nonexistent/letsreview-run"}, strings.NewReader(""), &stdout, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), "not a directory") {
			t.Fatalf("exit = %d stderr = %q, want the serve path taken", code, stderr.String())
		}
		if stdout.Len() != 0 {
			t.Fatalf("diagnostics must stay off stdout, got %q", stdout.String())
		}
	})
}
