package configmerge

import (
	"slices"
	"strings"
)

// Assembly is the identity of a strong-named assembly.
type Assembly struct{ Name, Version, Culture, Token string }

const bindingSpace = "urn:schemas-microsoft-com:asm.v1"

// Redirects is the config file in data with a binding redirect of each needed
// assembly to its version, from every older one, as Visual Studio writes them
// (BindingRedirectManager): the first one there is changed and any more go,
// and one that is not there is added. Those of moved are changed only where
// there is one. A nil data is a file that does not exist yet. Without anything
// to change, data comes back as it is.
func Redirects(data []byte, needed, moved []Assembly) ([]byte, error) {
	if len(needed) == 0 && (data == nil || len(moved) == 0) {
		return data, nil
	}
	if data == nil {
		data = []byte("<configuration />")
	}
	doc, err := parse(data)
	if err != nil {
		return nil, err
	}
	changed := false
	var runtime *node
	if all := doc.root().named(name{local: "runtime"}); len(all) > 0 {
		runtime = all[0]
	}
	for _, a := range slices.Concat(needed, moved) {
		var there []*node
		if runtime != nil {
			there = runtime.redirectsOf(a)
		}
		if len(there) == 0 && !slices.Contains(needed, a) {
			continue
		}
		changed = true
		if len(there) > 0 {
			for _, more := range there[1:] {
				parent := more.parent
				more.removeIndented()
				if len(parent.elements()) == 0 {
					parent.removeIndented()
				}
			}
			if redirects := there[0].named(name{bindingSpace, "bindingRedirect"}); len(redirects) > 0 {
				redirects[0].set("oldVersion", a.older())
				redirects[0].set("newVersion", a.Version)
			} else {
				there[0].addIndented(a.redirect(there[0].prefix))
			}
			continue
		}
		if runtime == nil {
			runtime = &node{kind: element, name: name{local: "runtime"}}
			doc.root().addIndented(runtime)
		}
		if len(runtime.named(name{bindingSpace, "assemblyBinding"})) == 0 {
			runtime.addIndented(&node{kind: element, name: name{bindingSpace, "assemblyBinding"}})
		}
		binding := runtime.named(name{bindingSpace, "assemblyBinding"})[0]
		dependent := binding.like("dependentAssembly", binding.prefix)
		identity := binding.like("assemblyIdentity", binding.prefix)
		identity.set("name", a.Name)
		identity.set("publicKeyToken", a.Token)
		identity.set("culture", a.Culture)
		dependent.add(identity)
		dependent.add(a.redirect(binding.prefix))
		binding.addIndented(dependent)
	}
	if !changed {
		return data, nil
	}
	return save(data, doc)
}

func (a Assembly) older() string { return "0.0.0.0-" + a.Version }

func (a Assembly) redirect(prefix string) *node {
	out := (*node)(nil).like("bindingRedirect", prefix)
	out.set("oldVersion", a.older())
	out.set("newVersion", a.Version)
	return out
}

// like is a new element of the binding namespace.
func (*node) like(local, prefix string) *node {
	return &node{kind: element, name: name{bindingSpace, local}, prefix: prefix}
}

// redirectsOf are the dependentAssembly elements in runtime for a, on every
// processor.
func (n *node) redirectsOf(a Assembly) []*node {
	var out []*node
	for _, binding := range n.named(name{bindingSpace, "assemblyBinding"}) {
		for _, dependent := range binding.named(name{bindingSpace, "dependentAssembly"}) {
			if dependent.identifies(a) {
				out = append(out, dependent)
			}
		}
	}
	return out
}

// identifies reports whether a dependentAssembly is for a, by the text of its
// attributes (AssemblyBinding.Equals).
func (n *node) identifies(a Assembly) bool {
	identities := n.named(name{bindingSpace, "assemblyIdentity"})
	if len(identities) == 0 {
		return false
	}
	called, _ := identities[0].attr(name{local: "name"})
	token, _ := identities[0].attr(name{local: "publicKeyToken"})
	culture, ok := identities[0].attr(name{local: "culture"})
	if !ok {
		culture = "neutral"
	}
	_, processor := identities[0].attr(name{local: "processorArchitecture"})
	return called == a.Name && token == a.Token && culture == a.Culture && !processor
}

// named are the elements of n called want.
func (n *node) named(want name) []*node {
	var out []*node
	for _, c := range n.elements() {
		if c.name == want {
			out = append(out, c)
		}
	}
	return out
}

// set gives n the attribute called local.
func (n *node) set(local, value string) {
	for i := range n.attrs {
		if n.attrs[i].name == (name{local: local}) {
			n.attrs[i].value = value
			return
		}
	}
	n.attrs = append(n.attrs, attribute{name: name{local: local}, value: value})
}

// addIndented adds content at the end of n on lines of its own, indented like
// n's (XElementExtensions.AddIndented).
func (n *node) addIndented(content *node) {
	level, indent := n.indentLevel(), "\n"
	if before := n.sibling(-1); before != nil && before.kind == text {
		indent = before.text
	}
	content.indentChildren(indent+level, level)
	if count := len(n.children); count > 0 && n.children[count-1].kind == text {
		n.children[count-1].text += level
	} else {
		n.add(&node{kind: text, text: indent + level})
	}
	n.add(content)
	n.add(&node{kind: text, text: indent})
}

func (n *node) indentChildren(indent, level string) {
	children := n.elements()
	for _, c := range children {
		n.insert(c.index(), &node{kind: text, text: indent + level})
		c.indentChildren(indent+level+level, level)
	}
	if len(children) > 0 {
		n.add(&node{kind: text, text: indent})
	}
}

// removeIndented removes n with its line (XElementExtensions.RemoveIndented).
func (n *node) removeIndented() {
	before, after, level := n.sibling(-1), n.sibling(1), n.indentLevel()
	elements := n.parent.elements()
	last := elements[len(elements)-1] == n
	n.remove()
	if after.isSpace() {
		after.remove()
	}
	if last && before.isSpace() {
		before.text = before.text[:max(0, len(before.text)-len(level))]
	}
}

// sibling is the node by places from n, nil for none.
func (n *node) sibling(by int) *node {
	if at := n.index() + by; at >= 0 && at < len(n.parent.children) {
		return n.parent.children[at]
	}
	return nil
}

func (n *node) isSpace() bool {
	return n != nil && n.kind == text && strings.TrimSpace(n.text) == ""
}

// indentLevel is one level of indentation at n, from the space before it
// (XElementExtensions.ComputeOneLevelOfIndentation).
func (n *node) indentLevel() string {
	depth := 0
	for at := n.parent; at.kind == element; at = at.parent {
		depth++
	}
	before := n.sibling(-1)
	if depth == 0 || !before.isSpace() {
		return "  "
	}
	indent, unit := strings.Trim(before.text, "\r\n"), " "
	if strings.HasSuffix(indent, "\t") {
		unit = "\t"
	}
	return strings.Repeat(unit, max(1, len(indent)/depth))
}
