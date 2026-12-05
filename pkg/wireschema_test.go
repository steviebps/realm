package realm

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/mod/semver"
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

// strings returns the strings of the array at key.
func (n schemaNode) strings(key string) []string {
	var out []string
	list, _ := n[key].([]any)
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// propertyNames returns the names of the properties the node describes.
func (n schemaNode) propertyNames() []string {
	return slices.Sorted(maps.Keys(n.node("properties")))
}

// listed returns the strings a node allows with const or enum.
func (n schemaNode) listed() []string {
	if s, ok := n["const"].(string); ok {
		return []string{s}
	}
	return n.strings("enum")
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

// jsonFields returns the JSON names of the fields of struct type typ, and
// which of them every encoding holds (those without omitempty or omitzero),
// descending into embedded structs as encoding/json does.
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
			if required := slices.Sorted(slices.Values(def.strings("required"))); !slices.Equal(required, always) {
				t.Errorf("required %v, want the fields %v always writes: %v", required, tt.typ, always)
			}
			if def["additionalProperties"] != false {
				t.Errorf("additionalProperties is %v, want false: writes refuse unknown fields", def["additionalProperties"])
			}
			if tt.shape != nil {
				if fields := slices.Sorted(slices.Values(tt.shape.fields)); !slices.Equal(props, fields) {
					t.Errorf("properties %v, want the fields ParseChamber allows: %v", props, fields)
				}
			}
		})
	}
}

// packageSyntax parses the package's non-test files.
func packageSyntax(t *testing.T) []*ast.File {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	fset := token.NewFileSet()
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	return files
}

// stringLiteral returns the value of e when it is a string literal.
func stringLiteral(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

// typedConstants returns, sorted, the values of the package's string
// constants of the named type.
func typedConstants(files []*ast.File, typeName string) []string {
	var out []string
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			if id, ok := spec.Type.(*ast.Ident); !ok || id.Name != typeName {
				return true
			}
			for _, v := range spec.Values {
				if s, ok := stringLiteral(v); ok {
					out = append(out, s)
				}
			}
			return true
		})
	}
	slices.Sort(out)
	return out
}

// switchCases returns, sorted, the string literals the cases of the named
// function's switch statements list.
func switchCases(files []*ast.File, funcName string) []string {
	var out []string
	for _, f := range files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Name.Name != funcName {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if cc, ok := n.(*ast.CaseClause); ok {
					for _, e := range cc.List {
						if s, ok := stringLiteral(e); ok {
							out = append(out, s)
						}
					}
				}
				return true
			})
		}
	}
	slices.Sort(out)
	return out
}

func TestWireSchemaEnums(t *testing.T) {
	defs := loadWireSchema(t).node("$defs")
	files := packageSyntax(t)

	keywords := strings.Split(strings.NewReplacer("and ", "").Replace(schemaKeywords), ", ")
	tests := []struct {
		name   string
		schema []string
		realm  []string
	}{
		// the flag types realm can serve
		{"FlagType", defs.node("FlagType").listed(), switchCases(files, "knownType")},
		{"Operator", defs.node("Operator").listed(), typedConstants(files, "Operator")},
		{"Lifecycle", defs.node("Lifecycle").listed(), typedConstants(files, "Lifecycle")},
		{"Constraints keywords", defs.node("Constraints").propertyNames(), slices.Sorted(slices.Values(keywords))},
		{"Constraints types", defs.node("Constraints", "properties", "type").listed(), slices.Sorted(slices.Values(schemaTypes))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if len(tt.realm) == 0 {
				t.Fatal("found none in package realm: has the code it reads them from moved?")
			}
			if got := slices.Sorted(slices.Values(tt.schema)); !slices.Equal(got, tt.realm) {
				t.Errorf("the wire schema lists %v, realm knows %v", got, tt.realm)
			}
		})
	}
}

// conditions returns the then of each if/then in allOf, by the values of
// prop the if names.
func conditions(t *testing.T, n schemaNode, prop string) map[string]schemaNode {
	t.Helper()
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

// TestWireSchemaConstraintKeywords checks that the wire schema allows the
// keywords about a type (typeKeywords) where values have that type: in a
// constraints schema that names it, and in a scalar flag's constraints.
func TestWireSchemaConstraintKeywords(t *testing.T) {
	defs := loadWireSchema(t).node("$defs")
	want := func(typ string) []string {
		return slices.Sorted(slices.Values(append([]string{"type", "enum"}, typeKeywords[typ]...)))
	}

	byType := conditions(t, defs.node("Constraints"), "type")
	for _, typ := range schemaTypes {
		then, ok := byType[typ]
		if !ok {
			t.Errorf("Constraints has no condition for type %q", typ)
			continue
		}
		if got := slices.Sorted(slices.Values(then.node("propertyNames").listed())); !slices.Equal(got, want(typ)) {
			t.Errorf("Constraints of type %q allow %v, want %v", typ, got, want(typ))
		}
	}

	byFlagType := conditions(t, defs.node("Flag"), "type")
	for _, typ := range []string{"string", "number", "boolean"} {
		c := byFlagType[typ].node("properties", "constraints")
		if got := slices.Sorted(slices.Values(c.node("propertyNames").listed())); !slices.Equal(got, want(typ)) {
			t.Errorf("the constraints of a %s flag allow %v, want %v", typ, got, want(typ))
		}
	}
	if _, ok := byFlagType["custom"]; !ok {
		t.Error("Flag has no condition for type \"custom\"")
	}
}

func TestWireSchemaSemanticVersion(t *testing.T) {
	defs := loadWireSchema(t).node("$defs")
	pattern := regexp.MustCompile(defs.node("SemanticVersion")["pattern"].(string))

	versions := []string{
		"1", "v1", "1.2", "v1.2", "1.2.3", "v1.2.3", "0.0.0", "10.20.30",
		"1.2.3-rc.1", "1.2.3-0", "1.2.3-alpha-1", "1.2.3-0a", "1.2.3+build.5", "1.2.3-rc.1+build",
		"", "v", "V1.2.3", "vv1", "01.2.3", "1.02.3", "1.2.03", "1.2.3.4", "1.2-rc.1", "1-rc.1",
		"1.2.3-", "1.2.3+", "1.2.3-01", "1.2.3-a..b", "1.2.3+a..b", "1.2.3 ", " 1.2.3", "1.2.x",
	}
	// and every version the conformance cases compare
	var cases struct {
		Semver []struct{ Bound, Version string }
	}
	b, err := os.ReadFile(filepath.Join("..", "sdk", "conformance", "evaluation.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases.Semver {
		versions = append(versions, c.Bound, c.Version)
	}

	for _, v := range versions {
		if got, want := pattern.MatchString(v), semver.IsValid(canonicalSemver(v)); got != want {
			t.Errorf("SemanticVersion matches %q: %v, but a semver clause reads it as valid: %v", v, got, want)
		}
	}
}

func TestWireSchemaTime(t *testing.T) {
	defs := loadWireSchema(t).node("$defs")
	pattern := regexp.MustCompile(defs.node("Time")["pattern"].(string))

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
			out, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			var written struct{ Start string }
			if err := json.Unmarshal(out, &written); err != nil {
				t.Fatal(err)
			}
			if !pattern.MatchString(written.Start) {
				t.Errorf("realm writes %q as %q, which Time does not match", tt.in, written.Start)
			}
			if _, err := time.Parse(time.RFC3339, written.Start); err != nil {
				t.Errorf("realm writes %q as %q: %v", tt.in, written.Start, err)
			}
		})
	}
}
