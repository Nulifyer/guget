package npm

import (
	"strings"
)

// yamlNode is a value in the YAML subset pnpm writes: block mappings, block
// sequences of scalars, and scalars. Flow collections ({...}, [...]) are kept
// as their raw text, which is enough for the fields guget reads.
type yamlNode struct {
	scalar string
	isMap  bool
	keys   []string
	values map[string]*yamlNode
	items  []string
}

func (n *yamlNode) get(path ...string) *yamlNode {
	for _, key := range path {
		if n == nil || !n.isMap {
			return nil
		}
		n = n.values[key]
	}
	return n
}

func (n *yamlNode) str(path ...string) string {
	if v := n.get(path...); v != nil {
		return v.scalar
	}
	return ""
}

// list returns the scalars of a block sequence, a one-line flow sequence
// ("[a, 'b']"), or a lone scalar.
func (n *yamlNode) list(path ...string) []string {
	v := n.get(path...)
	if v == nil {
		return nil
	}
	if v.items != nil {
		return v.items
	}
	text := strings.TrimSpace(v.scalar)
	if !strings.HasPrefix(text, "[") || !strings.HasSuffix(text, "]") {
		if text != "" {
			return []string{text}
		}
		return nil
	}
	var out []string
	for _, part := range splitFlow(text[1 : len(text)-1]) {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, unquoteYAML(part))
		}
	}
	return out
}

// splitFlow splits a flow sequence body on commas outside quotes.
func splitFlow(s string) []string {
	var out []string
	var quote byte
	start := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == ',':
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

type yamlLine struct {
	indent int
	text   string
}

// parseYAMLite parses pnpm-lock.yaml, pnpm-workspace.yaml, and .yarnrc.yml.
// It is not a general YAML parser: anchors, multi-line scalars, flow
// mappings, and multiple documents are not supported, and pnpm and yarn do
// not write them.
func parseYAMLite(data []byte) *yamlNode {
	var lines []yamlLine
	for _, raw := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimLeft(raw, " ")
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || trimmed == "---" {
			continue
		}
		lines = append(lines, yamlLine{indent: len(raw) - len(trimmed), text: stripYAMLComment(strings.TrimRight(trimmed, " \t"))})
	}
	root, _ := parseYAMLBlock(lines, 0, -1)
	if root == nil {
		root = &yamlNode{isMap: true, values: map[string]*yamlNode{}}
	}
	return root
}

func parseYAMLBlock(lines []yamlLine, i, parentIndent int) (*yamlNode, int) {
	if i >= len(lines) || lines[i].indent <= parentIndent {
		return nil, i
	}
	indent := lines[i].indent
	if strings.HasPrefix(lines[i].text, "- ") || lines[i].text == "-" {
		node := &yamlNode{}
		for i < len(lines) && lines[i].indent == indent && strings.HasPrefix(lines[i].text, "-") {
			node.items = append(node.items, unquoteYAML(strings.TrimSpace(strings.TrimPrefix(lines[i].text, "-"))))
			i++
			// Nested content under a sequence item is skipped.
			for i < len(lines) && lines[i].indent > indent {
				i++
			}
		}
		return node, i
	}
	node := &yamlNode{isMap: true, values: map[string]*yamlNode{}}
	for i < len(lines) && lines[i].indent == indent {
		key, rest, ok := splitYAMLKey(lines[i].text)
		i++
		if !ok {
			continue
		}
		var child *yamlNode
		if rest == "" {
			child, i = parseYAMLBlock(lines, i, indent)
			if child == nil && i < len(lines) && lines[i].indent == indent && (strings.HasPrefix(lines[i].text, "- ") || lines[i].text == "-") {
				// A sequence may sit at its key's own indent.
				child, i = parseYAMLBlock(lines, i, indent-1)
			}
			if child == nil {
				child = &yamlNode{}
			}
		} else {
			child = &yamlNode{scalar: unquoteYAML(rest)}
		}
		if _, seen := node.values[key]; !seen {
			node.keys = append(node.keys, key)
		}
		node.values[key] = child
		for i < len(lines) && lines[i].indent > indent {
			i++ // over-indented continuation lines are not modeled
		}
	}
	return node, i
}

// splitYAMLKey splits "key: value" where key may be quoted.
func splitYAMLKey(text string) (key, rest string, ok bool) {
	if text == "" {
		return "", "", false
	}
	if text[0] == '\'' || text[0] == '"' {
		quote := text[0]
		for j := 1; j < len(text); j++ {
			if text[j] == quote {
				if quote == '\'' && j+1 < len(text) && text[j+1] == '\'' {
					j++
					continue
				}
				after := strings.TrimSpace(text[j+1:])
				if !strings.HasPrefix(after, ":") {
					return "", "", false
				}
				return unquoteYAML(text[:j+1]), strings.TrimSpace(after[1:]), true
			}
		}
		return "", "", false
	}
	idx := strings.Index(text, ": ")
	if idx < 0 {
		if strings.HasSuffix(text, ":") {
			return text[:len(text)-1], "", true
		}
		return "", "", false
	}
	return text[:idx], strings.TrimSpace(text[idx+2:]), true
}

func unquoteYAML(s string) string {
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return strings.ReplaceAll(s[1:len(s)-1], `\"`, `"`)
	}
	return s
}

// stripYAMLComment removes a trailing " #" comment outside quotes.
func stripYAMLComment(s string) string {
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '#' && i > 0 && (s[i-1] == ' ' || s[i-1] == '\t'):
			return strings.TrimRight(s[:i], " \t")
		}
	}
	return s
}
