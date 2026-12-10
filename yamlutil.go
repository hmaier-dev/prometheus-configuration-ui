package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/pmezard/go-difflib/difflib"
	"gopkg.in/yaml.v3"
)

// Edits from the UI are merged into the YAML files. To keep comments, key order and formatting of the
// YAML files as intact as possible, edits are merged node-by-node into the
// existing YAML document instead of re-serialising the whole file.

func parseYAMLDoc(content []byte) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, err
	}
	if doc.Kind == 0 {
		doc = yaml.Node{Kind: yaml.DocumentNode}
	}
	return &doc, nil
}

func isNull(n *yaml.Node) bool {
	return n == nil || (n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null")
}

// docRoot returns the document's root node, creating one of kind want if empty.
func docRoot(doc *yaml.Node, want yaml.Kind) *yaml.Node {
	if len(doc.Content) == 0 || isNull(doc.Content[0]) {
		tag := "!!map"
		if want == yaml.SequenceNode {
			tag = "!!seq"
		}
		doc.Content = []*yaml.Node{{Kind: want, Tag: tag}}
	}
	return doc.Content[0]
}

func jsonToNode(data []byte) (*yaml.Node, error) {
	var n yaml.Node
	if err := yaml.Unmarshal(data, &n); err != nil {
		return nil, err
	}
	if n.Kind != yaml.DocumentNode || len(n.Content) == 0 {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
	}
	v := n.Content[0]
	normalizeStyle(v)
	return v, nil
}

// normalizeStyle turns JSON-ish flow/quoted styles into plain block YAML.
func normalizeStyle(n *yaml.Node) {
	n.Style = 0
	n.Line, n.Column = 0, 0
	for _, c := range n.Content {
		normalizeStyle(c)
	}
}

func mapGet(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// mapSet merges val into m[key]; a null val deletes the key.
func mapSet(m *yaml.Node, key string, val *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			if isNull(val) {
				m.Content = append(m.Content[:i], m.Content[i+2:]...)
				return
			}
			mergeNode(m.Content[i+1], val)
			return
		}
	}
	if isNull(val) {
		return
	}
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, val)
}

func replaceKeepComments(dst, src *yaml.Node) {
	hc, lc, fc := dst.HeadComment, dst.LineComment, dst.FootComment
	*dst = *src
	dst.HeadComment, dst.LineComment, dst.FootComment = hc, lc, fc
}

// itemID identifies list entries so that comments follow the right entry when
// items are added, removed or re-ordered.
func itemID(n *yaml.Node) string {
	if n.Kind != yaml.MappingNode {
		return ""
	}
	for _, k := range []string{"job_name", "alert", "record", "name"} {
		if v := mapGet(n, k); v != nil && v.Kind == yaml.ScalarNode {
			return k + "=" + v.Value
		}
	}
	return ""
}

// mergeNode updates dst in-place so that it represents src, keeping comments
// and key order of existing entries.
func mergeNode(dst, src *yaml.Node) {
	if dst.Kind == yaml.AliasNode || dst.Kind != src.Kind {
		replaceKeepComments(dst, src)
		return
	}
	switch src.Kind {
	case yaml.MappingNode:
		srcVals := map[string]*yaml.Node{}
		var srcKeys []*yaml.Node
		for i := 0; i+1 < len(src.Content); i += 2 {
			srcVals[src.Content[i].Value] = src.Content[i+1]
			srcKeys = append(srcKeys, src.Content[i])
		}
		used := map[string]bool{}
		var out []*yaml.Node
		for i := 0; i+1 < len(dst.Content); i += 2 {
			k := dst.Content[i]
			if sv, ok := srcVals[k.Value]; ok && !used[k.Value] {
				mergeNode(dst.Content[i+1], sv)
				out = append(out, k, dst.Content[i+1])
				used[k.Value] = true
			}
		}
		for _, k := range srcKeys {
			if !used[k.Value] {
				out = append(out, k, srcVals[k.Value])
				used[k.Value] = true
			}
		}
		dst.Content = out
		if len(out) == 0 {
			dst.Style = yaml.FlowStyle // render as {}
		} else if dst.Style == yaml.FlowStyle && (len(out) > 8 || hasComplexChild(dst)) {
			dst.Style = 0
		}
	case yaml.SequenceNode:
		pool := map[string][]*yaml.Node{}
		for _, d := range dst.Content {
			if id := itemID(d); id != "" {
				pool[id] = append(pool[id], d)
			}
		}
		var out []*yaml.Node
		for i, s := range src.Content {
			var d *yaml.Node
			if id := itemID(s); id != "" {
				if q := pool[id]; len(q) > 0 {
					d, pool[id] = q[0], q[1:]
				}
			} else if i < len(dst.Content) && itemID(dst.Content[i]) == "" {
				d = dst.Content[i]
			}
			if d != nil {
				mergeNode(d, s)
				out = append(out, d)
			} else {
				out = append(out, s)
			}
		}
		dst.Content = out
		if len(out) == 0 {
			dst.Style = yaml.FlowStyle // render as []
		} else if hasComplexChild(dst) {
			dst.Style = 0
		}
	case yaml.ScalarNode:
		if dst.Value == src.Value && dst.ShortTag() == src.ShortTag() {
			return
		}
		keepQuotes := src.ShortTag() == "!!str" &&
			dst.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) != 0 &&
			!strings.Contains(src.Value, "\n")
		keepLiteral := dst.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 && strings.Contains(src.Value, "\n")
		dst.Value, dst.Tag = src.Value, src.Tag
		if !keepQuotes && !keepLiteral {
			dst.Style = 0
		}
	}
}

