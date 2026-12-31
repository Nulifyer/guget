package configmerge

import (
	"fmt"
	"strings"
)

// Assembly is the identity of a strong-named assembly.
type Assembly struct{ Name, Version, Culture, Token string }

const bindingSpace = "urn:schemas-microsoft-com:asm.v1"

// Redirect is the config file in data with the bindingRedirect it has for a
// brought to a's version, from every older one, as Visual Studio writes it
// (BindingRedirectManager). A redirect to that version already stays as it is.
// found is false when there is none, or not one alone, and nothing changes.
func Redirect(data []byte, a Assembly) (after []byte, found bool, err error) {
	doc, err := parse(data)
	if err != nil {
		return nil, false, err
	}
	var redirects []*node
	for _, runtime := range doc.root().named(name{local: "runtime"}) {
		for _, binding := range runtime.named(name{bindingSpace, "assemblyBinding"}) {
			for _, dependent := range binding.named(name{bindingSpace, "dependentAssembly"}) {
				if dependent.identifies(a) {
					redirects = append(redirects, dependent.named(name{bindingSpace, "bindingRedirect"})...)
				}
			}
		}
	}
	if len(redirects) != 1 {
		return data, false, nil
	}
	redirect := redirects[0]
	if now, _ := redirect.attr(name{local: "newVersion"}); now == a.Version {
		return data, true, nil
	}
	redirect.set("oldVersion", "0.0.0.0-"+a.Version)
	redirect.set("newVersion", a.Version)
	after, err = save(data, doc)
	if err != nil {
		return nil, false, fmt.Errorf("write it: %w", err)
	}
	return after, true, nil
}

// identifies reports whether a dependentAssembly is for a, for every
// processor.
func (n *node) identifies(a Assembly) bool {
	for _, identity := range n.named(name{bindingSpace, "assemblyIdentity"}) {
		called, _ := identity.attr(name{local: "name"})
		token, _ := identity.attr(name{local: "publicKeyToken"})
		culture, ok := identity.attr(name{local: "culture"})
		if !ok {
			culture = "neutral"
		}
		_, processor := identity.attr(name{local: "processorArchitecture"})
		return strings.EqualFold(called, a.Name) && strings.EqualFold(token, a.Token) && strings.EqualFold(culture, a.Culture) && !processor
	}
	return false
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
