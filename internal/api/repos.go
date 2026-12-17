package api

import (
	"errors"
	"net/http"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

type repoView struct {
	ID            int64    `json:"id"`
	FullName      string   `json:"fullName"`
	Private       bool     `json:"private"`
	Archived      bool     `json:"archived"`
	DefaultBranch string   `json:"defaultBranch"`
	PushedAt      any      `json:"pushedAt"`
	Projects      []string `json:"projects"`
}

func (a *API) listRepos(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	repos, err := a.o.Store.ListRepos(ctx)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	projects, err := a.o.Store.ListProjects(ctx)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	// A scoped developer must not learn the names of projects they cannot use.
	me, _ := core.PrincipalFrom(ctx)
	slugs := map[int64][]string{}
	for _, p := range projects {
		if !me.CanProject(p.ID) {
			continue
		}
		slugs[p.RepoID] = append(slugs[p.RepoID], p.Slug)
	}
	out := make([]repoView, 0, len(repos))
	for _, rp := range repos {
		out = append(out, repoView{ID: rp.ID, FullName: rp.FullName, Private: rp.Private, Archived: rp.Archived,
			DefaultBranch: rp.DefaultBranch, PushedAt: rp.PushedAt, Projects: nonNil(slugs[rp.ID])})
	}
	syncing, err := a.o.Queue.Pending(ctx, core.TaskSyncRepos, struct{}{})
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	install := ""
	if a.o.InstallURL != nil {
		install = a.o.InstallURL(ctx)
	}
	writeJSON(w, http.StatusOK, map[string]any{"repos": out, "syncing": syncing, "installUrl": install})
}

func (a *API) syncRepos(w http.ResponseWriter, r *http.Request) {
	if err := a.enqueue(r.Context(), core.TaskSyncRepos, core.TaskSyncRepos, nil); err != nil {
		a.serverError(w, r, err)
		return
	}
	noContent(w, http.StatusAccepted)
}

// scanTarget loads the repo and branch of a scan request.
func (a *API) scanTarget(w http.ResponseWriter, r *http.Request, branch string) (core.Repo, string, bool) {
	id, ok := pathID(r, "repoId")
	if !ok {
		notFound(w)
		return core.Repo{}, "", false
	}
	repo, err := a.o.Store.GetRepo(r.Context(), id)
	if err != nil {
		a.storeError(w, r, err)
		return repo, "", false
	}
	if branch == "" {
		branch = repo.DefaultBranch
	} else if err := validBranch(branch); err != nil {
		writeFields(w, http.StatusUnprocessableEntity, "invalid input", fieldErrors{"branch": err.Error()})
		return repo, "", false
	}
	return repo, branch, true
}

func (a *API) startScan(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var in struct {
		Branch string `json:"branch"`
	}
	if !decode(w, r, &in, true) {
		return
	}
	repo, branch, ok := a.scanTarget(w, r, in.Branch)
	if !ok {
		return
	}
	// Mark it pending first, so a poll right after this call does not return
	// the result of an older scan.
	if err := a.o.Store.SetScan(ctx, repo.ID, branch, store.ScanPending, nil, ""); err != nil {
		a.serverError(w, r, err)
		return
	}
	err := a.enqueue(ctx, core.TaskScan, scanLock(repo.ID), core.TaskScanPayload{RepoID: repo.ID, Branch: branch})
	if err != nil {
		_ = a.o.Store.SetScan(ctx, repo.ID, branch, store.ScanFailed, nil, "could not queue the scan")
		a.serverError(w, r, err)
		return
	}
	noContent(w, http.StatusAccepted)
}

type proposalView struct {
	Service serviceInput `json:"service"`
	Notes   []string     `json:"notes"`
}

type composeScanView struct {
	Path     string         `json:"path"`
	Services []proposalView `json:"services"`
	Problems []string       `json:"problems"`
}

type scanResultView struct {
	CommitSHA    string            `json:"commitSha"`
	Services     []proposalView    `json:"services"`
	ComposeFiles []composeScanView `json:"composeFiles"`
	Config       *core.ConfigInfo  `json:"config,omitempty"`
	EnvFiles     []envFileView     `json:"envFiles"`
}

// envFileView is a .env file of the repo. Its values are sealed: the browser
// can hand them back to create the project but cannot read them.
type envFileView struct {
	Path     string            `json:"path"`
	Dir      string            `json:"dir"`
	Name     string            `json:"name"`
	Kind     string            `json:"kind"`
	Vars     []core.EnvFileVar `json:"vars"`
	Problems []string          `json:"problems"`
}

func proposals(in []core.Proposal) []proposalView {
	out := make([]proposalView, 0, len(in))
	for _, p := range in {
		out = append(out, proposalView{Service: inputFromService(p.Service), Notes: nonNil(p.Notes)})
	}
	return out
}

func (a *API) getScan(w http.ResponseWriter, r *http.Request) {
	repo, branch, ok := a.scanTarget(w, r, r.URL.Query().Get("branch"))
	if !ok {
		return
	}
	sc, err := a.o.Store.GetScan(r.Context(), repo.ID, branch)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "this branch has not been scanned yet")
		return
	}
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	out := struct {
		Status string          `json:"status"`
		Error  string          `json:"error,omitempty"`
		Result *scanResultView `json:"result,omitempty"`
	}{Status: sc.Status, Error: sc.Error}
	if sc.Result != nil {
		res := &scanResultView{CommitSHA: sc.Result.CommitSHA, Services: proposals(sc.Result.Services), Config: sc.Result.Config,
			ComposeFiles: make([]composeScanView, 0, len(sc.Result.ComposeFiles)), EnvFiles: make([]envFileView, 0, len(sc.Result.EnvFiles))}
		for _, f := range sc.Result.EnvFiles {
			res.EnvFiles = append(res.EnvFiles, envFileView{Path: f.Path, Dir: f.Dir, Name: f.Name, Kind: f.Kind, Vars: nonNil(f.Vars), Problems: nonNil(f.Problems)})
		}
		for _, cf := range sc.Result.ComposeFiles {
			res.ComposeFiles = append(res.ComposeFiles, composeScanView{Path: cf.Path, Services: proposals(cf.Services), Problems: nonNil(cf.Problems)})
		}
		out.Result = res
	}
	writeJSON(w, http.StatusOK, out)
}
