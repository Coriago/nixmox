package recipe

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"nixmox/internal/records"
)

// Observation types.
const (
	ClusterHosts = "clusterHosts"
	ClusterRepos = "clusterRepos"
	HostDisks    = "hostDisks"
	HostHardware = "hostHardware"
	HostAgeKey   = "hostSSHtoAgeKey"
	RepoCommand  = "repoCommand"
	RepoFile     = "repoFile"
)

// Parse reads and validates a repository definition.
func Parse(raw string) (records.RecipeDefinition, error) {
	var d records.RecipeDefinition
	dec := yaml.NewDecoder(strings.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&d); err != nil {
		return d, fmt.Errorf("recipe definition: %w", err)
	}
	return Normalize(d)
}

// Normalize applies defaults, makes values JSON-typed, and validates.
func Normalize(d records.RecipeDefinition) (records.RecipeDefinition, error) {
	raw, err := json.Marshal(d)
	if err != nil {
		return d, err
	}
	d = records.RecipeDefinition{}
	if err := json.Unmarshal(raw, &d); err != nil {
		return d, err
	}
	if d.FlakeDir == "" {
		d.FlakeDir = "."
	}
	return d, validate(d)
}

var (
	namePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	obsRef      = regexp.MustCompile(`\.observations\.([A-Za-z_][A-Za-z0-9_]*)`)
	fieldRef    = regexp.MustCompile(`(?:^|[^A-Za-z0-9_)])\.([A-Za-z_][A-Za-z0-9_]*)`)
	reserved    = []string{"observations", "targetRepo", "recipeSource"}
)

func validate(d records.RecipeDefinition) error {
	var errs []error
	bad := func(f string, a ...any) { errs = append(errs, fmt.Errorf(f, a...)) }
	if d.FlakeConfiguration == "" {
		bad("flakeConfiguration is required")
	}
	if !filepath.IsLocal(d.FlakeDir) {
		bad("flakeDir must stay inside the repository")
	}
	for n, f := range d.Fields {
		if !namePattern.MatchString(n) || slices.Contains(reserved, n) {
			bad("field name %q is not usable in templates", n)
		}
		switch f.Type {
		case "text", "boolean":
		case "select", "multiselect":
			if f.Values == nil {
				bad("field %s needs values", n)
			}
		default:
			bad("field %s has unknown type %q", n, f.Type)
		}
	}
	for n, o := range d.Observations {
		if !namePattern.MatchString(n) {
			bad("observation name %q is not usable in templates", n)
		}
		switch o.Type {
		case ClusterHosts, ClusterRepos:
		case HostDisks, HostHardware, HostAgeKey:
			if o.Host == "" {
				bad("observation %s needs a host", n)
			}
		case RepoCommand:
			if o.Repo == nil || o.Cmd == "" {
				bad("observation %s needs repo and cmd", n)
			}
		case RepoFile:
			if o.Repo == nil || o.Path == "" {
				bad("observation %s needs repo and path", n)
			}
		default:
			bad("observation %s has unknown type %q", n, o.Type)
		}
	}
	for n, o := range d.Outputs {
		set := 0
		for _, on := range []bool{o.Template != "", o.Raw != "", o.UpdateSops != nil} {
			if on {
				set++
			}
		}
		if set != 1 {
			bad("output %s needs exactly one of template, raw or updateSops", n)
		}
	}
	return errors.Join(append(errs, cycle(d))...)
}

// refs finds which fields and observations a definition mentions.
func refs(d records.RecipeDefinition, v any) []string {
	raw, _ := json.Marshal(v)
	text := string(raw)
	var out []string
	for _, m := range obsRef.FindAllStringSubmatch(text, -1) {
		out = append(out, "observations."+m[1])
	}
	for _, m := range fieldRef.FindAllStringSubmatch(text, -1) {
		if _, ok := d.Fields[m[1]]; ok {
			out = append(out, m[1])
		}
	}
	return out
}

