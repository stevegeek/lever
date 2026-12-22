package config

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// refuseUnknownAgentKeys refuses a key of a workers[], templates[] or
// rooms[] entry that the config does not have, at any depth. The rest of
// the file ignores one, but here a misspelt limit (`egres: closed`) would
// leave an agent with more than its operator wrote, and a misspelt room key
// (`member:`) a room with other parties. b has already been parsed into an
// App.
func refuseUnknownAgentKeys(b []byte) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	for _, l := range []struct {
		key string
		typ reflect.Type
	}{{"workers", reflect.TypeFor[Worker]()}, {"templates", reflect.TypeFor[Template]()}, {"rooms", reflect.TypeFor[Room]()}} {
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
// alias, or a complex key) is refused before its name is read. Removed keys
// are refused by name before this runs (refuseRemovedKeys).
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
		case k.Tag == "!!merge":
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
			k, v := n.Content[i], n.Content[i+1]
			if k.Tag == "!!merge" {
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
			if !ok && typ == reflect.TypeFor[Worker]() && k.Value == "egress" {
				return fmt.Errorf("config: %s sets egress (line %d): only a template (templates[].egress) or the whole instance (the top-level egress) has one; a worker follows the instance's", who, k.Line)
			}
			if !ok {
				slices.Sort(keys)
				return fmt.Errorf("config: %s has unknown key %q (line %d); keys are %s", who, k.Value, k.Line, strings.Join(keys, ", "))
			}
			if err := unknownKey(v, ft, who+"."+k.Value); err != nil {
				return err
			}
		}
	}
	return nil
}
