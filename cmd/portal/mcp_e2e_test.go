package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// M8: an agent uses a project's secrets through `portal mcp` without seeing
// them, and a revoke from another terminal stops it at its next call.
func TestAgentSessionOverMCP(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary and runs a relay")
	}
	tmp, bin, url := startCLIRelay(t)
	laptop := newCLIMachine(t, bin, tmp, "laptop", "git@github.com:acme/api.git")
	laptop.ok("login", "--relay", url, "--name", "macbook-pro")
	const stripe = "sk_test_e2e_0123456789abcdef"
	laptop.write(".env", "STRIPE_KEY="+stripe+"\nPUBLIC_URL=https://acme.dev\n")
	laptop.ok("init")

	out := laptop.ok("session", "new", "--name", "claude", "--reveal", "PUBLIC_URL")
	token := regexp.MustCompile(`pst_[a-z0-9]{52}`).FindString(out)
	if token == "" || !strings.Contains(out, "claude mcp add portal -e PORTAL_SESSION="+token) {
		t.Fatalf("session new:\n%s", out)
	}

	cmd := exec.Command(bin, "mcp")
	cmd.Dir, cmd.Env = laptop.repo, append(laptop.env(), "PORTAL_SESSION="+token)
	in, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	lines := bufio.NewScanner(stdout)
	id := 0
	rpc := func(method string, params any) map[string]any {
		t.Helper()
		id++
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		io.WriteString(in, string(b)+"\n")
		if !lines.Scan() {
			t.Fatalf("%s: no answer", method)
		}
		var m map[string]any
		json.Unmarshal(lines.Bytes(), &m)
		if m["error"] != nil {
			t.Fatalf("%s: %v", method, m["error"])
		}
		return m["result"].(map[string]any)
	}
	tool := func(name string, args map[string]any) (string, bool) {
		r := rpc("tools/call", map[string]any{"name": name, "arguments": args})
		return r["content"].([]any)[0].(map[string]any)["text"].(string), r["isError"].(bool)
	}

	rpc("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "e2e", "version": "1"}})
	io.WriteString(in, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n")
	if text, _ := tool("list_secrets", nil); !strings.Contains(text, "STRIPE_KEY") || strings.Contains(text, stripe) {
		t.Fatalf("list:\n%s", text)
	}
	text, failed := tool("run_with_secrets", map[string]any{"command": `echo "$STRIPE_KEY"; printf %s "$STRIPE_KEY" | wc -c`})
	if failed || !strings.Contains(text, "[secret STRIPE_KEY]") || !strings.Contains(text, "28") || strings.Contains(text, stripe) {
		t.Fatalf("run:\n%s", text)
	}
	if _, failed := tool("get_secret", map[string]any{"key": "STRIPE_KEY"}); !failed {
		t.Fatal("revealed a use-only key")
	}
	if text, failed := tool("get_secret", map[string]any{"key": "PUBLIC_URL"}); failed || text != "https://acme.dev" {
		t.Fatalf("reveal: %s", text)
	}

	laptop.ok("session", "revoke", "claude")
	if text, failed := tool("list_secrets", nil); !failed || !strings.Contains(text, "revoked") {
		t.Fatalf("after revoke: %s", text)
	}
	in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("portal mcp: %v", err)
	}

	log := laptop.ok("session", "log", "claude")
	for _, want := range []string{"created", "list", "run", "reveal", "refused"} {
		if !strings.Contains(log, want) {
			t.Fatalf("log has no %s:\n%s", want, log)
		}
	}
	for _, f := range []string{"sessions.json", "broker.log"} {
		b, _ := os.ReadFile(filepath.Join(laptop.home, f))
		if strings.Contains(string(b), stripe) || strings.Contains(string(b), token) {
			t.Fatalf("%s holds a secret", f)
		}
	}
}
