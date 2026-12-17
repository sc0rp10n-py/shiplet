package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/api"
	"github.com/sc0rp10n-py/shiplet/internal/auth"
	"github.com/sc0rp10n-py/shiplet/internal/ci"
	"github.com/sc0rp10n-py/shiplet/internal/config"
	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/github"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/secrets"
	"github.com/sc0rp10n-py/shiplet/internal/store"
	"github.com/sc0rp10n-py/shiplet/internal/worker"
	"github.com/sc0rp10n-py/shiplet/web"
)

// actionRef is the GitHub Action that generated workflows use. Releases set
// it to a commit, so that nobody can change it under the user later.
var actionRef = "sc0rp10n-py/shiplet/action@main"

// webAddr is inside the container; Docker publishes it on loopback only.
const webAddr = ":7474"

func runWeb(ctx context.Context, cfg config.Config) error {
	log := slog.Default()
	st, err := store.Open(ctx, cfg.Database())
	if err != nil {
		return err
	}
	defer st.Close()
	sealer, err := secrets.LoadSealer(cfg.PublicKey())
	if err != nil {
		return err
	}
	q := queue.New(st.DB())
	wc := worker.NewClient(worker.SocketPath(cfg.Shared()))
	wake := func() {
		go func() {
			ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			wc.Wake(ctx)
		}()
	}
	gh := &github.Setup{Config: cfg, Store: st, Sealer: sealer, HTTP: &http.Client{Timeout: 30 * time.Second}}
	login := auth.New(auth.Options{
		Config: cfg, Store: st, GitHub: gh, Version: version,
		OnInstalled: func(ctx context.Context) {
			if _, err := q.Enqueue(ctx, core.TaskSyncRepos, core.TaskSyncRepos, nil); err != nil {
				log.Error("queue repository sync", "err", err)
			}
			wake()
		},
	})
	a := api.New(api.Options{
		Store: st, Queue: q, Sealer: sealer, Worker: wc, Log: log,
		BaseDomain: cfg.BaseDomain, DashboardHost: cfg.DashboardHost, Version: version, LogDir: cfg.LogDir(),
		InstallURL: func(ctx context.Context) string {
			app, err := github.LoadApp(ctx, st)
			if err != nil {
				return ""
			}
			return gh.InstallURL(app)
		},
		WorkflowFile: func(ctx context.Context, p core.Project, _ []core.Service) (path, content, commitURL, runsURL string, err error) {
			envs, err := st.ListEnvironments(ctx, p.ID)
			if err != nil {
				return "", "", "", "", err
			}
			var branches []string
			for _, e := range envs {
				if e.Enabled {
					branches = append(branches, e.Branch)
				}
			}
			f := ci.NewWorkflow(p, branches, cfg.DashboardURL(), actionRef, runtime.GOARCH)
			return f.Path, f.Content, f.CommitURL, f.RunsURL, nil
		},
		ServerIPs: func(ctx context.Context) ([]string, error) { return serverIPs(ctx, cfg, st) },
	})
	defer a.Close()

	mux := http.NewServeMux()
	login.Routes(mux)
	login.ProtectedRoutes(mux)
	a.Routes(mux, login.Require)
	mux.Handle("/hooks/github", &github.Webhook{Store: st, Queue: q, BadSignature: login.WebhookLimiter(), Wake: wake, Log: log})
	fromCI := limit(auth.NewLimiter(600, 10*time.Minute, true), wc.CI())
	mux.Handle("POST /ci/v1/plan", fromCI)
	mux.Handle("POST /ci/v1/deploy", fromCI)
	mux.Handle("GET /ci/v1/deployments/{id}", fromCI)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := st.DB().PingContext(r.Context()); err != nil {
			http.Error(w, "database", http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, "ok\n")
	})
	mux.Handle("/", api.SPA(web.Dist()))

	srv := &http.Server{
		Addr: webAddr, Handler: api.SecurityHeaders(slowBodies(mux)),
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx }, // ends log streams on shutdown
	}
	go func() {
		<-ctx.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
	}()
	log.Info("web ready", "addr", webAddr, "url", cfg.DashboardURL())
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// limit counts every request, good or bad.
func limit(l *auth.Limiter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if l.Over(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":"too many requests"}`+"\n")
			return
		}
		l.Hit(r)
		next.ServeHTTP(w, r)
	})
}

// slowBodies drops clients that take too long to send a body. A server-wide
// read timeout would also cut live log streams.
func slowBodies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength != 0 {
			rc := http.NewResponseController(w)
			rc.SetReadDeadline(time.Now().Add(30 * time.Second))
			r.Body = &timedBody{r.Body, rc}
		}
		next.ServeHTTP(w, r)
	})
}

type timedBody struct {
	io.ReadCloser
	rc *http.ResponseController
}

func (b *timedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.rc.SetReadDeadline(time.Time{}) // the handler may take its time
	}
	return n, err
}

func serverIPs(ctx context.Context, cfg config.Config, st *store.Store) ([]string, error) {
	if len(cfg.ServerIPs) > 0 {
		return cfg.ServerIPs, nil
	}
	raw, err := st.GetSetting(ctx, "server_ips")
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var ips []string
	err = json.Unmarshal(raw, &ips)
	return ips, err
}

// setupCode prints where to go and what to type there.
func setupCode(ctx context.Context, cfg config.Config) error {
	st, err := store.Open(ctx, cfg.Database())
	if err != nil {
		return err
	}
	defer st.Close()
	code, err := auth.NewSetupCode(ctx, st)
	if errors.Is(err, auth.ErrAlreadySetUp) {
		fmt.Println("Shiplet is running at", cfg.DashboardURL())
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Printf("Open   %s\nCode   %s\n\nThe code works once, for 24 hours.\n", cfg.DashboardURL(), code)
	return nil
}
