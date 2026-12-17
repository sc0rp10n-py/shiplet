package scan

import (
	"strings"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func TestConfigOverridesDetection(t *testing.T) {
	res, err := Scan(mapFS(files{
		"shiplet.json": `{"services":[
			{"name":"site","root":"frontend","port":4000,"buildCommand":"pnpm build"},
			{"name":"api","root":"backend","framework":"fastapi","port":9000,"releaseCommand":"alembic upgrade head"},
			{"name":"nightly","type":"job","framework":"python","root":"scripts","schedule":"0 3 * * *"}]}`,
		"frontend/package.json":      nextPkg,
		"frontend/package-lock.json": "{}",
		"backend/requirements.txt":   "fastapi\n",
		"backend/main.py":            "from fastapi import FastAPI\napp = FastAPI()\n",
		"extra/package.json":         fastifyPkg,
	}))
	if err != nil {
		t.Fatal(err)
	}
	got := lines(res)
	want := []string{
		"site nextjs web root=frontend ctx=frontend port=4000",
		"api fastapi web root=backend ctx=backend port=9000",
		"nightly python job root=scripts ctx=scripts port=0",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if s := res.Services[0].Service; s.BuildCommand != "pnpm build" || s.HealthPath != "/" {
		t.Errorf("site: build %q health %q", s.BuildCommand, s.HealthPath)
	}
	if res.Services[1].Service.ReleaseCommand != "alembic upgrade head" {
		t.Error("release command was not taken from the config")
	}
	if res.Config == nil || res.Config.Path != "shiplet.json" || res.Config.Compose != "" {
		t.Errorf("config info = %+v", res.Config)
	}
}

func TestConfigPicksCompose(t *testing.T) {
	fs := files{"shiplet.json": `{"compose":"deploy/compose.prod.yaml"}`, "deploy/compose.prod.yaml": "services: {}\n", "compose.yaml": "services: {}\n"}
	res, err := Scan(mapFS(fs))
	if err != nil {
		t.Fatal(err)
	}
	if res.Config == nil || res.Config.Compose != "deploy/compose.prod.yaml" {
		t.Errorf("config info = %+v", res.Config)
	}
}

func TestConfigWithoutFileChangesNothing(t *testing.T) {
	res, err := Scan(mapFS(files{"package.json": nextPkg}))
	if err != nil || res.Config != nil || len(res.Services) != 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestConfigErrors(t *testing.T) {
	tests := []struct{ name, json, want string }{
		{"not json", `{`, "shiplet.json:"},
		{"typo", `{"services":[{"name":"a","prot":1}]}`, `unknown field "prot"`},
		{"both", `{"compose":"c.yaml","services":[{"name":"a"}]}`, "not both"},
		{"empty", `{}`, `add "services" or "compose"`},
		{"no name", `{"services":[{"framework":"node"}]}`, "name is missing"},
		{"bad name", `{"services":[{"name":"A b","framework":"node"}]}`, "name"},
		{"duplicate", `{"services":[{"name":"a","framework":"node"},{"name":"a","framework":"node"}]}`, "used twice"},
		{"bad type", `{"services":[{"name":"a","type":"cron","framework":"node"}]}`, "use web, worker, job or data"},
		{"bad framework", `{"services":[{"name":"a","framework":"rails"}]}`, `framework "rails" is not known`},
		{"nothing detected", `{"services":[{"name":"a","root":"nope"}]}`, `add "framework"`},
		{"missing compose", `{"compose":"nope.yaml"}`, "was not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Scan(mapFS(files{"shiplet.json": tt.json}))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tt.want)
			}
		})
	}
}

func TestSyncOnlyChangesWhatTheFileSets(t *testing.T) {
	existing := []core.Service{
		{ID: 1, Name: "web", Type: core.ServiceWeb, Framework: core.FrameworkNext, Root: "frontend", Context: "frontend", Port: 3000, HealthPath: "/health", BuildCommand: "make"},
		{ID: 2, Name: "api", Type: core.ServiceWeb, Framework: core.FrameworkFastAPI, Root: "backend", Context: "backend", Port: 8000, HealthPath: "/"},
		{ID: 3, Name: "old", Type: core.ServiceWorker, Framework: core.FrameworkPython, Root: ".", Context: "."},
	}
	fsys := mapFS(files{"shiplet.json": `{"services":[
		{"name":"web","port":4000},
		{"name":"api","type":"worker","releaseCommand":"migrate"},
		{"name":"new","framework":"node","port":1}]}`})
	got, err := Sync(fsys, existing)
	if err != nil || !got.Found {
		t.Fatalf("found=%v err=%v", got.Found, err)
	}
	web := got.Services[0]
	if web.Port != 4000 || web.HealthPath != "/health" || web.BuildCommand != "make" || web.ID != 1 {
		t.Errorf("web = %+v", web)
	}
	api := got.Services[1]
	if api.Type != core.ServiceWeb || api.ReleaseCommand != "migrate" || api.Port != 8000 {
		t.Errorf("api = %+v", api)
	}
	if got.Services[2].Name != "old" || len(got.Services) != 3 {
		t.Errorf("services = %+v", got.Services)
	}
	notes := strings.Join(got.Notes, "\n")
	for _, want := range []string{`"new", which this project does not have`, `type of "api" stays web`, `"old" is not in shiplet.json`} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
	if existing[0].Port != 3000 {
		t.Error("the input slice was changed")
	}
}

func TestSyncWithoutFileOrWithCompose(t *testing.T) {
	got, err := Sync(mapFS(files{"a": "b"}), nil)
	if err != nil || got.Found {
		t.Fatalf("no file: %+v %v", got, err)
	}
	got, err = Sync(mapFS(files{"shiplet.json": `{"compose":"c.yaml"}`}), nil)
	if err != nil || !got.Found || len(got.Notes) != 1 {
		t.Fatalf("compose: %+v %v", got, err)
	}
	if _, err := Sync(mapFS(files{"shiplet.json": `{"services":[{"name":"a","framework":"rails"}]}`}), []core.Service{{Name: "a"}}); err == nil {
		t.Error("a bad framework was accepted")
	}
}

// A repo with a root Dockerfile whose shiplet.json picks other frameworks
// must not carry the detected Dockerfile into services that no longer use it.
func TestConfigLeavingDockerDropsDetectedDockerfile(t *testing.T) {
	res, err := Scan(mapFS(files{
		"Dockerfile": "FROM node:22\nEXPOSE 3000\n",
		"shiplet.json": `{"services":[
			{"name":"web","type":"web","framework":"nextjs"},
			{"name":"worker","type":"worker","framework":"node","startCommand":"node worker.js"}]}`,
		"package.json": nextPkg,
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range res.Services {
		if p.Service.Dockerfile != "" {
			t.Errorf("%s kept Dockerfile %q", p.Service.Name, p.Service.Dockerfile)
		}
		if vs := core.CheckService(p.Service); len(vs) > 0 {
			t.Errorf("%s: %v", p.Service.Name, vs)
		}
	}
	if w := res.Services[1].Service; w.Port != 0 {
		t.Errorf("worker kept port %d", w.Port)
	}
	if w := res.Services[0].Service; w.Port != 3000 {
		t.Errorf("web port = %d, want 3000", w.Port)
	}
}
