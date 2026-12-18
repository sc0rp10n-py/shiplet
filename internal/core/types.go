// Package core holds the domain types and contracts shared by every other
// package. It must not import any other internal package.
package core

import "time"

// EnvName is one of the two environments a project can have.
type EnvName string

const (
	EnvProd EnvName = "prod"
	EnvDev  EnvName = "dev"
)

// BuildMode says where images are built.
type BuildMode string

const (
	BuildServer  BuildMode = "server"
	BuildActions BuildMode = "actions"
)

// ServiceType decides whether a service is public and how it is replaced.
type ServiceType string

const (
	ServiceWeb    ServiceType = "web"    // public, has a port
	ServiceWorker ServiceType = "worker" // always running, no port
	ServiceJob    ServiceType = "job"    // runs on a schedule or on demand
	ServiceData   ServiceType = "data"   // stateful, e.g. a database
)

// Framework names a Dockerfile template. FrameworkDocker means the repo brings
// its own Dockerfile; FrameworkImage means a prebuilt image from Compose.
type Framework string

const (
	FrameworkNext    Framework = "nextjs"
	FrameworkReact   Framework = "react"
	FrameworkFlask   Framework = "flask"
	FrameworkFastAPI Framework = "fastapi"
	FrameworkFastify Framework = "fastify"
	FrameworkNode    Framework = "node"
	FrameworkPython  Framework = "python"
	FrameworkDocker  Framework = "dockerfile"
	FrameworkImage   Framework = "image"
)

// Project is one imported repository.
type Project struct {
	ID            int64     `json:"id"`
	Slug          string    `json:"slug"` // ^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$, no "--"
	RepoID        int64     `json:"repoId"`
	RepoFullName  string    `json:"repoFullName"`
	DefaultBranch string    `json:"defaultBranch"`
	BuildMode     BuildMode `json:"buildMode"`
	// ComposeFile is the repo-relative Compose file, or "" when Shiplet
	// generates one.
	ComposeFile string    `json:"composeFile"`
	CreatedAt   time.Time `json:"createdAt"`
}

// Environment is a deployable copy of a project.
type Environment struct {
	ID        int64   `json:"id"`
	ProjectID int64   `json:"projectId"`
	Name      EnvName `json:"name"`
	Branch    string  `json:"branch"`
	Enabled   bool    `json:"enabled"`
	// Optional HTTP basic auth in front of every route.
	AuthUser string `json:"authUser"`
	AuthHash string `json:"-"` // bcrypt
	// LiveDeploymentID is 0 until the first successful deploy.
	LiveDeploymentID int64 `json:"liveDeploymentId"`
	// EnvSyncSHA is the last commit whose .env files were compared with the
	// stored values. Empty until the first deploy that does it.
	EnvSyncSHA string `json:"-"`
}

// Service is one container definition inside a project.
type Service struct {
	ID        int64       `json:"id"`
	ProjectID int64       `json:"projectId"`
	Name      string      `json:"name"` // ^[a-z0-9]([a-z0-9-]{0,28}[a-z0-9])?$
	Type      ServiceType `json:"type"`
	Framework Framework   `json:"framework"`
	// Repo-relative, slash separated, "." for the repo root.
	Root       string `json:"root"`       // folder holding the service
	Context    string `json:"context"`    // docker build context
	Dockerfile string `json:"dockerfile"` // only for FrameworkDocker
	// Empty means the template default.
	BuildCommand   string `json:"buildCommand"`
	StartCommand   string `json:"startCommand"`
	ReleaseCommand string `json:"releaseCommand"` // runs once before rollout
	Port           int    `json:"port"`           // container port, web only
	HealthPath     string `json:"healthPath"`     // default "/"
	Schedule       string `json:"schedule"`       // 5-field cron, job only
	// WatchPaths are repo-relative prefixes. A change under any of them
	// rebuilds the service. Empty means Root.
	WatchPaths []string  `json:"watchPaths"`
	MemoryMB   int       `json:"memoryMb"` // 0 = default
	CPUs       float64   `json:"cpus"`     // 0 = default
	UpdatedAt  time.Time `json:"-"`        // set by the store
}

// Route maps a public host and path to a web service.
type Route struct {
	ID            int64  `json:"id"`
	EnvironmentID int64  `json:"environmentId"`
	ServiceID     int64  `json:"serviceId"`
	Host          string `json:"host"`
	Path          string `json:"path"` // "" for the whole host, or "/api/*"
	Custom        bool   `json:"custom"`
}

// Color is a blue/green slot. In-place services always use Blue.
type Color string