func hasComplexChild(n *yaml.Node) bool {
	for _, c := range n.Content {
		if c.Kind == yaml.MappingNode || c.Kind == yaml.SequenceNode || strings.Contains(c.Value, "\n") {
			return true
		}
	}
	return false
}

func encodeYAML(doc *yaml.Node) ([]byte, error) {
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	_ = enc.Close()
	return b.Bytes(), nil
}

// nodeToJSON converts a YAML node to JSON while keeping key order.
func nodeToJSON(n *yaml.Node, b *bytes.Buffer) error {
	if n == nil {
		b.WriteString("null")
		return nil
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			b.WriteString("null")
			return nil
		}
		return nodeToJSON(n.Content[0], b)
	case yaml.AliasNode:
		return nodeToJSON(n.Alias, b)
	case yaml.MappingNode:
		b.WriteByte('{')
		first := true
		for i := 0; i+1 < len(n.Content); i += 2 {
			if !first {
				b.WriteByte(',')
			}
			first = false
			kb, _ := json.Marshal(n.Content[i].Value)
			b.Write(kb)
			b.WriteByte(':')
			if err := nodeToJSON(n.Content[i+1], b); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	case yaml.SequenceNode:
		b.WriteByte('[')
		for i, c := range n.Content {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := nodeToJSON(c, b); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case yaml.ScalarNode:
		var v any = n.Value
		switch n.ShortTag() {
		case "!!int", "!!bool", "!!null":
			var x any
			if err := n.Decode(&x); err == nil {
				v = x
			}
		case "!!float":
			var f float64
			if err := n.Decode(&f); err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) {
				v = f
			}
		}
		jb, err := json.Marshal(v)
		if err != nil {
			jb, _ = json.Marshal(n.Value)
		}
		b.Write(jb)
	default:
		return errors.New("unbekannter YAML-Knoten")
	}
	return nil
}

func docToJSON(doc *yaml.Node) (json.RawMessage, error) {
	var b bytes.Buffer
	if err := nodeToJSON(doc, &b); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// restoreBlankLines puts back blank lines from the original file that the YAML
// encoder dropped, as long as they sit in unchanged regions.
func restoreBlankLines(oldText, newText []byte) []byte {
	if len(oldText) == 0 {
		return newText
	}
	a := strings.SplitAfter(string(oldText), "\n")
	b := strings.SplitAfter(string(newText), "\n")
	m := difflib.NewMatcher(a, b)
	var out strings.Builder
	for _, op := range m.GetOpCodes() {
		switch op.Tag {
		case 'e', 'i':
			for _, l := range b[op.J1:op.J2] {
				out.WriteString(l)
			}
		case 'r':
			// keep leading/trailing blank lines of the replaced block
			old := a[op.I1:op.I2]
			if strings.TrimSpace(strings.Join(old, "")) == "" {
				// only blank lines were "replaced": new lines extend the block
				// above, the blank line keeps separating it from the next one
				for _, l := range b[op.J1:op.J2] {
					out.WriteString(l)
				}
				for _, l := range old {
					out.WriteString(l)
				}
				continue
			}
			lead, trail := 0, 0
			for lead < len(old) && strings.TrimSpace(old[lead]) == "" {
				lead++
			}
			for trail < len(old)-lead && strings.TrimSpace(old[len(old)-1-trail]) == "" {
				trail++
			}
			for _, l := range old[:lead] {
				out.WriteString(l)
			}
			for _, l := range b[op.J1:op.J2] {
				out.WriteString(l)
			}
			for _, l := range old[len(old)-trail:] {
				out.WriteString(l)
			}
		case 'd':
			for _, l := range a[op.I1:op.I2] {
				if strings.TrimSpace(l) == "" {
					out.WriteString(l)
				}
			}
		}
	}
	return []byte(out.String())
}

// ---- node builders / readers used by the server-side forms ----

func scalarNode(v string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v}
}

func typedScalar(v, tag string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: v}
}

func nullNode() *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"} }

func seqNode(items ...*yaml.Node) *yaml.Node {
	return &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: items}
}

func strSeq(vals []string) *yaml.Node {
	n := seqNode()
	for _, v := range vals {
		n.Content = append(n.Content, scalarNode(v))
	}
	return n
}

