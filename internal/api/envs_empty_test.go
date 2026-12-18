package api

import (
	"net/http"
	"strings"
	"testing"
)

// The list says which values are empty and nothing else about them: a value
// of any length that is not empty reads the same.
func TestVarListFlagsEmptyValues(t *testing.T) {
	e := newEnv(t)
	e.project("shop", false, webSvc("web"))
	var saved []struct {
		Key   string `json:"key"`
		Empty bool   `json:"empty"`
	}
	e.ok(http.StatusOK, "PUT", "/api/projects/shop/envs/prod/vars", map[string]any{"vars": []map[string]any{
		{"key": "BLANK", "value": ""},
		{"key": "ONE", "value": "x"},
		{"key": "LONG", "value": strings.Repeat("postgres://user:pw@db:5432/app", 20)},
	}}, &saved)
	want := map[string]bool{"BLANK": true, "ONE": false, "LONG": false}
	if len(saved) != len(want) {
		t.Fatalf("saved %+v", saved)
	}
	for _, v := range saved {
		if v.Empty != want[v.Key] {
			t.Errorf("%s: empty = %v, want %v", v.Key, v.Empty, want[v.Key])
		}
	}
	var listed []struct {
		Key   string `json:"key"`
		Empty bool   `json:"empty"`
	}
	e.ok(http.StatusOK, "GET", "/api/projects/shop/envs/prod/vars", nil, &listed)
	for _, v := range listed {
		if v.Empty != want[v.Key] {
			t.Errorf("listed %s: empty = %v, want %v", v.Key, v.Empty, want[v.Key])
		}
	}
}

func TestRevealVar(t *testing.T) {
	e := newEnv(t)
	e.project("shop", false, webSvc("web"))
	e.project("other", false, webSvc("web"))
	var saved []struct {
		ID  int64  `json:"id"`
		Key string `json:"key"`
	}
	e.ok(http.StatusOK, "PUT", "/api/projects/shop/envs/prod/vars", map[string]any{"vars": []map[string]any{{"key": "TOKEN", "value": "s3cr3t"}}}, &saved)
	var theirs []struct {
		ID int64 `json:"id"`
	}
	e.ok(http.StatusOK, "PUT", "/api/projects/other/envs/prod/vars", map[string]any{"vars": []map[string]any{{"key": "TOKEN", "value": "theirs"}}}, &theirs)
	path := func(slug string, id int64) string {
		return "/api/projects/" + slug + "/envs/prod/vars/" + itoa(id) + "/reveal"
	}

	// The worker is down.
	if code, _ := e.call("POST", path("shop", saved[0].ID), nil); code != http.StatusBadGateway {
		t.Fatalf("worker down: status %d, want 502", code)
	}

	e.worker.open = func(id int64) (string, error) {
		return map[int64]string{saved[0].ID: "s3cr3t", theirs[0].ID: "theirs"}[id], nil
	}
	var got struct {
		Value string `json:"value"`
	}
	e.ok(http.StatusOK, "POST", path("shop", saved[0].ID), nil, &got)
	if got.Value != "s3cr3t" {
		t.Errorf("value = %q", got.Value)
	}
	// A value of another project is not reachable through this one.
	if code, raw := e.call("POST", path("shop", theirs[0].ID), nil); code != http.StatusNotFound || strings.Contains(string(raw), "theirs") {
		t.Errorf("other project's value: status %d body %s", code, raw)
	}
	// The list never carries the value.
	if _, raw := e.call("GET", "/api/projects/shop/envs/prod/vars", nil); strings.Contains(string(raw), "s3cr3t") {
		t.Error("value leaked in the list")
	}
}
