package recipe

import (
	"errors"
	"strings"
	"testing"

	"nixmox/internal/records"
)

const definition = `
flakeDir: .
flakeConfiguration: "{{ .Name }}"
fields:
  Name: {type: text}
  Secure: {type: boolean, default: true}
  Modules: {type: multiselect, values: "{{ .observations.modules }}"}
  TargetHost: {type: select, values: "{{ .observations.hosts }}", optionValue: "{{ .id }}", optionLabel: "{{ .name }} ({{ .id }})"}
  Disk: {type: select, values: "{{ .observations.disks }}", optionValue: "{{ .device }}"}
observations:
  hosts: {type: clusterHosts}
  modules: {type: repoCommand, repo: "{{ .targetRepo }}", cmd: list}
  disks: {type: hostDisks, host: "{{ .TargetHost }}"}
  template: {type: repoFile, repo: "{{ .recipeSource }}", path: a.tmpl}
outputs:
  "hosts/{{ .Name }}/a.nix": {template: "{{ .observations.template }}"}
  .sops.yaml: {updateSops: {key: age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p, anchorValue: "{{ .Name }}", rules: [secrets/secrets.yaml]}}
`

func input(t *testing.T) *Input {
	d, err := Parse(definition)
	if err != nil {
		t.Fatal(err)
	}
	return &Input{Definition: d, RecipeSource: &records.RepoPin{ID: "r", SHA: "s"}, TargetRepo: records.RepoPin{ID: "t", SHA: "1"}}
}

func (in *Input) observe(t *testing.T, name string, output any) {
	r, ok := in.Missing()[name]
	if !ok {
		t.Fatalf("%s cannot be collected; missing: %v", name, in.Missing())
	}
	in.Collected.Observations[name] = records.Observation{InputHash: r.Hash(), Output: output}
}

func complete(t *testing.T) *Input {
	in := input(t)
	if err := in.Submit(map[string]any{"Name": "{{ .evil }}x"}); err != nil {
		t.Fatal(err)
	}
	in.observe(t, "hosts", []any{map[string]any{"id": "n1", "name": "a"}, map[string]any{"id": "n2", "name": "b"}})
	in.observe(t, "modules", []any{"base", "gaming"})
	in.observe(t, "template", "{{ range .Modules }}[{{ . }}]{{ end }} {{ .Secure }} {{ nix .Name }}")
	if err := in.Submit(map[string]any{"TargetHost": "n1", "Modules": []string{"gaming"}}); err != nil {
		t.Fatal(err)
	}
	in.observe(t, "disks", []any{map[string]any{"device": "/dev/a"}})
	if err := in.Submit(map[string]any{"Disk": "/dev/a", "Name": "host1"}); err != nil {
		t.Fatal(err)
	}
	return in
}

func TestRender(t *testing.T) {
	in := complete(t)
	files, err := in.Render(func(string) (string, error) {
		return "keys:\n  - &old age1old\ncreation_rules:\n  - path_regex: secrets/.*\n    key_groups:\n      - age:\n          - *old\n", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := files["hosts/host1/a.nix"]; got != `[gaming] true "host1"` {
		t.Fatalf("rendered %q", got)
	}
	if s := files[".sops.yaml"]; !strings.Contains(s, "&host1 age1ql3") || !strings.Contains(s, "- *old") || !strings.Contains(s, "- *host1") {
		t.Fatalf("sops:\n%s", s)
	}
}

func TestInvalidation(t *testing.T) {
	in := complete(t)
	if err := in.Submit(map[string]any{"TargetHost": "n2"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := in.Collected.Fields["Disk"]; ok {
		t.Fatal("the disk of another host survived")
	}
	if _, ok := in.Collected.Observations["modules"]; !ok {
		t.Fatal("an unrelated observation was dropped")
	}
	if err := in.Submit(map[string]any{"Disk": "/dev/a"}); err == nil {
		t.Fatal("a disk was accepted before disks were collected")
	}
	in = complete(t)
	in.TargetRepo.SHA = "2"
	in.Prune()
	if _, ok := in.Collected.Observations["modules"]; ok {
		t.Fatal("a new pin kept old modules")
	}
}

func TestRefusals(t *testing.T) {
	in := complete(t)
	for name, f := range map[string]map[string]any{
		"unknown choice": {"Modules": []string{"nope"}}, "wrong type": {"Secure": "true"}, "unknown field": {"X": 1}, "empty": {"Name": ""},
	} {
		c := *in
		if err := c.Submit(f); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	cyclic := `
flakeConfiguration: x
fields: {A: {type: select, values: "{{ .observations.o }}"}}
observations: {o: {type: hostDisks, host: "{{ .A }}"}}
`
	if _, err := Parse(cyclic); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("cycle: %v", err)
	}
	in.Definition.Outputs["hosts/host1/./a.nix"] = records.OutputDef{Raw: "x"}
	if _, err := in.Render(func(string) (string, error) { return "", errors.New("none") }); err == nil || !strings.Contains(err.Error(), "two outputs") {
		t.Fatalf("collision: %v", err)
	}
}

func TestTypedValues(t *testing.T) {
	data := map[string]any{"list": []any{"a"}, "yes": true, "text": "{{ .list }}"}
	if v, _ := Eval("{{ .list }}", data); len(v.([]any)) != 1 {
		t.Fatal("list became text")
	}
	if v, _ := Eval("{{ .yes }}", data); v != true {
		t.Fatal("boolean became text")
	}
	if v, _ := Eval("<{{ .text }}>", data); v != "<{{ .list }}>" {
		t.Fatalf("user text was evaluated: %v", v)
	}
	if _, err := Eval("a {{ .none }}", data); !errors.Is(err, ErrPending) {
		t.Fatalf("missing key: %v", err)
	}
}
