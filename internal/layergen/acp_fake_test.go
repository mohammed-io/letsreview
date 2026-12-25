package layergen

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type fakeACPCase struct {
	Match  string
	Answer string
}

func pyQuote(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

// writeFakeACP writes a minimal ACP stdio server (python3, test-only) that
// answers initialize/session/new/set_config_option/prompt and records the
// prompt and expanded @references when captureDir is set.
func writeFakeACP(t *testing.T, name, captureDir string, cases []fakeACPCase, initErr string, failUnmatched bool) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake ACP server is unix-only")
	}
	path := filepath.Join(t.TempDir(), name)

	var casesPy strings.Builder
	casesPy.WriteString("        answer = None\n")
	for i, c := range cases {
		kw := "if"
		if i > 0 {
			kw = "elif"
		}
		fmt.Fprintf(&casesPy, "        %s %s in prompt:\n            answer = %s\n", kw, pyQuote(c.Match), pyQuote(c.Answer))
	}
	failLine := ""
	if failUnmatched {
		failLine = "        if answer is None:\n            send({\"jsonrpc\": \"2.0\", \"id\": i, \"error\": {\"code\": -32000, \"message\": \"boom: agent exploded\"}})\n            continue\n"
	}
	initErrLine := ""
	if initErr != "" {
		initErrLine = fmt.Sprintf("        send({\"jsonrpc\": \"2.0\", \"id\": i, \"error\": {\"code\": -32000, \"message\": %s}})\n        continue\n", pyQuote(initErr))
	}
	script := fmt.Sprintf(`#!/usr/bin/env python3
import sys, json, os, re

CAPTURE = %s

def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    try:
        msg = json.loads(line)
    except Exception:
        continue
    method = msg.get("method")
    i = msg.get("id")
    if method == "initialize":
%s        send({"jsonrpc": "2.0", "id": i, "result": {"protocolVersion": 1, "agentCapabilities": {}}})
    elif method == "session/new":
        send({"jsonrpc": "2.0", "id": i, "result": {"sessionId": "fake-session", "configOptions": [
            {"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": "default", "options": []},
            {"id": "effort", "name": "Effort", "category": "thought_level", "type": "select", "currentValue": "default", "options": []},
            {"id": "mode", "name": "Mode", "category": "mode", "type": "select", "currentValue": "default", "options": []}
        ]}})
    elif method == "session/set_config_option":
        if CAPTURE:
            with open(os.path.join(CAPTURE, "config.txt"), "a") as f:
                f.write(json.dumps(msg.get("params", {})) + "\n")
        send({"jsonrpc": "2.0", "id": i, "result": {"configOptions": []}})
    elif method == "session/prompt":
        prompt = msg.get("params", {}).get("prompt", [{}])[0].get("text", "")
        if CAPTURE:
            with open(os.path.join(CAPTURE, "calls.txt"), "a") as f:
                f.write(prompt + "\n---CALL---\n")
            for ref in re.findall(r"@([A-Za-z0-9_./-]+)", prompt):
                if os.path.isfile(ref):
                    with open(os.path.join(CAPTURE, "refs.txt"), "a") as f:
                        f.write(open(ref, encoding="utf-8", errors="replace").read())
%s%s        send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": "fake-session", "update": {"sessionUpdate": "agent_message_chunk", "messageId": "m1", "content": {"type": "text", "text": answer}}}})
        send({"jsonrpc": "2.0", "id": i, "result": {"stopReason": "end_turn"}})
    elif i is not None:
        send({"jsonrpc": "2.0", "id": i, "error": {"code": -32601, "message": "unknown method"}})
`, pyQuote(captureDir), initErrLine, casesPy.String(), failLine)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}
