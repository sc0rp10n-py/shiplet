package compose

import (
	"reflect"
	"sort"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"

	"github.com/compose-spec/compose-go/v2/types"
)

// classified lists the compose-go types whose fields fieldClass must cover.
var classified = []any{
	types.Project{}, types.ServiceConfig{}, types.ServiceVolumeConfig{},
	types.ServiceVolumeBind{}, types.ServiceNetworkConfig{}, types.ServiceHook{},
	types.BuildConfig{}, types.NetworkConfig{}, types.VolumeConfig{},
	types.FileObjectConfig{},
}

// fieldNames lists exported fields, flattening embedded structs the way
// yaml does.
func fieldNames(t reflect.Type) []string {
	var names []string
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		if f.Anonymous && f.Type.Kind() == reflect.Struct {
			names = append(names, fieldNames(f.Type)...)
			continue
		}
		names = append(names, f.Name)
	}
	return names
}

// TestEveryFieldIsClassified fails when compose-go gains or loses a field
// that fields.go does not know about.
func TestEveryFieldIsClassified(t *testing.T) {
	seen := map[string]bool{}
	for _, v := range classified {
		typ := reflect.TypeOf(v)
		for _, n := range fieldNames(typ) {
			key := typ.Name() + "." + n
			seen[key] = true
			class, ok := fieldClass[key]
			if !ok {
				t.Errorf("%s is not classified in fields.go: decide whether Render keeps, checks, rewrites, drops or blocks it", key)
				continue
			}
			switch class {
			case kept, checked, blockedC, rewritten, dropped, resolved:
			default:
				t.Errorf("%s has unknown class %q", key, class)
			}
		}
	}
	var stale []string
	for key := range fieldClass {
		if !seen[key] {
			stale = append(stale, key)
		}
	}
	sort.Strings(stale)
	for _, key := range stale {
		t.Errorf("%s is classified but no longer exists", key)
	}
}

// fill sets every field to a non-zero value.
func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1)
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		fill(s.Index(0))
		v.Set(s)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		k := reflect.New(v.Type().Key()).Elem()
		fill(k)
		e := reflect.New(v.Type().Elem()).Elem()
		fill(e)
		m.SetMapIndex(k, e)
		v.Set(m)
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		fill(p.Elem())
		v.Set(p)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				fill(v.Field(i))
			}
		}
	}
}

// fieldValue finds a field by name through embedded structs.
func fieldValue(v reflect.Value, name string) reflect.Value {
	return v.FieldByName(name)
}

// TestServiceFieldsBehaveAsClassified sets each ServiceConfig field in turn
// and checks that Render does what the table says.
func TestServiceFieldsBehaveAsClassified(t *testing.T) {
	typ := reflect.TypeOf(types.ServiceConfig{})
	for _, name := range fieldNames(typ) {
		class := fieldClass["ServiceConfig."+name]
		if name == "Name" {
			continue // the map key; set from the service name
		}
		switch class {
		case kept, checked, blockedC, dropped:
		default:
			continue
		}
		t.Run(name, func(t *testing.T) {
			var cs types.ServiceConfig
			fill(fieldValue(reflect.ValueOf(&cs).Elem(), name))
			in := core.RenderInput{
				Project:     core.Project{Slug: "myapp"},
				Environment: core.Environment{Name: core.EnvProd},
				Images:      map[string]string{"svc": "img:1"},
				Limits:      core.Limits{MemoryMB: 64, CPUs: 1, PIDs: 10},
			}
			r := &renderer{in: in, proj: "shiplet-myapp-prod", warns: map[string]bool{},
				binds: map[string]core.BindCopy{}, dataDirs: map[string]bool{},
				nets: map[string]bool{}, vols: map[string]bool{}, secrets: map[string]bool{}, configs: map[string]bool{}}
			cs.Name = "svc"
			p := &plan{svc: core.Service{Name: "svc", Type: core.ServiceWorker, Framework: core.FrameworkImage},
				cs: cs, strategy: core.StrategyRecreate, color: core.Blue}
			p.cs.Image = "img:1"
			if name == "Image" {
				p.cs.Image = "x"
			}
			switch class {
			case checked, blockedC:
				// A checked option must trip the check; the policy lifts it.
				c := r.check(p, map[string]bool{"svc": true})
				if len(c.vios) == 0 {
					t.Fatalf("%s is %s but nothing was blocked", name, class)
				}
			case kept, dropped:
				out, err := r.service(p, core.Blue)
				if err != nil {
					t.Fatal(err)
				}
				got := fieldValue(reflect.ValueOf(out), name)
				want := fieldValue(reflect.ValueOf(p.cs), name)
				if class == kept && !reflect.DeepEqual(got.Interface(), want.Interface()) {
					t.Errorf("%s is kept but the output differs: %v vs %v", name, got.Interface(), want.Interface())
				}
				if class == dropped && !got.IsZero() {
					t.Errorf("%s is dropped but the output has %v", name, got.Interface())
				}
			}
		})
	}
}
