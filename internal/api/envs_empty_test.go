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
