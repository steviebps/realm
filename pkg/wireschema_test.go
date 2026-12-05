package realm

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The wire schema, sdk/schema/realm.schema.json, describes the JSON realm
// writes and its writes accept. These tests hold it to the Go types it
// describes: their fields, which of them are always written, the shape
// tables ParseChamber checks fields against, the flag types, operators,
// lifecycles, and constraint keywords realm knows, and how it reads
// semantic versions and times. sdk/typescript/test/schema.test.ts holds it
// to the TypeScript SDK's types and runs the shared conformance cases
// through it.

// schemaNode is a part of the wire schema, decoded loosely.
type schemaNode map[string]any

func (n schemaNode) node(path ...string) schemaNode {
	cur := n
	for _, p := range path {
		next, _ := cur[p].(map[string]any)
		cur = next
	}
	return cur
}

// strings returns, sorted, the strings of the array at key.
func (n schemaNode) strings(key string) []string {
	var out []string
	list, _ := n[key].([]any)
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out
}

// propertyNames returns, sorted, the names of the properties the node
// describes.
func (n schemaNode) propertyNames() []string {
	return slices.Sorted(maps.Keys(n.node("properties")))
}

// listed returns, sorted, the strings a node allows with const or enum.
func (n schemaNode) listed() []string {
	if s, ok := n["const"].(string); ok {
		return []string{s}
	}
	return n.strings("enum")
}

// sorted returns the strings of list, sorted.
func sorted[S ~string](list []S) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = string(s)
	}
	slices.Sort(out)
	return out
}

func loadWireSchema(t *testing.T) schemaNode {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "sdk", "schema", "realm.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s schemaNode
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// jsonFields returns, sorted, the JSON names of the fields of struct type
// typ, and which of them every encoding holds (those without omitempty or
// omitzero), descending into embedded structs as encoding/json does.
func jsonFields(typ reflect.Type) (names, always []string) {
	for f := range typ.Fields() {
		ft := f.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		tag, hasTag := f.Tag.Lookup("json")
		if f.Anonymous && !hasTag && ft.Kind() == reflect.Struct {
			n, a := jsonFields(ft)
			names, always = append(names, n...), append(always, a...)
			continue
		}
		if !f.IsExported() || tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Name
		}
		names = append(names, name)
		if !strings.Contains(opts, "omitempty") && !strings.Contains(opts, "omitzero") {
			always = append(always, name)
		}
	}
	slices.Sort(names)
	slices.Sort(always)
	return names, always
}

func TestWireSchemaFields(t *testing.T) {
	defs := loadWireSchema(t).node("$defs")
	tests := []struct {
		def   string
		typ   reflect.Type
		shape *shape
	}{
		{"Chamber", reflect.TypeFor[Chamber](), chamberShape},
		{"Flag", reflect.TypeFor[Flag](), flagShape},
		{"TargetingRule", reflect.TypeFor[TargetingRule](), ruleShape},
		{"Clause", reflect.TypeFor[Clause](), clauseShape},
		{"Rollout", reflect.TypeFor[Rollout](), rolloutShape},
		{"Schedule", reflect.TypeFor[Schedule](), scheduleShape},
		{"EvaluatedFlag", reflect.TypeFor[EvaluatedFlag](), nil},
		// a field for each keyword ParseSchema accepts
		{"Constraints", reflect.TypeFor[Schema](), nil},
	}
	for _, tt := range tests {
		t.Run(tt.def, func(t *testing.T) {
			def := defs.node(tt.def)
			if def == nil {
				t.Fatalf("the wire schema has no $defs/%s", tt.def)
			}
			props := def.propertyNames()
			names, always := jsonFields(tt.typ)
			if !slices.Equal(props, names) {
				t.Errorf("properties %v, want the fields of %v: %v", props, tt.typ, names)
			}
			// what the server always writes, the schema requires
			if required := def.strings("required"); !slices.Equal(required, always) {
				t.Errorf("required %v, want the fields %v always writes: %v", required, tt.typ, always)
			}
			if def["additionalProperties"] != false {
				t.Errorf("additionalProperties is %v, want false: writes refuse unknown fields", def["additionalProperties"])
			}
			if tt.shape != nil {
				if fields := sorted(tt.shape.fields); !slices.Equal(props, fields) {
					t.Errorf("properties %v, want the fields ParseChamber allows: %v", props, fields)
				}
			}
		})
	}
}

func TestWireSchemaEnums(t *testing.T) {
	defs := loadWireSchema(t).node("$defs")
	tests := []struct {
		name          string
		schema, realm []string
	}{
		{"FlagType", defs.node("FlagType").listed(), sorted(flagTypes)},
		{"Operator", defs.node("Operator").listed(), sorted(operators)},
		{"Lifecycle", defs.node("Lifecycle").listed(), sorted(lifecycles)},
		{"Constraints types", defs.node("Constraints", "properties", "type").listed(), sorted(schemaTypes)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !slices.Equal(tt.schema, tt.realm) {
				t.Errorf("the wire schema lists %v, realm knows %v", tt.schema, tt.realm)
			}
		})
	}
}

