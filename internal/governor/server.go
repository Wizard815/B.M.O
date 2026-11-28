package governor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// Handler serves the governor's API (over a unix socket in the volume shared
// with B.M.O):
//
//	GET  /boxes        every box
//	GET  /boxes/{id}   one box, by container id or prefix
//	PUT  /boxes/{id}   set its Profile (JSON); {} goes back to the default
//	GET  /default      the default profile
func (g *Governor) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /boxes", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, g.Boxes())
	})
	mux.HandleFunc("GET /boxes/{id}", func(w http.ResponseWriter, r *http.Request) {
		b, ok := g.Box(r.PathValue("id"))
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such box"})
			return
		}
		writeJSON(w, http.StatusOK, b)
	})
	mux.HandleFunc("PUT /boxes/{id}", func(w http.ResponseWriter, r *http.Request) {
		var p Profile
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&p); err != nil && err != io.EOF {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "profile must be JSON"})
			return
		}
		b, err := g.SetProfile(r.PathValue("id"), p)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, b)
	})
	mux.HandleFunc("GET /default", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, g.Default)
	})
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// Client talks to a governor over its unix socket.
type Client struct {
	Socket string
	hc     *http.Client
}

// NewClient makes a client for the socket at path.
func NewClient(path string) *Client {
	return &Client{Socket: path, hc: &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
	}}}
}

// Box reads one box.
func (c *Client) Box(ctx context.Context, id string) (Box, error) {
	var b Box
	return b, c.do(ctx, http.MethodGet, "/boxes/"+id, nil, &b)
}

// Default reads the default profile.
func (c *Client) Default(ctx context.Context) (Profile, error) {
	var p Profile
	return p, c.do(ctx, http.MethodGet, "/default", nil, &p)
}

// SetProfile sets a box's profile; the zero Profile means the default.
func (c *Client) SetProfile(ctx context.Context, id string, p Profile) (Box, error) {
	var b Box
	return b, c.do(ctx, http.MethodPut, "/boxes/"+id, p, &b)
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://governor"+path, body)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&e)
		return fmt.Errorf("governor %s %s: %s %s", method, path, resp.Status, e.Error)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}
