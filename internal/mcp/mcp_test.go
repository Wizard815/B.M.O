package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"
)

// A tiny stdio server: answers initialize, tools/list and tools/call, and
// sends one elicitation request the client must refuse.
func fakeServer(t *testing.T, in io.Reader, out io.Writer) {
	sc := bufio.NewScanner(in)
	enc := json.NewEncoder(out)
	for sc.Scan() {
		var req Request
		if json.Unmarshal(sc.Bytes(), &req) != nil || len(req.ID) == 0 {
			continue
		}
		switch req.Method {
		case "initialize":
			_ = enc.Encode(Response{JSONRPC: "2.0", ID: req.ID, Result: json.RawMessage(`{"instructions":"hi"}`)})
		case "tools/list":
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": 99, "method": "elicitation/create"})
			_ = enc.Encode(Response{JSONRPC: "2.0", ID: req.ID, Result: json.RawMessage(`{"tools":[{"name":"a","description":"","inputSchema":{}}]}`)})
		case "tools/call":
			_ = enc.Encode(Response{JSONRPC: "2.0", ID: req.ID, Result: json.RawMessage(`{"content":[{"type":"text","text":"done"}]}`)})
		}
	}
}

func TestMCP_ClientHandshakeListAndCall(t *testing.T) {
	cr, sw := io.Pipe()
	sr, cw := io.Pipe()
	go fakeServer(t, sr, sw)
	c := NewClient(cr, cw, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if ins, err := c.Initialize(ctx, "test", "1"); err != nil || ins != "hi" {
		t.Fatalf("%q %v", ins, err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil || len(tools) != 1 || tools[0].Name != "a" {
		t.Fatalf("%v %v", tools, err)
	}
	res, err := c.CallTool(ctx, "a", nil)
	if err != nil || string(res) != `{"content":[{"type":"text","text":"done"}]}` {
		t.Fatalf("%s %v", res, err)
	}
	sw.Close()
	<-c.Done()
	if _, err := c.CallTool(ctx, "a", nil); err == nil {
		t.Fatal("a call after the server closed should fail")
	}
}
