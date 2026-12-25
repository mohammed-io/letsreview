package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type serverACPCase struct {
	Match  string
	Answer string
}

// writeServerACP writes a minimal ACP stdio server (python3, test-only)
// returning the answer matching the prompt marker. hangMatches sleep 30s
// (until the server cancels the process group); sentinelHangMatch sleeps
// only once sentinel exists.
func writeServerACP(t *testing.T, name string, cases []serverACPCase, hangMatches []string, sentinel, sentinelHangMatch string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake ACP server is unix-only")
	}
	path := filepath.Join(t.TempDir(), name)
	q := func(s string) string {
		b, _ := json.Marshal(s)
		return string(b)
	}
	var casePy strings.Builder
	casePy.WriteString("        answer = \"\"\n")
	for i, c := range cases {
		kw := "if"
		if i > 0 {
			kw = "elif"
		}
		fmt.Fprintf(&casePy, "        %s %s in prompt:\n            answer = %s\n", kw, q(c.Match), q(c.Answer))
	}
	var hangPy strings.Builder
	for _, m := range hangMatches {
		fmt.Fprintf(&hangPy, "        if %s in prompt:\n            time.sleep(30)\n", q(m))
	}
	if sentinel != "" && sentinelHangMatch != "" {
		fmt.Fprintf(&hangPy, "        if os.path.exists(%s) and %s in prompt:\n            time.sleep(30)\n", q(sentinel), q(sentinelHangMatch))
	}
	script := fmt.Sprintf(`#!/usr/bin/env python3
import sys, json, os, time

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
        send({"jsonrpc": "2.0", "id": i, "result": {"protocolVersion": 1, "agentCapabilities": {}}})
    elif method == "session/new":
        send({"jsonrpc": "2.0", "id": i, "result": {"sessionId": "fake-session", "configOptions": [
            {"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": "default", "options": []},
            {"id": "effort", "name": "Effort", "category": "thought_level", "type": "select", "currentValue": "default", "options": []}
        ]}})
    elif method == "session/set_config_option":
        send({"jsonrpc": "2.0", "id": i, "result": {"configOptions": []}})
    elif method == "session/prompt":
        prompt = msg.get("params", {}).get("prompt", [{}])[0].get("text", "")
%s%s        send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": "fake-session", "update": {"sessionUpdate": "agent_message_chunk", "messageId": "m1", "content": {"type": "text", "text": answer}}}})
        send({"jsonrpc": "2.0", "id": i, "result": {"stopReason": "end_turn"}})
    elif i is not None:
        send({"jsonrpc": "2.0", "id": i, "error": {"code": -32601, "message": "unknown method"}})
`, casePy.String(), hangPy.String())
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeServerACPFailing(t *testing.T, name, message string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake ACP server is unix-only")
	}
	path := filepath.Join(t.TempDir(), name)
	b, _ := json.Marshal(message)
	script := fmt.Sprintf(`#!/usr/bin/env python3
import sys, json
def send(o):
    sys.stdout.write(json.dumps(o)+"\n"); sys.stdout.flush()
for line in sys.stdin:
    line=line.strip()
    if not line: continue
    try: msg=json.loads(line)
    except Exception: continue
    m=msg.get("method"); i=msg.get("id")
    if m=="initialize":
        send({"jsonrpc":"2.0","id":i,"result":{"protocolVersion":1,"agentCapabilities":{}}})
    elif m=="session/new":
        send({"jsonrpc":"2.0","id":i,"result":{"sessionId":"fake-session","configOptions":[{"id":"model","name":"Model","category":"model","type":"select","currentValue":"default","options":[]}]}})
    elif m=="session/set_config_option":
        send({"jsonrpc":"2.0","id":i,"result":{"configOptions":[]}})
    elif m=="session/prompt":
        send({"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fake-session","update":{"sessionUpdate":"agent_message_chunk","messageId":"m1","content":{"type":"text","text":"boom"}}}})
        send({"jsonrpc":"2.0","id":i,"error":{"code":-32000,"message":%s}})
`, string(b))
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

const (
	serverCannedLayers   = "```json\n{\"layers\":[{\"title\":\"Pipe layer\",\"description\":\"d\",\"files\":[{\"id\":\"file-1\"}]}]}\n```"
	serverCannedDescribe = "```json\n{\"files\":[{\"id\":\"file-1\",\"summary\":\"s\",\"summaries\":[{\"lines\":[1,2],\"severity\":\"low\",\"text\":\"t\"}]}],\"summary\":\"Pipe changes. Nothing risky.\"}\n```"
	serverCannedEmpty    = "```json\n{\"schemaVersion\":2,\"candidates\":[],\"empty\":true}\n```"
	serverCannedDiagrams = "```json\n{\"diagrams\":[],\"empty\":true}\n```"
)

func serverCannedCases() []serverACPCase {
	return []serverACPCase{
		{"coherent product capabilities", serverCannedLayers},
		{"writes prose only", serverCannedDescribe},
		{"attacker-controlled inputs", serverCannedEmpty},
		{"Draw sequence diagrams", serverCannedDiagrams},
		{"Find correctness and performance defects", serverCannedEmpty},
	}
}
