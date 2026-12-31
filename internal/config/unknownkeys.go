package config

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// refuseUnknownBlockKeys refuses a key of broker:, manager: or a workers[],
// templates[] or rooms[] entry that the config does not have, at any depth.
// A misspelt limit (`egres: closed`) would leave an agent with more than its
// operator wrote, a misspelt room key (`member:`) a room with other parties,
// and a key of another version (`llm_auth:`) a different way to pay for the
// model. b has already been parsed into an App.
func refuseUnknownBlockKeys(b []byte) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	type block struct {
		key string
		typ reflect.Type
	}
	for _, m := range []block{{"broker", reflect.TypeFor[Broker]()}, {"manager", reflect.TypeFor[Manager]()}} {
		if _, v := keyIn(doc.Content[0], m.key); v != nil {
			if err := unknownKey(v, m.typ, m.key); err != nil {
				return err
			}
		}
	}
	for _, l := range []block{{"workers", reflect.TypeFor[Worker]()}, {"templates", reflect.TypeFor[Template]()}, {"rooms", reflect.TypeFor[Room]()}} {
		// keyIn follows merge keys, so a list brought in by a top-level
		// merge is checked too.
		_, list := keyIn(doc.Content[0], l.key)
		if list == nil || list.Kind != yaml.SequenceNode {
			continue
		}
		for i, item := range list.Content {
			who := fmt.Sprintf("%s[%d]", l.key, i)
			if item = deref(item); item.Kind == yaml.MappingNode {
				if n := mapValue(item, "name"); n != nil && n.Value != "" {
					who = l.key + "[" + n.Value + "]"
				}
			}
			if err := unknownKey(item, l.typ, who); err != nil {
				return err
			}
		}
	}
	return nil
}

// appTopKeys are the top-level keys of an instance's config: App's yaml
// names, read from the struct so the list cannot drift from it.
var appTopKeys = func() []string {
	var keys []string
	typ := reflect.TypeFor[App]()
	for i := range typ.NumField() {
		if k, _, _ := strings.Cut(typ.Field(i).Tag.Get("yaml"), ","); k != "" && k != "-" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}()

// refuseUnknownTopKeys refuses a top-level key of an instance's config that
// App does not have, merge keys followed, as checkHubTopKeys does for a
// hub. A key that starts with "x-" is allowed and ignored: a place for
// anchors that other keys merge in. A key that is not a plain scalar (an
// alias, or a complex key) is refused before its name is read.
func refuseUnknownTopKeys(b []byte) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return err
	}
	if len(doc.Content) == 0 {
		return nil
	}
	return unknownTopKey(deref(doc.Content[0]), 0)
}

func unknownTopKey(m *yaml.Node, depth int) error {
	if depth > maxMergeDepth {
		return errors.New("config: the top level's merge keys nest too deep")
	}
	if m.Kind != yaml.MappingNode {
		return fmt.Errorf("config: the top level (line %d) must be a map", m.Line)
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		switch {
		case k.Kind != yaml.ScalarNode:
			return fmt.Errorf("config: line %d: a top-level key is an alias or not a plain word", k.Line)
		case isMerge(k):
			merged := []*yaml.Node{v}
			if d := deref(v); d.Kind == yaml.SequenceNode {
				merged = d.Content
			}
			for _, mm := range merged {
				if err := unknownTopKey(deref(mm), depth+1); err != nil {
					return err
				}
			}
		case strings.HasPrefix(k.Value, "x-"):
		case !slices.Contains(appTopKeys, k.Value):
			return fmt.Errorf("config: unknown top-level key %q (line %d); keys are %s", k.Value, k.Line, strings.Join(appTopKeys, ", "))
		}
	}
	return nil
}

// isMerge reports a key the decoder merges by: the tag alone is not one.
func isMerge(k *yaml.Node) bool {
	return k.Kind == yaml.ScalarNode && k.Tag == "!!merge" && k.Value == "<<"
}

// deref follows an alias to the node it names.
func deref(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

// unknownKey looks for a key under n that typ has no field for. A type that
// decodes itself checks its own keys.
func unknownKey(n *yaml.Node, typ reflect.Type, who string) error {
	n = deref(n)
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if reflect.PointerTo(typ).Implements(reflect.TypeFor[yaml.Unmarshaler]()) {
		return nil
	}
	switch {
	case n.Kind == yaml.SequenceNode && typ.Kind() == reflect.Slice:
		for i, c := range n.Content {
			if err := unknownKey(c, typ.Elem(), fmt.Sprintf("%s[%d]", who, i)); err != nil {
				return err
			}
		}
	case n.Kind == yaml.MappingNode && typ.Kind() == reflect.Struct:
		fields := map[string]reflect.Type{}
		var keys []string
		for i := range typ.NumField() {
			f := typ.Field(i)
			if k, _, _ := strings.Cut(f.Tag.Get("yaml"), ","); k != "" && k != "-" {
				fields[k] = f.Type
				keys = append(keys, k)
			}
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			// The decoder reads an alias used as a key as the anchor's value.
			k, v := deref(n.Content[i]), n.Content[i+1]
			if isMerge(k) {
				merged := []*yaml.Node{v}
				if d := deref(v); d.Kind == yaml.SequenceNode {
					merged = d.Content
				}
				for _, m := range merged {
					if err := unknownKey(m, typ, who); err != nil {
						return err
					}
				}
				continue
			}
			ft, ok := fields[k.Value]
			if !ok {
				slices.Sort(keys)
				return fmt.Errorf("config: %s has unknown key %q (line %d); keys are %s", who, k.Value, n.Content[i].Line, strings.Join(keys, ", "))
			}
			if err := unknownKey(v, ft, who+"."+k.Value); err != nil {
				return err
			}
		}
	}
	return nil
}

// keyIn finds key in the mapping m, through aliases and merge keys, and
// returns its key node and its value (dereferenced); nil when m is not a
// mapping or has no such key.
func keyIn(m *yaml.Node, key string) (k, v *yaml.Node) {
	return keyInDepth(m, key, 0)
}

// maxMergeDepth bounds the merge keys keyIn follows, so a merge that names
// its own mapping cannot recurse without end.
const maxMergeDepth = 16

func keyInDepth(m *yaml.Node, key string, depth int) (k, v *yaml.Node) {
	m = deref(m)
	if depth > maxMergeDepth {
		return nil, nil
	}
	if m == nil || m.Kind != yaml.MappingNode {
		return nil, nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if kn := deref(m.Content[i]); kn != nil && kn.Value == key && !isMerge(kn) {
			return m.Content[i], deref(m.Content[i+1])
		}
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if !isMerge(m.Content[i]) {
			continue
		}
		src := []*yaml.Node{m.Content[i+1]}
		if d := deref(m.Content[i+1]); d != nil && d.Kind == yaml.SequenceNode {
			src = d.Content
		}
		for _, s := range src {
			if k, v := keyInDepth(s, key, depth+1); k != nil {
				return k, v
			}
		}
	}
	return nil, nil
}

func mapValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}
