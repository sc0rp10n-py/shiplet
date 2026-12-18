package rollout

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// waitHealthy returns once every service answers (web) or has stayed up for a
// moment (the rest). On failure it adds the container's last lines to the log.
func (r *run) waitHealthy(ctx context.Context, list []core.RenderedService) error {
	ctx, cancel := context.WithTimeout(ctx, orDefault(r.HealthTimeout, 2*time.Minute))
	defer cancel()
	for _, s := range list {
		var err error
		if s.HostPort != 0 {
			err = r.waitHTTP(ctx, s)
		} else {
			err = r.waitSettled(ctx, s)
		}
		if err != nil {
			r.tail(context.WithoutCancel(ctx), s)
			return err
		}
		r.say("%s is ready", s.Compose)
	}
	return nil
}

func (r *run) waitHTTP(ctx context.Context, s core.RenderedService) error {
	svc := r.byName[s.Name]
	path := svc.HealthPath
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	client := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	last, lastBody := "no answer", ""
	for {
		if ctx.Err() != nil {
			if lastBody != "" {
				// Apps often say why in the body, while their own log stays quiet.
				r.say("The last answer of %s%s was: %s", s.Name, path, lastBody)
			}
			return fmt.Errorf("%s did not become healthy on port %d%s in time (%s)", s.Name, svc.Port, path, last)
		}
		if err := r.crashed(ctx, s); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(s.HostPort)+path, nil)
		if err != nil {
			return err
		}
		if host := r.publicHost(ctx, svc.ID); host != "" {
			req.Host = host // some frameworks reject unknown hosts
		}
		req.Header.Set("User-Agent", "shiplet-health")
		if resp, err := client.Do(req); err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			if healthy(path, resp.StatusCode) {
				return nil
			}
			last, lastBody = "status "+strconv.Itoa(resp.StatusCode), answerSummary(body)
		}
		sleep(ctx, 500*time.Millisecond)
	}
}

// healthy accepts any answer but a server error on the default path, because
// an API often has nothing at "/". A path chosen by the user must succeed.
func healthy(path string, status int) bool {
	if path == "/" {
		return status < 500
	}
	return status < 400
}

func (r *run) waitSettled(ctx context.Context, s core.RenderedService) error {
	for end := time.Now().Add(orDefault(r.SettleTime, 8*time.Second)); time.Now().Before(end); sleep(ctx, time.Second) {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err := r.crashed(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

// crashed reports a container that exited or keeps restarting.
func (r *run) crashed(ctx context.Context, s core.RenderedService) error {
	list, err := r.stack.containers(ctx)
	if err != nil {
		return nil // Docker hiccup or timeout; the caller's deadline decides
	}
	for _, c := range list {
		if c.service != s.Compose {
			continue
		}
		out, err := r.Docker.Output(ctx, "inspect", "--format", "{{.State.Status}} {{.RestartCount}} {{.State.ExitCode}} {{.State.OOMKilled}}", c.id)
		if err != nil {
			return nil
		}
		f := strings.Fields(out)
		if len(f) != 4 {
			return nil
		}
		restarts, _ := strconv.Atoi(f[1])
		switch {
		case f[3] == "true":
			return fmt.Errorf("%s ran out of memory", s.Name)
		case f[0] == "exited" || f[0] == "dead" || f[0] == "restarting":
			return fmt.Errorf("%s stopped right after starting (exit code %s)", s.Name, f[2])
		case restarts > 0:
			// Running again already, so Docker no longer knows the exit code.
			return fmt.Errorf("%s stopped right after starting", s.Name)
		}
		return nil
	}
	return fmt.Errorf("%s has no container", s.Name)
}

// portsFree gives a clear answer when some other program holds a slot port.
func portsFree(list []core.RenderedService) error {
	for _, s := range list {
		l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(s.HostPort))
		if err != nil {
			return fmt.Errorf("port %d for %s is used by another program on this server", s.HostPort, s.Name)
		}
		l.Close()
	}
	return nil
}

func (r *run) tail(ctx context.Context, s core.RenderedService) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	list, err := r.stack.containers(ctx)
	if err != nil {
		return
	}
	for _, c := range list {
		if c.service == s.Compose {
			r.say("\nLast output of %s:", s.Name)
			_ = r.Docker.Stream(ctx, r.log, "logs", "--tail", "60", c.id)
		}
	}
}

// answerSummary makes the start of a response body fit on one log line.
func answerSummary(b []byte) string {
	s := strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' || r == 0x7f {
			return -1
		}
		return r
	}, strings.ToValidUTF8(string(b), ""))
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = strings.ToValidUTF8(s[:300], "") + "..."
	}
	return s
}