func cycle(d records.RecipeDefinition) error {
	edges := map[string][]string{}
	for n, f := range d.Fields {
		edges[n] = refs(d, f.Values)
	}
	for n, o := range d.Observations {
		edges["observations."+n] = refs(d, o)
	}
	state := map[string]int{}
	var visit func(string, []string) error
	visit = func(n string, trail []string) error {
		trail = append(trail, n)
		if state[n] == 1 {
			return fmt.Errorf("recipe has a cycle: %s", strings.Join(trail, " -> "))
		}
		if state[n] == 2 {
			return nil
		}
		state[n] = 1
		for _, m := range edges[n] {
			if err := visit(m, trail); err != nil {
				return err
			}
		}
		state[n] = 2
		return nil
	}
	var names []string
	for n := range edges {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := visit(n, nil); err != nil {
			return err
		}
	}
	return nil
}

// Input is everything templates can see.
type Input struct {
	Definition   records.RecipeDefinition
	RecipeSource *records.RepoPin
	TargetRepo   records.RepoPin
	Collected    records.Collected
}

func object(v any) map[string]any {
	raw, _ := json.Marshal(v)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}

// Data is the template root.
func (in Input) Data() map[string]any {
	obs := map[string]any{}
	for n, o := range in.Collected.Observations {
		obs[n] = o.Output
	}
	data := map[string]any{"observations": obs, "targetRepo": object(in.TargetRepo)}
	if in.RecipeSource != nil {
		data["recipeSource"] = object(*in.RecipeSource)
	}
	for n, v := range in.Collected.Fields {
		data[n] = v
	}
	return data
}

// Request is an observation with every expression resolved.
type Request struct {
	Type          string         `json:"type"`
	Host          string         `json:"host,omitempty"`
	Repo          map[string]any `json:"repo,omitempty"`
	Path          string         `json:"path,omitempty"`
	Cmd           string         `json:"cmd,omitempty"`
	NoFileSystems bool           `json:"noFileSystems,omitempty"`
}

