package config

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// refuseUnknownAgentKeys refuses a key of a workers[] or templates[] entry
// that the config does not have, at any depth. The rest of the file ignores
// one, but here a misspelt limit (`egres: closed`) would leave an agent with
// more than its operator wrote. b has already been parsed into an App.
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
	}{{"workers", reflect.TypeFor[Worker]()}, {"templates", reflect.TypeFor[Template]()}} {
		list := deref(mapValue(doc.Content[0], l.key))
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
