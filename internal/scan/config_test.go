package scan

import (
	"strings"
	"testing"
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
