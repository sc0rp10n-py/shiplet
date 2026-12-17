package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/worker"
)

// LastCleanupSetting is the setting the cleanup task writes when it finishes:
// RFC 3339 text or unix milliseconds.
const LastCleanupSetting = "last_cleanup"

func (a *API) getServer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st, err := a.o.Worker.Status(ctx)
	online := err == nil
	if err != nil {
		a.log.Info("server: worker status", "err", err)
		st = worker.Status{}
	}
	me, _ := core.PrincipalFrom(ctx)
	services, err := a.visibleServices(ctx, me, st.Services)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	if services == nil {
		services = []worker.ServiceStatus{}
	}
	var last *time.Time
	if b, err := a.o.Store.GetSetting(ctx, LastCleanupSetting); err == nil {
		last = parseTime(string(b))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"workerOnline":    online,
		"caddyRunning":    st.CaddyRunning,
		"memoryTotal":     st.MemoryTotal,
		"memoryUsed":      st.MemoryUsed,
		"diskTotal":       st.DiskTotal,
		"diskUsed":        st.DiskUsed,
		"imagesBytes":     st.ImagesBytes,
		"buildCacheBytes": st.BuildCacheBytes,
		"lastCleanup":     last,
		"services":        services,
	})
}

func parseTime(s string) *time.Time {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return &t
	}
	if ms, err := strconv.ParseInt(s, 10, 64); err == nil && ms > 0 {
		t := time.UnixMilli(ms).UTC()
		return &t
	}
	return nil
}

func (a *API) cleanup(w http.ResponseWriter, r *http.Request) {
	if err := a.enqueue(r.Context(), core.TaskCleanup, lockCleanup, nil); err != nil {
		a.serverError(w, r, err)
		return
	}
	noContent(w, http.StatusAccepted)
}
