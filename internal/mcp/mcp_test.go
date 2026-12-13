package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func exchange(t *testing.T, s *Server, in string) []map[string]any {
	t.Helper()
	var out strings.Builder
	if err := s.Serve(context.Background(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	var msgs []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("bad line %q", line)
		}
		msgs = append(msgs, m)
	}
	return msgs
}

func byID(msgs []map[string]any, id float64) map[string]any {
	for _, m := range msgs {
		if m["id"] == id {
			return m
		}
	}
	return nil
}

func TestServer(t *testing.T) {
	s := &Server{Name: "portal", Version: "v1", Instructions: "use it", Tools: []Tool{{
		Name: "echo", InputSchema: map[string]any{"type": "object"},
		Handle: func(_ context.Context, a json.RawMessage) (string, error) {
			var p struct{ Say string }
			json.Unmarshal(a, &p)
			if p.Say == "" {
				return "", errors.New("say something")
			}
			return p.Say, nil
		},
	}}}
	msgs := exchange(t, s, strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"say":"hi"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"echo"}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"nope"}}`,
		`{"jsonrpc":"2.0","id":6,"method":"resources/list"}`,
		`not json`,
		`{"jsonrpc":"2.0","id":7,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`,
		`{"jsonrpc":"2.0","id":8,"method":"ping"}`,
	}, "\n"))
	if len(msgs) != 9 {
		t.Fatalf("%d answers to 9 requests: %v", len(msgs), msgs)
	}
	init := byID(msgs, 1)["result"].(map[string]any)
	if init["protocolVersion"] != "2025-06-18" || init["instructions"] != "use it" || init["serverInfo"].(map[string]any)["name"] != "portal" {
		t.Fatalf("initialize: %v", init)
	}
	if v := byID(msgs, 7)["result"].(map[string]any)["protocolVersion"]; v != Versions[0] {
		t.Fatalf("unknown version answered with %v", v)
	}
	if tools := byID(msgs, 2)["result"].(map[string]any)["tools"].([]any); len(tools) != 1 || tools[0].(map[string]any)["name"] != "echo" {
		t.Fatalf("tools/list: %v", tools)
	}
	ok := byID(msgs, 3)["result"].(map[string]any)
	if ok["isError"] != false || ok["content"].([]any)[0].(map[string]any)["text"] != "hi" {
		t.Fatalf("call: %v", ok)
	}
	if failed := byID(msgs, 4)["result"].(map[string]any); failed["isError"] != true {
		t.Fatalf("a tool error is a failed call, not a protocol error: %v", failed)
	}
	for id, code := range map[float64]float64{5: -32602, 6: -32601} {
		if e := byID(msgs, id)["error"].(map[string]any); e["code"] != code {
			t.Fatalf("id %v: %v", id, e)
		}
	}
	if byID(msgs, 8)["result"] == nil {
		t.Fatal("ping")
	}
}

// A cancelled call stops, and gets no answer.
func TestCancel(t *testing.T) {
	stopped := make(chan struct{})
	s := &Server{Tools: []Tool{{Name: "slow", Handle: func(ctx context.Context, _ json.RawMessage) (string, error) {
		<-ctx.Done()
		close(stopped)
		return "", ctx.Err()
	}}}}
	r, w := io.Pipe()
	var out strings.Builder
	done := make(chan error)
	go func() { done <- s.Serve(context.Background(), r, &out) }()
	io.WriteString(w, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"slow"}}`+"\n")
	time.Sleep(50 * time.Millisecond)
	io.WriteString(w, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":9}}`+"\n")
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("not cancelled")
	}
	w.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("answered a cancelled call: %s", out.String())
	}
}
