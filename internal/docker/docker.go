// Package docker is a small client for the parts of the Docker Engine API
// that B.M.O uses: create, copy files in, start, inspect, stop and remove
// run containers. It talks to the rootless Docker sidecar, never to the
// Unraid host's socket.
package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// APIVersion is the Engine API version B.M.O asks for (Docker 24 and up).
const APIVersion = "v1.43"

// Client talks to one Docker daemon.
type Client struct {
	base string
	http *http.Client
}

// New makes a client for host: unix:///path/docker.sock or tcp://host:port.
func New(host string) (*Client, error) {
	u, err := url.Parse(host)
	if err != nil {
		return nil, fmt.Errorf("docker host %q: %w", host, err)
	}
	switch u.Scheme {
	case "unix":
		path := u.Path
		tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		}}
		return &Client{base: "http://docker/" + APIVersion, http: &http.Client{Transport: tr}}, nil
	case "tcp", "http":
		return &Client{base: "http://" + u.Host + "/" + APIVersion, http: &http.Client{}}, nil
	default:
		return nil, fmt.Errorf("docker host %q: use unix:// or tcp://", host)
	}
}

// NewWithHTTP makes a client against a plain HTTP base URL (tests).
func NewWithHTTP(base string, hc *http.Client) *Client {
	return &Client{base: strings.TrimRight(base, "/") + "/" + APIVersion, http: hc}
}

// Error is a non-2xx answer from the daemon.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("docker: %d %s", e.Status, e.Message) }

// NotFound reports whether err is a 404 from the daemon.
func NotFound(err error) bool {
	e, ok := err.(*Error)
	return ok && e.Status == http.StatusNotFound
}

func (c *Client) do(ctx context.Context, method, path string, body io.Reader, ctype string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("docker: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return nil
	}
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var m struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(b, &m) != nil || m.Message == "" {
			m.Message = strings.TrimSpace(string(b))
		}
		return &Error{Status: resp.StatusCode, Message: m.Message}
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	return c.do(ctx, method, path, body, "application/json", out)
}

// Ping checks the daemon answers.
func (c *Client) Ping(ctx context.Context) error {
	return c.do(ctx, http.MethodGet, "/_ping", nil, "", nil)
}

// Spec is what B.M.O sets when it creates a run container.
type Spec struct {
	Name     string
	Image    string
	Env      []string
	Labels   map[string]string
	Ports    []string // container ports like "7070/tcp", published on a free host port
	BindIP   string   // host address the ports are published on; "" = all
	MemoryMB int64
	CPUs     float64
	PidsMax  int64
	GPU      string // "", or "nvidia" to request the NVIDIA runtime's GPUs
	Network  string // "" = the daemon's default bridge

	CPUShares   int64 // CPU weight against other containers (Docker's default is 1024); 0 = default
	OOMScoreAdj int   // higher = killed first when memory runs out; 0 = default
}

type portBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

