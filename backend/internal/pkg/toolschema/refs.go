// Package toolschema prepares JSON tool schemas for provider-specific cleaners.
package toolschema

import (
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

const (
	maxDepth = 64
	maxRefs  = 512
	maxNodes = 8192
	maxBytes = 512 << 10
)

type resolver struct {
	root   map[string]any
	active map[string]bool
	refs   int
	nodes  int
	bytes  int
}

// ExpandLocalRefs returns an independent tree. Charge only materialized references
// against the expansion budget, so an expensive branch cannot erase its siblings.
func ExpandLocalRefs(root map[string]any) map[string]any {
	if root == nil {
		return nil
	}
	r := resolver{root: root, active: map[string]bool{"": true}}
	out, _ := r.schema(root, 0, false)
	return out
}

func (r *resolver) lookup(ref string) (map[string]any, string) {
	if !strings.HasPrefix(ref, "#/") || len(ref) > 4096 {
		return nil, ""
	}
	path, err := url.PathUnescape(ref[1:])
	if err != nil || r.active[path] || strings.Count(path, "/") > maxDepth {
		return nil, ""
	}
	var v any = r.root
	for name := range strings.SplitSeq(path[1:], "/") {
		for i := 0; i < len(name); i++ {
			if name[i] == '~' {
				i++
				if i == len(name) || (name[i] != '0' && name[i] != '1') {
					return nil, ""
				}
			}
		}
		name = strings.ReplaceAll(strings.ReplaceAll(name, "~1", "/"), "~0", "~")
		switch node := v.(type) {
		case map[string]any:
			v = node[name]
		case []any:
			i, err := strconv.Atoi(name)
			if err != nil || i < 0 || i >= len(node) || strconv.Itoa(i) != name {
				return nil, ""
			}
			v = node[i]
		default:
			return nil, ""
		}
	}
	target, _ := v.(map[string]any)
	return target, path
}

func (r *resolver) reserve(n, size int) bool {
	r.nodes += n
	r.bytes += size
	return r.nodes <= maxNodes && r.bytes <= maxBytes
}

func (r *resolver) schema(src map[string]any, depth int, expanded bool) (map[string]any, bool) {
	if depth >= maxDepth {
		return map[string]any{"type": "string"}, true
	}
	if expanded && !r.reserve(len(src)+1, 0) {
		return nil, false
	}
	out := make(map[string]any)
	// Sorted traversal makes degradation deterministic at the budget boundary.
	for _, key := range slices.Sorted(maps.Keys(src)) {
		switch key {
		case "$defs", "definitions", "$ref":
			continue
		}
		if expanded && !r.reserve(0, len(key)) {
			return nil, false
		}
		child, ok := r.copy(src[key], key, depth+1, expanded)
		if !ok {
			return nil, false
		}
		out[key] = child
	}
	if ref, exists := src["$ref"]; exists {
		name, _ := ref.(string)
		if r.refs < maxRefs {
			r.refs++
			if target, path := r.lookup(name); target != nil {
				r.active[path] = true
				base, ok := r.schema(target, depth+1, true)
				delete(r.active, path)
				if ok {
					merge(out, base)
				}
			}
		}
		if !hasShape(out) {
			out["type"] = "string"
		}
	}
	// Flatten structural intersections before a provider drops allOf. Pure
	// conditionals remain available to the provider's constraint renderer.
	if branches, ok := out["allOf"].([]any); ok {
		var remaining []any
		for _, branch := range branches {
			if m, ok := branch.(map[string]any); ok && hasShape(m) {
				merge(out, m)
			} else {
				remaining = append(remaining, branch)
			}
		}
		if len(remaining) == 0 {
			delete(out, "allOf")
		} else {
			out["allOf"] = remaining
		}
	}
	return out, true
}

// Only schema positions carry references. A property named "$ref" and object
// literals in default, example, const or enum are data, not schema keywords.
func (r *resolver) copy(v any, key string, depth int, expanded bool) (any, bool) {
	if depth > maxDepth {
		return map[string]any{"type": "string"}, true
	}
	switch x := v.(type) {
	case map[string]any:
		childKey := ""
		switch key {
		case "properties", "patternProperties", "dependentSchemas", "dependencies", "defs":
			childKey = "schema"
		case "schema", "items", "contains", "additionalProperties", "propertyNames", "additionalItems",
			"unevaluatedItems", "unevaluatedProperties", "if", "then", "else", "not", "contentSchema":
			return r.schema(x, depth, expanded)
		}
		if expanded && !r.reserve(len(x), 0) {
			return nil, false
		}
		dst := make(map[string]any, len(x))
		for _, k := range slices.Sorted(maps.Keys(x)) {
			if expanded && !r.reserve(0, len(k)) {
				return nil, false
			}
			value, ok := r.copy(x[k], childKey, depth+1, expanded)
			if !ok {
				return nil, false
			}
			dst[k] = value
		}
		return dst, true
	case []any:
		if expanded && !r.reserve(len(x), 0) {
			return nil, false
		}
		childKey := ""
		switch key {
		case "items", "prefixItems", "oneOf", "anyOf", "allOf":
			childKey = "schema"
		}
		dst := make([]any, len(x))
		for i, item := range x {
			value, ok := r.copy(item, childKey, depth+1, expanded)
			if !ok {
				return nil, false
			}
			dst[i] = value
		}
		return dst, true
	case string:
		if expanded && !r.reserve(0, len(x)) {
			return nil, false
		}
	}
	return v, true
}

func hasShape(m map[string]any) bool {
	for _, k := range []string{"type", "properties", "items", "enum", "const", "anyOf", "oneOf", "allOf", "prefixItems"} {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

// Explicit sibling annotations win; nested properties and requirements compose.
func merge(dst, src map[string]any) {
	for k, v := range src {
		current, exists := dst[k]
		if !exists {
			dst[k] = v
			continue
		}
		switch k {
		case "properties":
			props, _ := current.(map[string]any)
			incoming, _ := v.(map[string]any)
			if props == nil {
				dst[k] = v
				continue
			}
			for name, value := range incoming {
				previous, exists := props[name]
				if !exists {
					props[name] = value
				} else if a, ok := previous.(map[string]any); ok {
					b, _ := value.(map[string]any)
					merge(a, b)
				}
			}
		case "items":
			a, _ := current.(map[string]any)
			b, _ := v.(map[string]any)
			if a != nil {
				merge(a, b)
			}
		case "required":
			a, _ := current.([]any)
			b, _ := v.([]any)
			seen := make(map[string]bool)
			var names []any
			for _, item := range append(a, b...) {
				if name, ok := item.(string); ok && !seen[name] {
					names = append(names, name)
					seen[name] = true
				}
			}
			dst[k] = names
		}
	}
}
