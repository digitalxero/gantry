// Package selector compiles the same label query for fleet views, plans and pushes.
package selector

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
	"k8s.io/apimachinery/pkg/util/validation"
)

type Builder interface {
	WithYAML([]byte) Builder
	Build() (Selector, error)
}

type Selector interface {
	Matches(map[string]string) bool
	Requirements() map[string][]string
}

type query struct {
	source []byte
	rules  map[string][]string
}

func New() Builder { return &query{} }

func (q *query) WithYAML(data []byte) Builder {
	q.source = bytes.Clone(data)
	return q
}

// Build accepts only a single, explicit "selector" mapping. In particular,
// implicit YAML booleans and numbers never become strings behind the user's back.
func (q *query) Build() (Selector, error) {
	if len(q.source) > 65536 {
		return nil, errors.New("selector exceeds 64 KiB")
	}
	d := yaml.NewDecoder(bytes.NewReader(q.source))
	var doc yaml.Node
	if err := d.Decode(&doc); err != nil {
		return nil, errors.New("expected selector YAML")
	}
	if err := d.Decode(new(yaml.Node)); err != io.EOF {
		return nil, errors.New("supply exactly one YAML document")
	}
	root := doc.Content[0]
	if !mapping(root) || len(root.Content) != 2 || !literal(root.Content[0]) || root.Content[0].Value != "selector" {
		return nil, errors.New("expected selector as the only top-level field")
	}
	labels := root.Content[1]
	if !mapping(labels) || len(labels.Content) == 0 {
		return nil, errors.New("choose at least one target label")
	}
	rules := make(map[string][]string)
	for i := 0; i < len(labels.Content); i += 2 {
		k, v := labels.Content[i], labels.Content[i+1]
		if !literal(k) || !validKey(k.Value) {
			return nil, fmt.Errorf("invalid label key on line %d", k.Line)
		}
		if _, ok := rules[k.Value]; ok {
			return nil, fmt.Errorf("duplicate label %q, use a list of values", k.Value)
		}
		nodes := []*yaml.Node{v}
		if v.Kind == yaml.SequenceNode && v.ShortTag() == "!!seq" && v.Anchor == "" {
			nodes = v.Content
		}
		if len(nodes) == 0 {
			return nil, fmt.Errorf("no values for %q", k.Value)
		}
		values := make([]string, 0, len(nodes))
		for _, n := range nodes {
			if !literal(n) || !validValue(n.Value) {
				return nil, fmt.Errorf("invalid label for %q, quote numbers and booleans", k.Value)
			}
			values = append(values, n.Value)
		}
		slices.Sort(values)
		rules[k.Value] = slices.Compact(values)
	}
	q.rules = rules
	return q, nil
}

func mapping(n *yaml.Node) bool {
	return n.Kind == yaml.MappingNode && n.ShortTag() == "!!map" && n.Anchor == ""
}
func literal(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.ShortTag() == "!!str" && n.Anchor == ""
}
func validValue(v string) bool { return v != "" && len(validation.IsValidLabelValue(v)) == 0 }
func validKey(k string) bool   { return len(validation.IsQualifiedName(k)) == 0 }

func (q *query) Matches(labels map[string]string) bool {
	for key, values := range q.rules {
		if _, ok := slices.BinarySearch(values, labels[key]); !ok {
			return false
		}
	}
	return len(q.rules) > 0
}

func (q *query) Requirements() map[string][]string {
	out := maps.Clone(q.rules)
	for k, v := range out {
		out[k] = slices.Clone(v)
	}
	return out
}

// Labels adds cluster identity and the optional, explicitly configured project
// derivation. Role grants never consult these labels.
func Labels(id string, raw map[string]string, trimSuffixes []string) (map[string]string, error) {
	if !validValue(id) {
		return nil, errors.New("invalid cluster ID")
	}
	result := map[string]string{"cluster": id}
	for key, value := range raw {
		if key == "cluster" || !validKey(key) || !validValue(value) {
			return nil, fmt.Errorf("invalid or reserved label %q", key)
		}
		result[key] = value
	}
	if len(trimSuffixes) > 0 && result["project"] == "" {
		project := result["environment"]
		for _, s := range trimSuffixes {
			project = strings.TrimSuffix(project, s)
		}
		if project != "" {
			if !validValue(project) {
				return nil, errors.New("invalid project derived from environment")
			}
			result["project"] = project
		}
	}
	return result, nil
}
