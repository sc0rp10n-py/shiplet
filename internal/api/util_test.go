package api

import (
	"context"
	"github.com/sc0rp10n-py/shiplet/internal/rollout"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"strconv"
	"testing"
)

func nopLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func mkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func strconvFormat(n int64) string { return strconv.FormatInt(n, 10) }

func mustAddr(s string) netip.Addr { return netip.MustParseAddr(s) }

type context_ = context.Context

func bg() context.Context { return context.Background() }

func logPathJob(e *env, id int64) string { return rollout.JobLogPath(e.logDir, id) }
