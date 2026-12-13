// Package mcp is a small Model Context Protocol server over stdio: JSON-RPC
// 2.0, one message per line, with tools and nothing else. It is all Portal's
// broker needs, without a dependency in the binary that handles secrets.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sync"
)

// Versions are the protocol revisions this server speaks, newest first.
var Versions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// Tool is one tool the server offers.
type Tool struct {
	Name        string
	Description string
	InputSchema map[string]any
	// Handle runs the tool. An error is returned to the model as a failed
	// call (isError), not as a protocol error.
	Handle func(ctx context.Context, args json.RawMessage) (string, error)
}

// Server answers MCP requests.
type Server struct {
	Name, Version string
	Instructions  string // shown to the model on initialize
	Tools         []Tool
}

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// JSON-RPC error codes.
const (
	codeParse          = -32700
	codeInvalidRequest = -32600
	codeNoMethod       = -32601
	codeInvalidParams  = -32602
)

// Serve answers requests from r on w until r ends or ctx is done. Requests
// run concurrently; a notifications/cancelled stops the one it names.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var (
		mu      sync.Mutex // guards w and running
		running = map[string]context.CancelFunc{}
		wg      sync.WaitGroup
	)
	send := func(m message) {
		m.JSONRPC = "2.0"
		b, err := json.Marshal(m)
		if err != nil {
			b, _ = json.Marshal(message{JSONRPC: "2.0", ID: m.ID, Error: &rpcError{Code: -32603, Message: err.Error()}})
		}
		mu.Lock()
		defer mu.Unlock()
		w.Write(append(b, '\n'))
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var m message
		if err := json.Unmarshal(line, &m); err != nil {
			send(message{ID: json.RawMessage("null"), Error: &rpcError{Code: codeParse, Message: "not JSON"}})
			continue
		}
		if len(m.ID) == 0 || string(m.ID) == "null" {
			if m.Method == "notifications/cancelled" {
				var p struct {
					RequestID json.RawMessage `json:"requestId"`
				}
				json.Unmarshal(m.Params, &p)
				mu.Lock()
				if cancel := running[string(p.RequestID)]; cancel != nil {
					cancel()
				}
				mu.Unlock()
			}
			continue // other notifications (initialized, …) need no answer
		}
		if m.Method == "" {
			continue // a response to something we never send
		}
		rctx, cancel := context.WithCancel(ctx)
		id := string(m.ID)
		mu.Lock()
		running[id] = cancel
		mu.Unlock()
		wg.Add(1)
		go func(m message) {
			defer wg.Done()
			defer func() {
				mu.Lock()
				delete(running, id)
				mu.Unlock()
				cancel()
			}()
			res, rerr := s.handle(rctx, m)
			if rctx.Err() != nil && ctx.Err() == nil {
				return // cancelled: the client expects no answer
			}
			send(message{ID: m.ID, Result: res, Error: rerr})
		}(m)
	}
	wg.Wait()
	return sc.Err()
}

func (s *Server) handle(ctx context.Context, m message) (any, *rpcError) {
	switch m.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(m.Params, &p)
		v := Versions[0]
		if slices.Contains(Versions, p.ProtocolVersion) {
			v = p.ProtocolVersion
		}
		return map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": s.Name, "version": s.Version},
			"instructions":    s.Instructions,
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		tools := make([]map[string]any, 0, len(s.Tools))
		for _, t := range s.Tools {
			tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": t.InputSchema})
		}
		return map[string]any{"tools": tools}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: "bad params"}
		}
		for _, t := range s.Tools {
			if t.Name != p.Name {
				continue
			}
			args := p.Arguments
			if len(args) == 0 || string(args) == "null" {
				args = json.RawMessage("{}")
			}
			text, err := t.Handle(ctx, args)
			if err != nil {
				return result(err.Error(), true), nil
			}
			return result(text, false), nil
		}
		return nil, &rpcError{Code: codeInvalidParams, Message: fmt.Sprintf("no tool %q", p.Name)}
	case "":
		return nil, &rpcError{Code: codeInvalidRequest, Message: "no method"}
	}
	return nil, &rpcError{Code: codeNoMethod, Message: "method not found: " + m.Method}
}

func result(text string, isError bool) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": isError}
}
