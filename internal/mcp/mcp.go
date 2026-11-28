// Package mcp holds the small slice of the Model Context Protocol that B.M.O
// needs: JSON-RPC messages, tool descriptions, and a client for a server that
// speaks over stdin and stdout (Godot MCP Runtime inside each run).
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

// ProtocolVersion is the MCP revision B.M.O offers and asks for.
const ProtocolVersion = "2025-06-18"

// Request is a JSON-RPC request or notification (no ID).
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response is a JSON-RPC response.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Error is a JSON-RPC error object.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return fmt.Sprintf("mcp error %d: %s", e.Code, e.Message) }

// Standard JSON-RPC error codes.
const (
	CodeParse          = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternal       = -32603
)

// Tool is one entry of tools/list.
type Tool struct {
	Name         string          `json:"name"`
	Title        string          `json:"title,omitempty"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema,omitempty"`
	Annotations  json.RawMessage `json:"annotations,omitempty"`
}

// Content is one block of a tool result.
type Content struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// CallResult is the result of tools/call.
type CallResult struct {
	Content           []Content       `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
}

// TextResult is a successful result holding one text block.
func TextResult(text string) CallResult {
	return CallResult{Content: []Content{{Type: "text", Text: text}}}
}

// ErrorResult is a failed result holding one text block, which tells the
// model what went wrong without failing the JSON-RPC call.
func ErrorResult(text string) CallResult {
	return CallResult{Content: []Content{{Type: "text", Text: text}}, IsError: true}
}

// Client talks to one MCP server over a pair of streams, one JSON message
// per line. Calls may be issued from many goroutines.
type Client struct {
	w   io.Writer
	wmu sync.Mutex

	next    atomic.Int64
	mu      sync.Mutex
	pending map[string]chan Response
	closed  chan struct{}
	err     error
}

// NewClient starts reading responses from r. Messages that are not
// responses (server notifications and requests) are passed to onOther,
// which may be nil.
func NewClient(r io.Reader, w io.Writer, onOther func(Request)) *Client {
	c := &Client{w: w, pending: map[string]chan Response{}, closed: make(chan struct{})}
	go c.read(r, onOther)
	return c
}

func (c *Client) read(r io.Reader, onOther func(Request)) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		var probe struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(line, &probe) != nil {
			continue
		}
		if probe.Method != "" {
			var req Request
			if json.Unmarshal(line, &req) == nil {
				if len(req.ID) > 0 {
					// Server-to-client requests (sampling, elicitation) are not
					// supported; answer so the server does not wait.
					// Sent from its own goroutine so a server that is busy
					// writing cannot block this reader.
					go c.send(Response{JSONRPC: "2.0", ID: req.ID, Error: &Error{Code: CodeMethodNotFound, Message: "not supported by B.M.O"}})
				}
				if onOther != nil {
					onOther(req)
				}
			}
			continue
		}
		var resp Response
		if json.Unmarshal(line, &resp) != nil {
			continue
		}
		c.mu.Lock()
		ch := c.pending[string(resp.ID)]
		delete(c.pending, string(resp.ID))
		c.mu.Unlock()
		if ch != nil {
			ch <- resp
		}
	}
	c.mu.Lock()
	c.err = sc.Err()
	if c.err == nil {
		c.err = io.EOF
	}
	c.mu.Unlock()
	close(c.closed)
}

func (c *Client) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = c.w.Write(append(b, '\n'))
	return err
}

// Call sends a request and waits for its response.
func (c *Client) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := json.RawMessage(fmt.Sprintf("%d", c.next.Add(1)))
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	ch := make(chan Response, 1)
	c.mu.Lock()
	c.pending[string(id)] = ch
	c.mu.Unlock()
	if err := c.send(Request{JSONRPC: "2.0", ID: id, Method: method, Params: raw}); err != nil {
		return nil, err
	}
	select {
	case resp := <-ch:
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp.Result, nil
	case <-c.closed:
		return nil, fmt.Errorf("mcp server closed: %w", c.err)
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, string(id))
		c.mu.Unlock()
		return nil, ctx.Err()
	}
}

// Notify sends a notification.
func (c *Client) Notify(method string, params any) error {
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		raw = b
	}
	return c.send(Request{JSONRPC: "2.0", Method: method, Params: raw})
}

// Initialize runs the MCP handshake and returns the server's instructions.
func (c *Client) Initialize(ctx context.Context, name, version string) (string, error) {
	res, err := c.Call(ctx, "initialize", map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]string{"name": name, "version": version},
	})
	if err != nil {
		return "", err
	}
	var init struct {
		Instructions string `json:"instructions"`
	}
	_ = json.Unmarshal(res, &init)
	return init.Instructions, c.Notify("notifications/initialized", nil)
}

// ListTools returns every tool, following pagination.
func (c *Client) ListTools(ctx context.Context) ([]Tool, error) {
	var all []Tool
	cursor := ""
	for {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		res, err := c.Call(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var page struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(res, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Tools...)
		if page.NextCursor == "" {
			return all, nil
		}
		cursor = page.NextCursor
	}
}

// CallTool runs one tool.
func (c *Client) CallTool(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	return c.Call(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
}

// Done is closed when the server's output ends.
func (c *Client) Done() <-chan struct{} { return c.closed }

// ErrClosed reports whether err came from a closed server.
func ErrClosed(err error) bool { return errors.Is(err, io.EOF) }
