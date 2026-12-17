package api

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// A failing database must produce a generic answer, and the cause in the log.
func TestServerErrorsAreGeneric(t *testing.T) {
	var logs bytes.Buffer
	e := newEnv(t, func(o *Options) { o.Log = slog.New(slog.NewTextHandler(&logs, nil)) })
	e.project("boom", false, webSvc("web"))
	e.store.Close()
	for _, c := range [][2]string{{"GET", "/api/projects"}, {"GET", "/api/projects/boom/envs/prod/vars"}, {"GET", "/api/repos"}, {"POST", "/api/repos/sync"}} {
		code, body := e.call(c[0], c[1], nil)
		if code != http.StatusInternalServerError && code != http.StatusNotFound {
			t.Errorf("%v: status %d", c, code)
		}
		if strings.Contains(string(body), "sql") || strings.Contains(string(body), "database") || strings.Contains(string(body), "closed") {
			t.Errorf("%v: detail leaked: %s", c, body)
		}
	}
	if code, body := e.call("GET", "/api/projects", nil); code != 500 || !strings.Contains(string(body), "something went wrong") {
		t.Errorf("%d %s", code, body)
	}
	if !strings.Contains(logs.String(), "api request failed") || !strings.Contains(logs.String(), "closed") {
		t.Errorf("cause not logged: %s", logs.String())
	}
}

// Reads, writes, deploys and open streams at the same time, for the race detector.
func TestConcurrentMixedLoad(t *testing.T) {
	e := newEnv(t)
	v := e.project("mix", false, webSvc("web"), apiSvc("api"))
	var d deploymentView
	e.ok(201, "POST", depPath("mix", "prod"), nil, &d)
	for range 5 {
		e.stream("/api/events", nil)
		e.stream("/api/deployments/"+itoa(d.ID)+"/log", nil)
	}
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch i % 6 {
			case 0:
				e.call("GET", "/api/projects", nil)
			case 1:
				e.call("POST", depPath("mix", "prod"), nil)
			case 2:
				e.call("PUT", envPath("mix", "prod", "/vars"), map[string]any{"vars": []map[string]any{{"key": "K" + itoa(int64(i)), "value": "v"}}})
			case 3:
				e.call("POST", envPath("mix", "dev", "/routes"), map[string]any{"serviceId": serviceID(v, "web"), "host": "h" + itoa(int64(i)) + ".example.com"})
			case 4:
				e.call("GET", "/api/server", nil)
			default:
				e.call("PATCH", envPath("mix", "dev", ""), map[string]any{"branch": "b" + itoa(int64(i))})
			}
		}()
	}
	wg.Wait()
	// Finish the deployment so the log streams end by themselves.
	e.store.SetDeploymentStatus(context.Background(), d.ID, "failed", "x")
	time.Sleep(50 * time.Millisecond)
}