// Hash identifies the definition and its inputs, so a changed input invalidates
// what was collected before.
func (r Request) Hash() string {
	raw, _ := json.Marshal(r)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func resolve(o records.ObservationDef, data map[string]any) (Request, error) {
	r := Request{Type: o.Type, NoFileSystems: o.NoFileSystems}
	for _, f := range []struct {
		in  string
		out *string
	}{{o.Host, &r.Host}, {o.Path, &r.Path}, {o.Cmd, &r.Cmd}} {
		v, err := Eval(f.in, data)
		if err != nil {
			return r, err
		}
		*f.out = fmt.Sprint(v)
	}
	if o.Repo != nil {
		v, err := Eval(o.Repo, data)
		if err != nil {
			return r, err
		}
		m, ok := v.(map[string]any)
		if !ok {
			return r, errors.New("repo must be a repository reference")
		}
		r.Repo = m
	}
	return r, nil
}

// Missing returns the observations that can be collected now.
func (in Input) Missing() map[string]Request {
	data := in.Data()
	out := map[string]Request{}
	for n, o := range in.Definition.Observations {
		if _, have := in.Collected.Observations[n]; have {
			continue
		}
		if r, err := resolve(o, data); err == nil {
			out[n] = r
		}
	}
	return out
}

func scalar(v any) bool {
	switch v.(type) {
	case string, float64, bool:
		return true
	}
	return false
}

func options(f records.FieldDef, data map[string]any) ([]records.FieldOption, error) {
	v, err := Eval(f.Values, data)
	if err != nil {
		return nil, err
	}
	list, ok := v.([]any)
	if !ok {
		return nil, errors.New("values is not a list")
	}
	out := []records.FieldOption{}
	for _, item := range list {
		o := records.FieldOption{Value: item}
		scope, isObject := item.(map[string]any)
		if !isObject {
			scope = map[string]any{"value": item}
		}
		if f.OptionValue != "" {
			if o.Value, err = Eval(f.OptionValue, scope); err != nil {
				return nil, err
			}
		}
		if !scalar(o.Value) {
			return nil, errors.New("options are objects; set optionValue")
		}
		o.Label = fmt.Sprint(o.Value)
		if f.OptionLabel != "" {
			l, err := Eval(f.OptionLabel, scope)
			if err != nil {
				return nil, err
			}
			o.Label = fmt.Sprint(l)
		}
		out = append(out, o)
	}
	return out, nil
}

func check(f records.FieldDef, v any, opts []records.FieldOption) error {
	allowed := func(v any) bool {
		return slices.ContainsFunc(opts, func(o records.FieldOption) bool { return reflect.DeepEqual(o.Value, v) })
	}
	switch f.Type {
	case "text":
		if s, ok := v.(string); !ok || s == "" && !f.Optional {
			return errors.New("text is required")
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return errors.New("must be true or false")
		}
	case "select":
		if !allowed(v) {
			return fmt.Errorf("%v is not an available choice", v)
		}
	case "multiselect":
		list, ok := v.([]any)
		if !ok {
			return errors.New("must be a list")
		}
		for _, e := range list {
			if !allowed(e) {
				return fmt.Errorf("%v is not an available choice", e)
			}
		}
	}
	return nil
}

// Fields returns the form state in name order.
func (in Input) Fields() []records.FieldState {
	data := in.Data()
	out := []records.FieldState{}
	for n, f := range in.Definition.Fields {
		s := records.FieldState{Name: n, Type: f.Type}
		var opts []records.FieldOption
		if f.Type == "select" || f.Type == "multiselect" {
			var err error
			if opts, err = options(f, data); errors.Is(err, ErrPending) {
				s.Loading, s.Problem = true, err.Error()
			} else if err != nil {
				s.Problem = err.Error()
			}
			s.Options = opts
		}
		v, have := in.Collected.Fields[n]
		if have {
			s.Value = v
			if s.Problem == "" {
				if err := check(f, v, opts); err != nil {
					s.Problem = err.Error()
				}
			}
		} else if s.Problem == "" && !f.Optional {
			s.Problem = "a value is required"
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Prune removes collected values that no longer hold, repeating until nothing
// changes: a new target host drops its disks, which drops the chosen disk.
func (in *Input) Prune() {
	for {
		changed := false
		data := in.Data()
		for n, o := range in.Collected.Observations {
			def, ok := in.Definition.Observations[n]
			r, err := resolve(def, data)
			if !ok || err != nil || r.Hash() != o.InputHash {
				delete(in.Collected.Observations, n)
				changed = true
			}
		}
		for n := range in.Collected.Fields {
			if _, ok := in.Definition.Fields[n]; !ok {
				delete(in.Collected.Fields, n)
				changed = true
			}
		}
		if !changed {
			for _, f := range in.Fields() {
				if _, have := in.Collected.Fields[f.Name]; have && f.Problem != "" {
					delete(in.Collected.Fields, f.Name)
					changed = true
				}
			}
		}
		if !changed {
			return
		}
	}
}

// Submit merges new field values. Invalid new values are refused; older values
// they invalidate are dropped.
func (in *Input) Submit(fields map[string]any) error {
	in.Collected.Fields = cloneMap(in.Collected.Fields)
	in.Collected.Observations = cloneMap(in.Collected.Observations)
	raw, _ := json.Marshal(fields)
	var typed map[string]any
	_ = json.Unmarshal(raw, &typed)
	for n, v := range typed {
		if _, ok := in.Definition.Fields[n]; !ok {
			return fmt.Errorf("the recipe has no field %q", n)
		}
		in.Collected.Fields[n] = v
	}
	for n, f := range in.Definition.Fields {
		if _, have := in.Collected.Fields[n]; !have && f.Default != nil {
			in.Collected.Fields[n] = f.Default
		}
	}
	before := map[string]string{}
	for _, f := range in.Fields() {
		before[f.Name] = f.Problem
	}
	in.Prune()
	for n := range typed {
		if _, kept := in.Collected.Fields[n]; !kept {
			why := before[n]
			if why == "" {
				why = "depends on a value that changed"
			}
			return fmt.Errorf("field %s: %s", n, why)
		}
	}
	return nil
}

func cloneMap[V any](m map[string]V) map[string]V {
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// Pending explains what still blocks rendering.
func (in Input) Pending() map[string]string {
	out := map[string]string{}
	for _, f := range in.Fields() {
		if f.Problem != "" {
			out[f.Name] = f.Problem
		}
	}
	data := in.Data()
	for n, o := range in.Definition.Observations {
		if _, have := in.Collected.Observations[n]; !have {
			why := "not collected yet"
			if _, err := resolve(o, data); err != nil {
				why = err.Error()
			}
			out["observations."+n] = why
		}
	}
	return out
}

// Render evaluates every output. read returns existing repository files.
// Nothing is returned unless all outputs succeed.
func (in Input) Render(read func(name string) (string, error)) (map[string]string, error) {
	if p := in.Pending(); len(p) > 0 {
		return nil, fmt.Errorf("configuration is incomplete: %v", p)
	}
	data := in.Data()
	files := map[string]string{}
	for pattern, o := range in.Definition.Outputs {
		n, err := Text(pattern, data)
		if err != nil {
			return nil, fmt.Errorf("output %s: %w", pattern, err)
		}
		n = path.Clean(n)
		if !filepath.IsLocal(n) || n == "." || strings.HasPrefix(n, ".git/") {
			return nil, fmt.Errorf("output %s leaves the repository", n)
		}
		if _, dup := files[n]; dup {
			return nil, fmt.Errorf("two outputs write %s", n)
		}
		var content string
		switch {
		case o.Template != "":
			// The template may itself come from an observation; its result is final.
			var source any
			if source = o.Template; single.MatchString(o.Template) {
				source, err = Eval(o.Template, data)
			}
			if err == nil {
				content, err = Text(fmt.Sprint(source), data)
			}
		case o.Raw != "":
			var v any
			if v, err = Eval(o.Raw, data); err == nil && !scalar(v) {
				err = errors.New("raw content is not text")
			}
			content = fmt.Sprint(v)
		default:
			content, err = updateSops(*o.UpdateSops, n, data, read)
		}
		if err != nil {
			return nil, fmt.Errorf("output %s: %w", n, err)
		}
		files[n] = content
	}
	return files, nil
}

// FlakeConfiguration is known once its fields are.
func (in Input) FlakeConfiguration() (string, error) {
	return Text(in.Definition.FlakeConfiguration, in.Data())
}

// Detach replaces recipeSource references with an explicit pin, so an edited
// copy keeps working without tracking its origin.
func Detach(d records.RecipeDefinition, source records.RepoPin) records.RecipeDefinition {
	out := d
	out.Observations = cloneMap(d.Observations)
	for n, o := range out.Observations {
		if s, ok := o.Repo.(string); ok {
			if m := single.FindStringSubmatch(s); m != nil && m[1] == ".recipeSource" {
				o.Repo = object(source)
				out.Observations[n] = o
			}
		}
	}
	return out
}

// SourceFiles lists files a tracked recipe reads from its own repository.
func SourceFiles(d records.RecipeDefinition) []string {
	var out []string
	for _, o := range d.Observations {
		s, ok := o.Repo.(string)
		if !ok || o.Type != RepoFile || strings.Contains(o.Path, "{{") {
			continue
		}
		if m := single.FindStringSubmatch(s); m != nil && m[1] == ".recipeSource" {
			out = append(out, o.Path)
		}
	}
	sort.Strings(out)
	return out
}