func mapNode() *yaml.Node { return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"} }

func isEmptyNode(n *yaml.Node) bool {
	if n == nil || isNull(n) {
		return true
	}
	switch n.Kind {
	case yaml.MappingNode, yaml.SequenceNode:
		return len(n.Content) == 0
	case yaml.ScalarNode:
		return n.Value == "" && n.ShortTag() == "!!str"
	}
	return false
}

// put appends key: v to mapping m unless v is empty.
func put(m *yaml.Node, key string, v *yaml.Node) {
	if !isEmptyNode(v) {
		m.Content = append(m.Content, scalarNode(key), v)
	}
}

func putStr(m *yaml.Node, key, v string) {
	if v = strings.TrimSpace(v); v != "" {
		put(m, key, scalarNode(v))
	}
}

// mapKeys returns the keys of a mapping in document order.
func mapKeys(m *yaml.Node) []string {
	var out []string
	if m != nil && m.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(m.Content); i += 2 {
			out = append(out, m.Content[i].Value)
		}
	}
	return out
}

// mapStr returns the scalar value of m[key] or "".
func mapStr(m *yaml.Node, key string) string {
	if v := mapGet(m, key); v != nil && v.Kind == yaml.ScalarNode && !isNull(v) {
		return v.Value
	}
	return ""
}

// mapList returns m[key] as list of strings (a single scalar becomes a one-element list).
func mapList(m *yaml.Node, key string) []string {
	v := mapGet(m, key)
	if v == nil {
		return nil
	}
	if v.Kind == yaml.ScalarNode && !isNull(v) {
		return []string{v.Value}
	}
	var out []string
	if v.Kind == yaml.SequenceNode {
		for _, c := range v.Content {
			out = append(out, c.Value)
		}
	}
	return out
}

// subMap returns a mapping with all pairs of m whose key is not in skip.
func subMap(m *yaml.Node, skip ...string) *yaml.Node {
	out := mapNode()
	if m == nil || m.Kind != yaml.MappingNode {
		return out
	}
	skipSet := map[string]bool{}
	for _, k := range skip {
		skipSet[k] = true
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if !skipSet[m.Content[i].Value] {
			out.Content = append(out.Content, m.Content[i], m.Content[i+1])
		}
	}
	return out
}

// nodeYAML renders a node as YAML text ("" for an empty node).
func nodeYAML(n *yaml.Node) string {
	if isEmptyNode(n) {
		return ""
	}
	b, err := encodeYAML(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{n}})
	if err != nil {
		return ""
	}
	return string(b)
}

// parseYAMLValue parses user-typed YAML into a node (comments included).
// An empty text yields nil.
func parseYAMLValue(text string) (*yaml.Node, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}
	n := doc.Content[0]
	// keep the user's comments: a head comment on the document belongs to the value
	if doc.HeadComment != "" && n.HeadComment == "" {
		n.HeadComment = doc.HeadComment
	}
	return n, nil
}

// parseYAMLMapping is parseYAMLValue but requires a mapping.
func parseYAMLMapping(text, what string) (*yaml.Node, error) {
	n, err := parseYAMLValue(text)
	if err != nil {
		return nil, fmt.Errorf("YAML-Fehler in %q: %w", what, err)
	}
	if n == nil {
		return mapNode(), nil
	}
	if n.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%q muss aus \"schlüssel: wert\"-Zeilen bestehen", what)
	}
	return n, nil
}

// kvText renders a flat mapping as "key=value" lines.
func kvText(m *yaml.Node, skip ...string) string {
	var b strings.Builder
	sm := subMap(m, skip...)
	for i := 0; i+1 < len(sm.Content); i += 2 {
		fmt.Fprintf(&b, "%s=%s\n", sm.Content[i].Value, sm.Content[i+1].Value)
	}
	return b.String()
}

// parseKV parses "key=value" (or "key: value") lines into a mapping.
func parseKV(text, what string) (*yaml.Node, error) {
	m := mapNode()
	seen := map[string]bool{}
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			k, v, ok = strings.Cut(line, ":")
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" {
			return nil, fmt.Errorf("%s, Zeile %d: erwartet „name=wert“, gefunden %q", what, i+1, line)
		}
		if seen[k] {
			return nil, fmt.Errorf("%s: %q ist doppelt", what, k)
		}
		seen[k] = true
		m.Content = append(m.Content, scalarNode(k), scalarNode(strings.Trim(v, `"'`)))
	}
	return m, nil
}

// splitItems splits on newlines and commas.
func splitItems(text string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == ',' || r == '\r' }) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func unifiedDiff(name, a, b string) []DiffLine {
	text, _ := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A: difflib.SplitLines(a), B: difflib.SplitLines(b),
		FromFile: "a/" + name, ToFile: "b/" + name, Context: 3,
	})
	var out []DiffLine
	for _, l := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		c := "text-slate-600"
		switch {
		case strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"):
			c = "text-slate-400"
		case strings.HasPrefix(l, "+"):
			c = "bg-emerald-50 text-emerald-800"
		case strings.HasPrefix(l, "-"):
			c = "bg-rose-50 text-rose-800"
		case strings.HasPrefix(l, "@@"):
			c = "bg-sky-50 text-sky-700"
		}
		out = append(out, DiffLine{Text: l, Class: c})
	}
	return out
}

// mapReplace sets m[key] = val, replacing the old value (keeps the key's position).
func mapReplace(m *yaml.Node, key string, val *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1] = val
			return
		}
	}
	m.Content = append(m.Content, scalarNode(key), val)
}
