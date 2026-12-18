package core

import (
	"context"
	"io"
)

// ---------------------------------------------------------------- scan

// ScanResult is what a repo looks like before import.
type ScanResult struct {
	CommitSHA string     `json:"commitSha"`
	Services  []Proposal `json:"services"`
	// ComposeFiles are repo-relative paths, most likely production file first.
	ComposeFiles []string `json:"composeFiles"`
	// Config is set when the repo has a shiplet.json.
	Config *ConfigInfo `json:"config,omitempty"`
}

// ConfigFileName is the file in the repo root that tells Shiplet how to run
// the project.
const ConfigFileName = "shiplet.json"

// ConfigInfo says that a repo brought its own settings.
type ConfigInfo struct {
	Path string `json:"path"`
	// Compose is the Compose file the config picks, or "" when it lists
	// services itself.
	Compose string `json:"compose"`
}

// ScanReport is what the dashboard gets: the folders, plus what each Compose
// file would import.
type ScanReport struct {
	CommitSHA    string        `json:"commitSha"`
	Services     []Proposal    `json:"services"`
	ComposeFiles []ComposeScan `json:"composeFiles"`
	Config       *ConfigInfo   `json:"config,omitempty"`
	// EnvFiles are the .env files committed to the repo, with their values
	// sealed. Empty when the scan could not seal.
	EnvFiles []EnvFile `json:"envFiles,omitempty"`
}

// Kinds of .env file, by the environment its name stands for.
const (
	EnvFileProd    = "prod"    // .env, .env.local, .env.production, .env.prod
	EnvFileDev     = "dev"     // .env.development, .env.dev
	EnvFileTest    = "test"    // .env.test: Shiplet has no test environment
	EnvFileExample = "example" // .env.example and friends: keys only
)

// EnvFile is one .env file found in the repo.
type EnvFile struct {
	Path string       `json:"path"` // repo-relative
	Dir  string       `json:"dir"`  // folder of the file, "." for the repo root
	Name string       `json:"name"` // file name
	Kind string       `json:"kind"` // one of the EnvFile constants
	Vars []EnvFileVar `json:"vars"`
	// Problems are lines that could not be read. They never hold a value.
	Problems []string `json:"problems,omitempty"`
}

// EnvFileVar is one key of a .env file. Sealed is the base64 of the value
// encrypted for this server, so the value is never stored or shown in clear.
// It is empty for example files, whose values are placeholders.
type EnvFileVar struct {
	Key    string `json:"key"`
	Sealed string `json:"sealed,omitempty"`
	// Empty is true when the file gives the key no value (KEY= or only blanks).
	// Never set for example files.
	Empty bool `json:"empty,omitempty"`
}

// ComposeScan is one Compose file of the repo.
type ComposeScan struct {
	Path     string     `json:"path"`
	Services []Proposal `json:"services"`
	// Problems lists blocked options, or why the file cannot be read.
	Problems []string `json:"problems"`
}

// Proposal is a suggested service. The user can change every field.
type Proposal struct {
	Service Service `json:"service"`
	// Notes are short hints, e.g. "Listens on 127.0.0.1; use 0.0.0.0".
	Notes []string `json:"notes"`
}

// Toolchain is everything a Dockerfile template needs. It is detected again
// on every deploy, because lockfiles and versions change between commits.
type Toolchain struct {
	Framework Framework
	Root      string // relative to Context, "." when equal
	// Node
	PackageManager string // npm | pnpm | yarn | bun
	HasLockfile    bool
	Workspace      bool   // lockfile lives in Context, not Root
	NodeVersion    string // major, e.g. "24"
	Standalone     bool   // Next.js output: "standalone"
	OutputDir      string // React build output, e.g. "dist"
	KeepDevDeps    bool   // do not prune dev dependencies; the release command may need them (tsx, drizzle-kit)
	Generate       string // code generation that needs the source, e.g. "prisma generate"; runs before the build
	// Python
	PythonVersion string // e.g. "3.13"
	PythonManager string // pip | uv | poetry | none
	// Commands, never empty where the framework needs them. Run by `sh -c`
	// in Root.
	InstallCommand string
	BuildCommand   string
	StartCommand   string
	Port           int
}

// ---------------------------------------------------------------- build

// Names used by both the Dockerfile templates and the builder.
const (
	// BuildSecretID is a BuildKit secret: a POSIX shell file with one
	// KEY='value' line per build-time value. Templates source it.
	BuildSecretID = "shiplet_env"
	// BuildHashArg changes whenever a build-time value changes. BuildKit does
	// not invalidate its cache for secrets, so templates must declare this
	// ARG before the build step.
	BuildHashArg = "SHIPLET_BUILD_HASH"
)

// BuildRequest describes one image build.
type BuildRequest struct {
	ContextDir string // absolute
	// DockerfilePath is absolute. Exactly one of these two is set.
	DockerfilePath string
	DockerfileBody []byte
	Tag            string
	// Secrets are build-time values for templates (BuildSecretID).
	Secrets map[string]string
	// Target is the stage to build, or "" for the last one.
	Target string
	// Args are plain build args, for repos with their own Dockerfile. They
	// stay visible in the image history.
	Args   map[string]string
	Labels map[string]string
}

// Builder builds and manages images.
type Builder interface {
	// Build streams plain progress output to log. Values in Secrets and Args
	// must be masked there.
	Build(ctx context.Context, req BuildRequest, log io.Writer) error
	ImageExists(ctx context.Context, ref string) (bool, error)
	RemoveImage(ctx context.Context, ref string) error
	// PruneCache trims the build cache to at most maxBytes.
	PruneCache(ctx context.Context, maxBytes int64) error
}

// ---------------------------------------------------------------- compose

