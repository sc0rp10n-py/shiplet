package ci

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// Workflow is the file that turns on Actions builds, and where to add it.
type Workflow struct {
	Path      string
	Content   string
	CommitURL string // GitHub's "new file" page, filled in
	RunsURL   string
}

// NewWorkflow writes the workflow for a project. branches are those of its
// enabled environments. arch is the server's GOARCH.
func NewWorkflow(p core.Project, branches []string, dashboardURL, actionRef, arch string) Workflow {
	branches = slices.Clone(branches)
	slices.Sort(branches)
	branches = slices.Compact(branches)
	runner := "ubuntu-latest"
	if arch == "arm64" {
		runner = "ubuntu-24.04-arm"
	}
	// JSON strings are valid YAML, and branch names may contain anything.
	quoted := make([]string, len(branches))
	for i, b := range branches {
		j, _ := json.Marshal(b)
		quoted[i] = string(j)
	}
	content := fmt.Sprintf(`name: Deploy with Shiplet
on:
  push:
    branches: [%s]
  workflow_dispatch:
permissions:
  contents: read
  packages: write # push images to ghcr.io
  id-token: write # prove to Shiplet which repository this is
concurrency:
  group: shiplet-${{ github.ref }}
jobs:
  deploy:
    runs-on: %s
    steps:
      - uses: actions/checkout@v7
      - uses: %s
        with:
          url: %s
`, strings.Join(quoted, ", "), runner, actionRef, dashboardURL)

	repo := "https://github.com/" + p.RepoFullName
	branch := url.URL{Path: p.DefaultBranch}
	q := url.Values{"filename": {WorkflowPath}, "value": {content}}
	return Workflow{
		Path: WorkflowPath, Content: content,
		CommitURL: repo + "/new/" + branch.EscapedPath() + "?" + q.Encode(),
		RunsURL:   repo + "/actions/workflows/shiplet.yml",
	}
}
