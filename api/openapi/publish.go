package openapi

import (
	"bytes"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Publish merges the joined request document (p1-staged.yaml) into the
// bundled first-live document and returns the published contract,
// api/openapi.yaml. It makes the same merge as httpapi.NewWithContracts, so the
// file and the document a server returns from GET /api/v1/openapi.json agree:
// paths, webhooks and components are added in source order, refs to
// first-live.yaml#/ become local, and each x-enum-extensions entry appends its
// values and Go names to the published enum. The first-live info, servers and
// security stay. A path, webhook or enum value that both define, or a
// component defined differently, is an error.
func Publish(live, requests []byte) ([]byte, error) {
	liveRoot, err := mappingRoot(live, "first-live")
	if err != nil {
		return nil, err
	}
	draft, err := mappingRoot(requests, "requests")
	if err != nil {
		return nil, err
	}
	expand(draft)
	localRefs(draft)
	for _, key := range []string{"openapi", "security"} {
		if a, b := field(liveRoot, key), field(draft, key); a == nil || b == nil || !sameValue(a, b) {
			return nil, fmt.Errorf("publish: the documents have another %s", key)
		}
	}
	for _, key := range []string{"paths", "webhooks"} {
		if from := field(draft, key); from != nil {
			if err := mergeInto(liveRoot, key, from, nil); err != nil {
				return nil, fmt.Errorf("publish: %w", err)
			}
		}
	}
	if from := field(draft, "components"); from != nil {
		components := ensureMapping(liveRoot, "components")
		for i := 0; i < len(from.Content); i += 2 {
			kind := from.Content[i].Value
			prefix := "#/components/" + kind + "/"
			// A member that only refers to the published one of the same name is already there.
			same := func(name string) func(a, b *yaml.Node) bool {
				return func(_, b *yaml.Node) bool {
					ref := field(b, "$ref")
					return len(b.Content) == 2 && ref != nil && ref.Value == prefix+name
				}
			}
			if err := mergeInto(components, kind, from.Content[i+1], same); err != nil {
				return nil, fmt.Errorf("publish: components.%w", err)
			}
		}
	}
	if extensions := field(draft, EnumExtensions); extensions != nil {
		if err := extendEnums(liveRoot, extensions); err != nil {
			return nil, fmt.Errorf("publish: %w", err)
		}
	}

	var out bytes.Buffer
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if err := encoder.Encode(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{liveRoot}}); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func mappingRoot(source []byte, name string) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(source, &doc); err != nil {
		return nil, fmt.Errorf("publish: %s: %w", name, err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("publish: %s is not a mapping", name)
	}
	return doc.Content[0], nil
}

// localRefs rewrites refs into first-live.yaml as refs into this document.
func localRefs(n *yaml.Node) {
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if key, value := n.Content[i], n.Content[i+1]; key.Value == "$ref" && value.Kind == yaml.ScalarNode {
				value.Value = strings.Replace(value.Value, "first-live.yaml#/", "#/", 1)
			}
		}
	}
	for _, child := range n.Content {
		localRefs(child)
	}
}

func ensureMapping(parent *yaml.Node, key string) *yaml.Node {
	if existing := field(parent, key); existing != nil {
		return existing
	}
	created := &yaml.Node{Kind: yaml.MappingNode}
	parent.Content = append(parent.Content, scalar(key), created)
	return created
}

// mergeInto appends the members of from to parent[key], creating it. A member
// that is already there is an error, unless same(name) says it is equivalent.
func mergeInto(parent *yaml.Node, key string, from *yaml.Node, same func(string) func(a, b *yaml.Node) bool) error {
	if from.Kind != yaml.MappingNode {
		return fmt.Errorf("%s is not a mapping", key)
	}
	existing := ensureMapping(parent, key)
	for i := 0; i < len(from.Content); i += 2 {
		name, value := from.Content[i].Value, from.Content[i+1]
		if previous := field(existing, name); previous != nil {
			if same == nil || !same(name)(previous, value) {
				return fmt.Errorf("%s %q is already published", key, name)
			}
			continue
		}
		existing.Content = append(existing.Content, from.Content[i], value)
	}
	return nil
}

// extendEnums applies x-enum-extensions to the published enums.
func extendEnums(root, extensions *yaml.Node) error {
	if extensions.Kind != yaml.MappingNode {
		return fmt.Errorf("%s is not a mapping", EnumExtensions)
	}
	for i := 0; i < len(extensions.Content); i += 2 {
		pointer, added := extensions.Content[i].Value, extensions.Content[i+1]
		target := resolve(root, pointer)
		enum := field(target, "enum")
		if enum == nil || enum.Kind != yaml.SequenceNode {
			return fmt.Errorf("%s: %q is not a published enum", EnumExtensions, pointer)
		}
		names := field(target, "x-enum-varnames")
		if added.Kind != yaml.SequenceNode || len(added.Content) == 0 {
			return fmt.Errorf("%s: %q adds no values", EnumExtensions, pointer)
		}
		for _, entry := range added.Content {
			value, name := field(entry, "value"), field(entry, "varname")
			if value == nil || name == nil || value.Value == "" || name.Value == "" || len(entry.Content) != 4 {
				return fmt.Errorf("%s: %q needs exactly a value and a varname", EnumExtensions, pointer)
			}
			for _, listed := range enum.Content {
				if listed.Value == value.Value {
					return fmt.Errorf("%s: %q already lists %q", EnumExtensions, pointer, value.Value)
				}
			}
			enum.Content = append(enum.Content, scalar(value.Value))
			if names != nil {
				names.Content = append(names.Content, scalar(name.Value))
			}
		}
	}
	return nil
}

// resolve follows a #/components/… pointer.
func resolve(root *yaml.Node, pointer string) *yaml.Node {
	path, ok := strings.CutPrefix(pointer, "#/components/")
	if !ok {
		return nil
	}
	node := field(root, "components")
	for _, part := range strings.Split(path, "/") {
		node = field(node, strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~"))
	}
	return node
}