// Policy lists what a project may do beyond the safe defaults. It is read
// from policy.yml on the server and never from the database.
type Policy struct {
	Privileged     bool     `yaml:"privileged"`
	HostNetwork    bool     `yaml:"host_network"`
	HostNamespaces bool     `yaml:"host_namespaces"` // pid, ipc, userns, uts, cgroup
	DockerSocket   bool     `yaml:"docker_socket"`
	Capabilities   []string `yaml:"capabilities"`
	Devices        []string `yaml:"devices"`
	HostPaths      []string `yaml:"host_paths"` // absolute, allowed bind sources
	External       bool     `yaml:"external"`   // external volumes and networks
}

// Violation is one blocked Compose option.
type Violation struct {
	Service string `json:"service"`
	Option  string `json:"option"` // e.g. "privileged", "volumes[0]"
	Reason  string `json:"reason"`
}

// Strategy says how a service is replaced.
type Strategy string

const (
	StrategySwap     Strategy = "swap"     // blue/green
	StrategyRecreate Strategy = "recreate" // old stops, then new starts
	StrategyJob      Strategy = "job"      // not started by a deploy
)

// RenderInput is everything needed to produce the final Compose file.
type RenderInput struct {
	Project     Project
	Environment Environment
	Services    []Service
	CheckoutDir string // absolute, the fetched commit
	// BindsDir receives content-addressed copies of repo files that services
	// mount; DataDir receives folders that services mount but the repo does
	// not contain. Both are absolute and stable across deploys.
	BindsDir string
	DataDir  string
	Images   map[string]string // service name -> image, for built services
	Slots    map[string]Slots  // service name -> ports, for web services
	Target   map[string]Color  // service name -> slot this deploy starts
	// Env holds final runtime values. Shared is not given to data services.
	Shared map[string]string
	PerSvc map[string]map[string]string
	Policy Policy
	Limits Limits
}

// Limits are the defaults for services that set none.
type Limits struct {
	MemoryMB int
	CPUs     float64
	PIDs     int64
}

// RenderedService tells the rollout how to handle one service.
type RenderedService struct {
	Name     string // service name in Shiplet
	Compose  string // name in the rendered file, e.g. "api-green"
	Type     ServiceType
	Strategy Strategy
	HostPort int // 0 when not public
	// Build holds the Compose build section of services built from the repo's
	// own Dockerfile. Nil in generated mode.
	Build *ComposeBuild
}

// ComposeBuild is what a Compose file says about building a service. Paths
// are absolute and verified to be inside the checkout.
type ComposeBuild struct {
	Context    string
	Dockerfile string
	Target     string
	Args       map[string]string
}

// BindCopy is a repo file or folder to copy before starting.
type BindCopy struct {
	Src string // absolute, inside CheckoutDir
	Dst string // absolute, inside BindsDir
}

// RenderOutput is the final Compose file and how to run it.
type RenderOutput struct {
	ProjectName string // shiplet-<project>-<env>
	YAML        []byte // contains secrets
	MaskedYAML  []byte // safe to show: values from Shared and PerSvc hidden
	Services    []RenderedService
	Binds       []BindCopy
	DataDirs    []string // to create before starting
	Warnings    []string
}

// ---------------------------------------------------------------- caddy

// Site is everything public about one environment.
type Site struct {
	Name  string // without the "shiplet-" prefix, e.g. "myapp-prod"
	Hosts []SiteHost
}

// SiteHost is one host with its routes.
type SiteHost struct {
	Host     string
	Routes   []SiteRoute
	AuthUser string // optional basic auth
	AuthHash string // bcrypt
}

// SiteRoute sends a path to a loopback port.
type SiteRoute struct {
	Path string // "" or "/api/*"
	Port int
}

// Proxy publishes sites.
type Proxy interface {
	// Apply makes the site live, or returns an error and leaves the old one
	// serving. It must fail when Caddy is not running.
	Apply(ctx context.Context, site Site) error
	Remove(ctx context.Context, name string) error
	Running(ctx context.Context) (bool, error)
}

// ---------------------------------------------------------------- secrets

// Sealer can only encrypt. The web process has this.
type Sealer interface {
	Seal(plaintext []byte) ([]byte, error)
}

// Opener can decrypt. Only the worker has this.
type Opener interface {
	Sealer
	Open(ciphertext []byte) ([]byte, error)
}

// ---------------------------------------------------------------- queue

// Task kinds. Payloads are the structs below, stored as JSON.
const (
	TaskDeploy    = "deploy"     // TaskDeployPayload
	TaskSyncRepos = "sync_repos" // no payload
	TaskScan      = "scan"       // TaskScanPayload
	TaskRunJob    = "run_job"    // TaskRunJobPayload
	TaskRemoveEnv = "remove_env" // TaskRemoveEnvPayload
	TaskReroute   = "reroute"    // TaskReroutePayload
	TaskCleanup   = "cleanup"    // no payload
)

type TaskDeployPayload struct {
	DeploymentID int64 `json:"deploymentId"`
}

type TaskScanPayload struct {
	RepoID int64  `json:"repoId"`
	Branch string `json:"branch"`
}

type TaskRunJobPayload struct {
	EnvironmentID int64   `json:"environmentId"`
	ServiceID     int64   `json:"serviceId"`
	Trigger       Trigger `json:"trigger"`
}

// TaskRemoveEnvPayload carries names, because rows may be gone already.
type TaskRemoveEnvPayload struct {
	ProjectSlug string  `json:"projectSlug"`
	Env         EnvName `json:"env"`
	// DeleteData also removes volumes. Only set after explicit confirmation.
	DeleteData bool `json:"deleteData"`
}

type TaskReroutePayload struct {
	EnvironmentID int64 `json:"environmentId"`
}
