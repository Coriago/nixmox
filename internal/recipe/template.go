// Package recipe evaluates recipe definitions: typed template expressions, field
// options, staleness of observations, and rendered files. It performs no I/O.
package recipe

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"text/template"
)

// ErrPending means an expression needs a value that is not known yet.
var ErrPending = errors.New("waiting for a value")

type pending struct{ what string }

func (p pending) Error() string        { return "waiting for " + p.what }
func (p pending) Is(target error) bool { return target == ErrPending }

// single matches a string that is exactly one path expression.
var single = regexp.MustCompile(`^\s*\{\{-?\s*((?:\.[A-Za-z_][A-Za-z0-9_]*)+)\s*-?\}\}\s*$`)

var functions = template.FuncMap{
	"join":  func(sep string, v any) string { return strings.Join(strs(v), sep) },
	"lower": strings.ToLower,
	"json": func(v any) (string, error) {
		b, err := json.Marshal(v)
		return string(b), err
	},
	// nix quotes a value as a Nix string literal.
	"nix": func(v any) string {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `${`, `\${`, "\n", `\n`).Replace(fmt.Sprint(v)) + `"`
	},
	"indent": func(n int, s string) string {
		return strings.ReplaceAll(s, "\n", "\n"+strings.Repeat(" ", n))
	},
}

func strs(v any) []string {
	list, _ := v.([]any)
	out := make([]string, len(list))
	for i, e := range list {
		out[i] = fmt.Sprint(e)
	}
	return out
}

// Eval evaluates a definition value. A lone expression keeps the type of what it
// names; mixed text becomes a string. Results are never evaluated again, so
// template syntax inside user input stays literal.
func Eval(v any, data map[string]any) (any, error) {
	switch v := v.(type) {
	case string:
		if m := single.FindStringSubmatch(v); m != nil {
			return lookup(m[1], data)
		}
		if !strings.Contains(v, "{{") {
			return v, nil
		}
		return Text(v, data)
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			r, err := Eval(e, data)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	case map[string]any:
		out := map[string]any{}
		for k, e := range v {
			r, err := Eval(e, data)
			if err != nil {
				return nil, err
			}
			out[k] = r
		}
		return out, nil
	}
	return v, nil
}

func lookup(path string, data map[string]any) (any, error) {
	var cur any = data
	for _, part := range strings.Split(path[1:], ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: %s is not an object", path, part)
		}
		if cur, ok = m[part]; !ok {
			return nil, pending{path}
		}
	}
	return cur, nil
}

// Text executes a Go template to a string. A missing key is an error.
func Text(text string, data map[string]any) (string, error) {
	t, err := template.New("recipe").Funcs(functions).Option("missingkey=error").Parse(text)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := t.Execute(&out, data); err != nil {
		if strings.Contains(err.Error(), "map has no entry for key") {
			key := err.Error()
			key = key[strings.LastIndex(key, "key ")+4:]
			return "", pending{strings.Trim(key, `"`)}
		}
		return "", err
	}
	return out.String(), nil
}
