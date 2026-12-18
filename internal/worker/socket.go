// Package worker is the process that owns the Docker socket. It drains the
// task queue and answers a few questions over a unix socket.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// SocketPath is where the worker listens, below the shared folder.
func SocketPath(shared string) string { return filepath.Join(shared, "run", "worker.sock") }

// Status is what the dashboard shows about the server.
type Status struct {
	CaddyRunning    bool            `json:"caddyRunning"`
	MemoryTotal     int64           `json:"memoryTotal"`
	MemoryUsed      int64           `json:"memoryUsed"`
	DiskTotal       int64           `json:"diskTotal"`
	DiskUsed        int64           `json:"diskUsed"`
	ImagesBytes     int64           `json:"imagesBytes"`
	BuildCacheBytes int64           `json:"buildCacheBytes"`
	Services        []ServiceStatus `json:"services"`
}

// ServiceStatus is one running container.
type ServiceStatus struct {
	Project    string  `json:"project"`
	Env        string  `json:"env"`
	Service    string  `json:"service"`
	State      string  `json:"state"`
	Memory     int64   `json:"memory"`
	CPUPercent float64 `json:"cpuPercent"`
}

// Client is the web process's view of the worker.
type Client struct{ http *http.Client }

// NewClient talks to the worker over its socket.
func NewClient(socket string) *Client {
	return &Client{&http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", socket)
		},
	}}}
}

// Wake makes the worker look at the queue now. Failing is harmless: it also
// polls.
func (c *Client) Wake(ctx context.Context) {
	if resp, err := c.do(ctx, http.MethodPost, "/wake"); err == nil {
		resp.Body.Close()
	}
}

// Cancel stops a running deployment. It reports false when it is too late.
func (c *Client) Cancel(ctx context.Context, deploymentID int64) (bool, error) {
	resp, err := c.do(ctx, http.MethodPost, "/deployments/"+strconv.FormatInt(deploymentID, 10)+"/cancel")
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusNoContent, nil
}

// Status reads current server numbers.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var s Status
	resp, err := c.do(ctx, http.MethodGet, "/status")
	if err != nil {
		return s, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return s, errors.New("worker: " + resp.Status)
	}
	return s, json.NewDecoder(resp.Body).Decode(&s)
}

// OpenValue decrypts one stored environment value.
func (c *Client) OpenValue(ctx context.Context, varID int64) (string, error) {
	resp, err := c.do(ctx, http.MethodGet, "/vars/"+strconv.FormatInt(varID, 10)+"/value")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", errors.New("worker: " + strings.TrimSpace(string(msg)))
	}
	var out struct {
		Value string `json:"value"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	return out.Value, nil
}

// Logs follows the live container of a service until ctx ends.
func (c *Client) Logs(ctx context.Context, environmentID, serviceID int64) (io.ReadCloser, error) {
	resp, err := c.do(ctx, http.MethodGet, "/envs/"+strconv.FormatInt(environmentID, 10)+"/services/"+strconv.FormatInt(serviceID, 10)+"/logs")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, errors.New("worker: " + resp.Status)
	}
	return resp.Body, nil
}

// CI passes a GitHub Actions request on to the worker, which checks the
// caller's identity itself. Only the headers it needs go through.
func (c *Client) CI() http.Handler {
	return &httputil.ReverseProxy{
		Transport: c.http.Transport,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme, p.Out.URL.Host = "http", "worker"
			p.Out.Header = http.Header{}
			for _, h := range []string{"Authorization", "Content-Type"} {
				if v := p.In.Header.Get(h); v != "" {
					p.Out.Header.Set(h, v)
				}
			}
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			io.WriteString(w, `{"error":"the Shiplet worker is not running"}`+"\n")
		},
	}
}

func (c *Client) do(ctx context.Context, method, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://worker"+path, nil)
	if err != nil {
		return nil, err
	}
	return c.http.Do(req)
}

// listen creates the socket, reachable for the owner and the folder's group.
func listen(path string) (net.Listener, error) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o660); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}