// TestWireSchemaConstraintKeywords checks that the wire schema allows the
// keywords about a type (typeKeywords) where values have that type: in a
// constraints schema that names it, and in a scalar flag's constraints.
func TestWireSchemaConstraintKeywords(t *testing.T) {
	defs := loadWireSchema(t).node("$defs")
	// keywords returns the keywords the $defs entry n refers to allows.
	keywords := func(n schemaNode) []string {
		ref, _ := n["$ref"].(string)
		return defs.node(strings.TrimPrefix(ref, "#/$defs/"), "propertyNames").listed()
	}
	// conditions returns the then of each if/then in n's allOf, by the
	// values of prop the if names.
	conditions := func(n schemaNode, prop string) map[string]schemaNode {
		out := map[string]schemaNode{}
		all, _ := n["allOf"].([]any)
		for _, c := range all {
			c := schemaNode(c.(map[string]any))
			for _, v := range c.node("if", "properties", prop).listed() {
				out[v] = c.node("then")
			}
		}
		return out
	}
	want := func(typ string) []string {
		return sorted(append([]string{"type", "enum"}, typeKeywords[typ]...))
	}

	byType := conditions(defs.node("Constraints"), "type")
	for _, typ := range schemaTypes {
		if got := keywords(byType[typ]); !slices.Equal(got, want(typ)) {
			t.Errorf("Constraints of type %q allow %v, want %v", typ, got, want(typ))
		}
	}

	byFlagType := conditions(defs.node("Flag"), "type")
	for _, typ := range []string{"string", "number", "boolean"} {
		if got := keywords(byFlagType[typ].node("properties", "constraints")); !slices.Equal(got, want(typ)) {
			t.Errorf("the constraints of a %s flag allow %v, want %v", typ, got, want(typ))
		}
	}
	if _, ok := byFlagType["custom"]; !ok {
		t.Error("Flag has no condition for type \"custom\"")
	}
}

func TestWireSchemaSemanticVersion(t *testing.T) {
	pattern := regexp.MustCompile(loadWireSchema(t).node("$defs", "SemanticVersion")["pattern"].(string))

	versions := []string{
		"1", "v1", "1.2", "v1.2", "1.2.3", "v1.2.3", "0.0.0", "10.20.30",
		"1.2.3-rc.1", "1.2.3-0", "1.2.3-alpha-1", "1.2.3-0a", "1.2.3+build.5", "1.2.3-rc.1+build",
		"", "v", "V1.2.3", "vv1", "01.2.3", "1.02.3", "1.2.03", "1.2.3.4", "1.2-rc.1", "1-rc.1",
		"1.2.3-", "1.2.3+", "1.2.3-01", "1.2.3-a..b", "1.2.3+a..b", "1.2.3 ", " 1.2.3", "1.2.x",
	}
	// and every version the conformance cases compare
	for _, c := range loadConformance(t).Semver {
		versions = append(versions, c.Bound, c.Version)
	}

	for _, v := range versions {
		clause := &Clause{Attribute: VersionAttribute, Op: OpSemverGte, Values: []string{v}}
		if got, want := pattern.MatchString(v), clause.validate() == nil; got != want {
			t.Errorf("SemanticVersion matches %q: %v, but a semver clause reads it as valid: %v", v, got, want)
		}
	}
}

func TestWireSchemaTime(t *testing.T) {
	pattern := regexp.MustCompile(loadWireSchema(t).node("$defs", "Time")["pattern"].(string))

	times := []struct {
		in string
		// whether the wire schema allows it
		schema bool
	}{
		{"2026-01-02T03:04:05Z", true},
		{"2026-01-02T03:04:05.1Z", true},
		{"2026-01-02T03:04:05.123Z", true},
		{"2026-01-02T03:04:05+02:00", true},
		{"2026-01-02T03:04:05.5-07:30", true},
		{"2026-12-31T23:59:59.999+23:59", true},
		// Go reads these too, but never writes them
		{"2026-01-02T3:04:05Z", false},
		{"2026-01-02T03:04:05.1230Z", false},
		{"2026-01-02T03:04:05,5Z", false},
		// and Go refuses these
		{"2026-01-02T03:04:05+24:00", false},
		{"2026-01-02T03:04:05-24:00", false},
		{"2026-01-02T03:04:05+23:60", false},
		{"2026-01-02T03:04:05.0001Z", false},
		{"2026-01-02T03:04:05", false},
		{"2026-01-02", false},
		{"2026-01-02 03:04:05Z", false},
		{"2026-01-02t03:04:05z", false},
		{"2026-13-02T03:04:05Z", false},
		{"2026-01-02T24:00:00Z", false},
		{"2026-01-02T03:60:05Z", false},
	}
	for _, tt := range times {
		t.Run(tt.in, func(t *testing.T) {
			if got := pattern.MatchString(tt.in); got != tt.schema {
				t.Fatalf("Time matches %q: %v, want %v", tt.in, got, tt.schema)
			}
			var s Schedule
			err := json.Unmarshal([]byte(`{"start":`+strconv.Quote(tt.in)+`}`), &s)
			if tt.schema && err != nil {
				t.Fatalf("the wire schema allows it, but a schedule refuses it: %v", err)
			}
			if err != nil {
				return
			}
			// what realm reads, it can write, and the schema allows what it writes
			written, err := s.Start.MarshalText()
			if err != nil {
				t.Fatal(err)
			}
			if !pattern.Match(written) {
				t.Errorf("realm writes %q as %q, which Time does not match", tt.in, written)
			}
		})
	}
}
