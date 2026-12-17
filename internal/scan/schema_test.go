package scan

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The published JSON schema and the Go reader must list the same fields,
// or editors would suggest ones that make the scan fail.
func TestSchemaMatchesConfig(t *testing.T) {
	raw, err := os.ReadFile("../../schema/shiplet.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties  map[string]json.RawMessage `json:"properties"`
		Definitions struct {
			Service struct {
				Properties map[string]struct {
					Enum []string `json:"enum"`
				} `json:"properties"`
			} `json:"service"`
		} `json:"definitions"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	same := func(what string, typ reflect.Type, got map[string]bool) {
		var want []string
		for i := 0; i < typ.NumField(); i++ {
			want = append(want, strings.Split(typ.Field(i).Tag.Get("json"), ",")[0])
		}
		var have []string
		for k := range got {
			have = append(have, k)
		}
		slices.Sort(want)
		slices.Sort(have)
		if !slices.Equal(want, have) {
			t.Errorf("%s: schema has %v, Go reads %v", what, have, want)
		}
	}
	top := map[string]bool{}
	for k := range schema.Properties {
		top[k] = true
	}
	same("top level", reflect.TypeOf(config{}), top)
	svc := map[string]bool{}
	for k := range schema.Definitions.Service.Properties {
		svc[k] = true
	}
	same("service", reflect.TypeOf(configService{}), svc)

	var types, frameworks []string
	for k := range configTypes {
		types = append(types, k)
	}
	for _, f := range configFrameworks {
		frameworks = append(frameworks, string(f))
	}
	for name, got := range map[string][]string{"type": types, "framework": frameworks} {
		want := schema.Definitions.Service.Properties[name].Enum
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: schema has %v, Go accepts %v", name, want, got)
		}
	}
}
