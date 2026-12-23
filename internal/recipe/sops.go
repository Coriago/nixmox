package recipe

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"

	"nixmox/internal/records"
)

var ageKey = regexp.MustCompile(`^age1[0-9a-z]{58}$`)

// updateSops adds or replaces an anchored age key in .sops.yaml and lists it in
// the creation rules of the given files, keeping everything else.
func updateSops(u records.SopsUpdate, name string, data map[string]any, read func(string) (string, error)) (string, error) {
	key, err := Text(u.Key, data)
	if err != nil {
		return "", err
	}
	anchor, err := Text(u.AnchorValue, data)
	if err != nil {
		return "", err
	}
	if key = strings.TrimSpace(key); !ageKey.MatchString(key) {
		return "", fmt.Errorf("%q is not an age public key", key)
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_-]+$`).MatchString(anchor) {
		return "", fmt.Errorf("%q is not usable as a YAML anchor", anchor)
	}
	text, err := read(name)
	if err != nil {
		text = "keys: []\ncreation_rules: []\n"
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return "", err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return "", fmt.Errorf("%s is not a YAML mapping", name)
	}
	root := doc.Content[0]
	keys := sequence(root, "keys")
	var node *yaml.Node
	for _, k := range keys.Content {
		if k.Anchor == anchor {
			node = k
			node.Value = key
		}
	}
	if node == nil {
		node = &yaml.Node{Kind: yaml.ScalarNode, Value: key, Anchor: anchor}
		keys.Content = append(keys.Content, node)
	}
	rules := sequence(root, "creation_rules")
	for _, r := range u.Rules {
		file, err := Text(r, data)
		if err != nil {
			return "", err
		}
		var rule *yaml.Node
		for _, c := range rules.Content {
			if re := value(c, "path_regex"); re != nil {
				if ok, _ := regexp.MatchString(re.Value, file); ok || re.Value == file {
					rule = c
					break
				}
			}
		}
		if rule == nil {
			rule = &yaml.Node{Kind: yaml.MappingNode}
			set(rule, "path_regex", &yaml.Node{Kind: yaml.ScalarNode, Value: regexp.QuoteMeta(file) + "$"})
			rules.Content = append(rules.Content, rule)
		}
		groups := sequence(rule, "key_groups")
		if len(groups.Content) == 0 {
			groups.Content = append(groups.Content, &yaml.Node{Kind: yaml.MappingNode})
		}
		age := sequence(groups.Content[0], "age")
		present := false
		for _, a := range age.Content {
			present = present || a.Kind == yaml.AliasNode && a.Value == anchor || a.Value == key
		}
		if !present {
			age.Content = append(age.Content, &yaml.Node{Kind: yaml.AliasNode, Value: anchor, Alias: node})
		}
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return "", err
	}
	return out.String(), nil
}

func value(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func set(m *yaml.Node, key string, v *yaml.Node) {
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, v)
}

func sequence(m *yaml.Node, key string) *yaml.Node {
	v := value(m, key)
	if v == nil {
		v = &yaml.Node{Kind: yaml.SequenceNode}
		set(m, key, v)
	}
	if v.Kind != yaml.SequenceNode {
		*v = yaml.Node{Kind: yaml.SequenceNode}
	}
	v.Style = 0
	return v
}