const (
	Blue  Color = "blue"
	Green Color = "green"
)

// Other returns the opposite slot.
func (c Color) Other() Color {
	if c == Blue {
		return Green
	}
	return Blue
}

// Slots holds the fixed loopback ports of a web service in one environment.
type Slots struct {
	EnvironmentID int64
	ServiceID     int64
	BluePort      int
	GreenPort     int
	Active        Color // "" until the first successful deploy
}

// Port returns the host port of a slot.
func (s Slots) Port(c Color) int {
	if c == Green {
		return s.GreenPort
	}
	return s.BluePort
}

// EnvVar is an encrypted value. ServiceID 0 means shared by the project.
type EnvVar struct {
	ID         int64     `json:"id"`
	ProjectID  int64     `json:"projectId"`
	Env        EnvName   `json:"env"`
	ServiceID  int64     `json:"serviceId"`
	Key        string    `json:"key"` // ^[A-Za-z_][A-Za-z0-9_]*$
	Ciphertext []byte    `json:"-"`
	BuildTime  bool      `json:"buildTime"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// DeployStatus is the state of a deployment.
type DeployStatus string

const (
	DeployQueued     DeployStatus = "queued"
	DeployFetching   DeployStatus = "fetching"
	DeployBuilding   DeployStatus = "building"
	DeployReleasing  DeployStatus = "releasing"
	DeployRollingOut DeployStatus = "rolling_out"
	DeployLive       DeployStatus = "live"       // succeeded and serving
	DeployReplaced   DeployStatus = "replaced"   // succeeded, newer one is live
	DeployFailed     DeployStatus = "failed"     // previous version still serves
	DeploySuperseded DeployStatus = "superseded" // skipped for a newer commit
	DeployCanceled   DeployStatus = "canceled"
)

// Done reports whether the status is final for the pipeline.
func (s DeployStatus) Done() bool {
	switch s {
	case DeployLive, DeployReplaced, DeployFailed, DeploySuperseded, DeployCanceled:
		return true
	}
	return false
}

// Trigger says what started a deployment.
type Trigger string

const (
	TriggerPush     Trigger = "push"
	TriggerManual   Trigger = "manual"
	TriggerConfig   Trigger = "config" // env values or settings changed
	TriggerRollback Trigger = "rollback"
	TriggerActions  Trigger = "actions"
)

// Deployment is one attempt to put a commit live in an environment.
type Deployment struct {
	ID            int64   `json:"id"`
	EnvironmentID int64   `json:"environmentId"`
	CommitSHA     string  `json:"commitSha"`
	CommitMessage string  `json:"commitMessage"`
	CommitAuthor  string  `json:"commitAuthor"`
	Trigger       Trigger `json:"trigger"`
	// TriggeredBy is the username that started a dashboard deploy, or "".
	TriggeredBy string       `json:"triggeredBy"`
	Status      DeployStatus `json:"status"`
	Error       string       `json:"error"`
	// RollbackOf is the deployment whose images are reused, or 0.
	RollbackOf int64      `json:"rollbackOf"`
	CreatedAt  time.Time  `json:"createdAt"`
	StartedAt  *time.Time `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt"`
	// ComposeSealed is the rendered Compose file, encrypted for the worker.
	ComposeSealed []byte `json:"-"`
	// ComposeMasked is the same file with values hidden, for the dashboard.
	ComposeMasked string `json:"-"`
}

// DeploymentImage records which image a service ran in a deployment.
type DeploymentImage struct {
	DeploymentID int64  `json:"deploymentId"`
	ServiceID    int64  `json:"serviceId"`
	Image        string `json:"image"`
	Reused       bool   `json:"reused"` // carried over from an earlier deployment
}

// Repo is a GitHub repository the app can read.
type Repo struct {
	ID             int64     `json:"id"`
	InstallationID int64     `json:"installationId"`
	FullName       string    `json:"fullName"`
	Private        bool      `json:"private"`
	Archived       bool      `json:"archived"`
	DefaultBranch  string    `json:"defaultBranch"`
	PushedAt       time.Time `json:"pushedAt"`
}

// JobRun is one execution of a ServiceJob.
type JobRun struct {
	ID            int64      `json:"id"`
	EnvironmentID int64      `json:"environmentId"`
	ServiceID     int64      `json:"serviceId"`
	Trigger       Trigger    `json:"trigger"` // "manual" or "schedule"
	ExitCode      *int       `json:"exitCode"`
	StartedAt     time.Time  `json:"startedAt"`
	FinishedAt    *time.Time `json:"finishedAt"`
}

const TriggerSchedule Trigger = "schedule"