// Create makes a container and returns its ID.
func (c *Client) Create(ctx context.Context, s Spec) (string, error) {
	exposed := map[string]struct{}{}
	bindings := map[string][]portBinding{}
	for _, p := range s.Ports {
		exposed[p] = struct{}{}
		bindings[p] = []portBinding{{HostIP: s.BindIP, HostPort: ""}}
	}
	host := map[string]any{
		"PortBindings":   bindings,
		"Memory":         s.MemoryMB << 20,
		"NanoCpus":       int64(s.CPUs * 1e9),
		"SecurityOpt":    []string{"no-new-privileges"},
		"CapDrop":        []string{"ALL"},
		"ReadonlyRootfs": false,
		"ShmSize":        int64(256 << 20),
		"Init":           true,
	}
	if s.PidsMax > 0 {
		host["PidsLimit"] = s.PidsMax
	}
	if s.CPUShares > 0 {
		host["CpuShares"] = s.CPUShares
	}
	if s.OOMScoreAdj != 0 {
		host["OomScoreAdj"] = s.OOMScoreAdj
	}
	if s.Network != "" {
		host["NetworkMode"] = s.Network
	}
	if s.GPU == "nvidia" {
		host["DeviceRequests"] = []map[string]any{{
			"Driver":       "nvidia",
			"Count":        1,
			"Capabilities": [][]string{{"gpu", "graphics", "utility", "compute", "display"}},
		}}
	}
	body := map[string]any{
		"Image":        s.Image,
		"Env":          s.Env,
		"Labels":       s.Labels,
		"ExposedPorts": exposed,
		"HostConfig":   host,
	}
	var out struct {
		ID string `json:"Id"`
	}
	path := "/containers/create"
	if s.Name != "" {
		path += "?name=" + url.QueryEscape(s.Name)
	}
	if err := c.doJSON(ctx, http.MethodPost, path, body, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

// PutArchive unpacks a tar stream into dir inside the container.
func (c *Client) PutArchive(ctx context.Context, id, dir string, tar io.Reader) error {
	return c.do(ctx, http.MethodPut, "/containers/"+id+"/archive?path="+url.QueryEscape(dir), tar, "application/x-tar", nil)
}

// Start starts a created container.
func (c *Client) Start(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+id+"/start", nil, "", nil)
}

// Stop stops a container, killing it after grace.
func (c *Client) Stop(ctx context.Context, id string, grace time.Duration) error {
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/containers/%s/stop?t=%d", id, int(grace.Seconds())), nil, "", nil)
}

// Remove deletes a container and its anonymous volumes.
func (c *Client) Remove(ctx context.Context, id string) error {
	err := c.do(ctx, http.MethodDelete, "/containers/"+id+"?force=1&v=1", nil, "", nil)
	if NotFound(err) {
		return nil
	}
	return err
}

// State is the part of an inspect B.M.O reads.
type State struct {
	Running  bool
	Status   string
	ExitCode int
	Ports    map[string]string // "7070/tcp" -> host port
}

// Inspect reads a container's state and published ports.
func (c *Client) Inspect(ctx context.Context, id string) (State, error) {
	var out struct {
		State struct {
			Running  bool   `json:"Running"`
			Status   string `json:"Status"`
			ExitCode int    `json:"ExitCode"`
		} `json:"State"`
		NetworkSettings struct {
			Ports map[string][]portBinding `json:"Ports"`
		} `json:"NetworkSettings"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/containers/"+id+"/json", nil, &out); err != nil {
		return State{}, err
	}
	st := State{Running: out.State.Running, Status: out.State.Status, ExitCode: out.State.ExitCode, Ports: map[string]string{}}
	for p, bs := range out.NetworkSettings.Ports {
		for _, b := range bs {
			if b.HostPort != "" {
				st.Ports[p] = b.HostPort
				break
			}
		}
	}
	return st, nil
}

// ListByLabel returns IDs of containers (running or not) with label=value,
// or with the label at all when value is empty.
func (c *Client) ListByLabel(ctx context.Context, label, value string) ([]string, error) {
	filter := label
	if value != "" {
		filter += "=" + value
	}
	f, _ := json.Marshal(map[string][]string{"label": {filter}})
	var out []struct {
		ID string `json:"Id"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/containers/json?all=1&filters="+url.QueryEscape(string(f)), nil, &out); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(out))
	for _, o := range out {
		ids = append(ids, o.ID)
	}
	return ids, nil
}

// Usage is one reading of a container's CPU and memory counters.
type Usage struct {
	CPUTotal   uint64 // container CPU time, ns
	SystemCPU  uint64 // host CPU time, ns
	OnlineCPUs int
	MemBytes   uint64 // in use, page cache left out
	MemLimit   uint64
}

// Stats reads a container's counters once, without waiting.
func (c *Client) Stats(ctx context.Context, id string) (Usage, error) {
	var out struct {
		CPUStats struct {
			CPUUsage struct {
				TotalUsage uint64 `json:"total_usage"`
			} `json:"cpu_usage"`
			SystemCPUUsage uint64 `json:"system_cpu_usage"`
			OnlineCPUs     int    `json:"online_cpus"`
		} `json:"cpu_stats"`
		MemoryStats struct {
			Usage uint64            `json:"usage"`
			Limit uint64            `json:"limit"`
			Stats map[string]uint64 `json:"stats"`
		} `json:"memory_stats"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/containers/"+id+"/stats?stream=false&one-shot=true", nil, &out); err != nil {
		return Usage{}, err
	}
	mem := out.MemoryStats.Usage
	// Same as `docker stats`: page cache is not the game's memory.
	if f, ok := out.MemoryStats.Stats["inactive_file"]; ok && f < mem {
		mem -= f
	} else if f, ok := out.MemoryStats.Stats["total_inactive_file"]; ok && f < mem {
		mem -= f
	}
	return Usage{CPUTotal: out.CPUStats.CPUUsage.TotalUsage, SystemCPU: out.CPUStats.SystemCPUUsage, OnlineCPUs: out.CPUStats.OnlineCPUs,
		MemBytes: mem, MemLimit: out.MemoryStats.Limit}, nil
}

// CoresUsed is how many CPU cores the container used between two readings.
func CoresUsed(prev, cur Usage) float64 {
	if cur.CPUTotal < prev.CPUTotal || cur.SystemCPU <= prev.SystemCPU || cur.OnlineCPUs == 0 {
		return 0
	}
	return float64(cur.CPUTotal-prev.CPUTotal) / float64(cur.SystemCPU-prev.SystemCPU) * float64(cur.OnlineCPUs)
}
