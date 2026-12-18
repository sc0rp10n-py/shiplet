package compose

import (
	"reflect"
	"strings"
	"testing"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func TestWithHostGateway(t *testing.T) {
	gw := []string{"host-gateway"}
	mine := types.HostsList{"db.local": {"10.0.0.5"}}
	cases := []struct {
		name  string
		hosts types.HostsList
		mode  string
		want  types.HostsList
	}{
		{"none set", nil, "", types.HostsList{HostGatewayName: gw}},
		{"keeps the repo's hosts", mine, "", types.HostsList{"db.local": {"10.0.0.5"}, HostGatewayName: gw}},
		{"keeps the repo's own address for the name", types.HostsList{HostGatewayName: {"10.1.1.1"}}, "", types.HostsList{HostGatewayName: {"10.1.1.1"}}},
		{"shared network namespace", nil, "service:other", nil},
		{"host network", nil, "host", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := withHostGateway(c.hosts, c.mode); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
	if _, ok := mine[HostGatewayName]; ok {
		t.Error("the repo's map was changed")
	}
}

// Every service Shiplet renders can resolve host.docker.internal, so a URL
// written for Docker Desktop works on the server.
func TestServiceGetsHostGateway(t *testing.T) {
	in := core.RenderInput{
		Project:     core.Project{Slug: "myapp"},
		Environment: core.Environment{Name: core.EnvProd},
		Images:      map[string]string{"svc": "img:1"},
		Limits:      core.Limits{MemoryMB: 64, CPUs: 1, PIDs: 10},
	}
	r := &renderer{in: in, proj: "shiplet-myapp-prod", warns: map[string]bool{},
		binds: map[string]core.BindCopy{}, dataDirs: map[string]bool{},
		nets: map[string]bool{}, vols: map[string]bool{}, secrets: map[string]bool{}, configs: map[string]bool{}}
	p := &plan{svc: core.Service{Name: "svc", Type: core.ServiceWorker, Framework: core.FrameworkImage},
		cs: types.ServiceConfig{Name: "svc", Image: "img:1"}, strategy: core.StrategyRecreate, color: core.Blue}
	out, err := r.service(p, core.Blue)
	if err != nil {
		t.Fatal(err)
	}
	if got := out.ExtraHosts[HostGatewayName]; !reflect.DeepEqual(got, []string{"host-gateway"}) {
		t.Errorf("extra hosts = %v", out.ExtraHosts)
	}
}

// The setting survives into the YAML that docker compose reads.
func TestHostGatewayReachesTheYAML(t *testing.T) {
	dir := repo(t, map[string]string{"compose.yml": "services:\n  web:\n    image: nginx\n    ports: ['8080:80']\n    extra_hosts: ['db.local:10.0.0.5']\n"})
	out := renderOK(t, baseInput(t, dir, webSvc("web")))
	for _, want := range []string{"host.docker.internal=host-gateway", "db.local=10.0.0.5"} {
		if !strings.Contains(string(out.YAML), want) {
			t.Errorf("YAML lacks %q:\n%s", want, out.YAML)
		}
	}
}
