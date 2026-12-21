// Package lockgraph resolves a project's packages the way NuGet restore
// does and writes packages.lock.json as restore writes it.
package lockgraph

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Types of a lock file entry, in the order restore writes them.
const (
	TypeDirect            = "Direct"
	TypeTransitive        = "Transitive"
	TypeProject           = "Project"
	TypeCentralTransitive = "CentralTransitive"
)

func typeRank(t string) int {
	switch t {
	case TypeDirect:
		return 0
	case TypeTransitive:
		return 1
	case TypeProject:
		return 2
	case TypeCentralTransitive:
		return 3
	}
	return 4
}

// Lockfile is a packages.lock.json.
type Lockfile struct {
	Version int
	Targets []Target
}

// Target is one framework's section ("net8.0", or "net8.0/win-x64" for a
// runtime).
type Target struct {
	Name    string
	Entries []Entry
}

// Entry is one package or project of a target.
type Entry struct {
	ID          string
	Type        string
	Requested   string
	Resolved    string
	ContentHash string
	// Dependencies are written in this order: restore orders them by ID,
	// ordinally.
	Dependencies []Pair
}

// Pair is one dependency of an entry: an ID and its version range text.
type Pair struct{ ID, Range string }

// Target returns the section named name.
func (l *Lockfile) Target(name string) *Target {
	for i := range l.Targets {
		if l.Targets[i].Name == name {
			return &l.Targets[i]
		}
	}
	return nil
}

// Entry returns the entry with id, ignoring case.
func (t *Target) Entry(id string) *Entry {
	for i := range t.Entries {
		if strings.EqualFold(t.Entries[i].ID, id) {
			return &t.Entries[i]
		}
	}
	return nil
}

// ErrFormat is a lock file Parse does not read: not JSON, or not the
// shape restore writes.
var ErrFormat = errors.New("not a packages.lock.json restore writes")

// Parse reads a packages.lock.json of version 1 or 2. Others are
// ErrFormat.
func Parse(data []byte) (*Lockfile, error) {
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))))
	dec.UseNumber()
	var out Lockfile
	err := object(dec, func(key string) error {
		switch key {
		case "version":
			tok, err := dec.Token()
			if err != nil {
				return err
			}
			n, ok := tok.(json.Number)
			if !ok {
				return ErrFormat
			}
			v, err := strconv.Atoi(n.String())
			if err != nil {
				return ErrFormat
			}
			out.Version = v
			return nil
		case "dependencies":
			return object(dec, func(name string) error {
				target := Target{Name: name}
				err := object(dec, func(id string) error {
					entry := Entry{ID: id}
					err := object(dec, func(field string) error {
						if field == "dependencies" {
							return object(dec, func(dep string) error {
								text, err := str(dec)
								entry.Dependencies = append(entry.Dependencies, Pair{dep, text})
								return err
							})
						}
						text, err := str(dec)
						if err != nil {
							return err
						}
						switch field {
						case "type":
							entry.Type = text
						case "requested":
							entry.Requested = text
						case "resolved":
							entry.Resolved = text
						case "contentHash":
							entry.ContentHash = text
						default:
							return ErrFormat
						}
						return nil
					})
					target.Entries = append(target.Entries, entry)
					return err
				})
				out.Targets = append(out.Targets, target)
				return err
			})
		}
		return ErrFormat
	})
	if err != nil {
		if errors.Is(err, ErrFormat) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %v", ErrFormat, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, ErrFormat
	}
	if out.Version != 1 && out.Version != 2 {
		return nil, fmt.Errorf("%w: version %d", ErrFormat, out.Version)
	}
	return &out, nil
}

func object(dec *json.Decoder, each func(string) error) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return ErrFormat
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := tok.(string)
		if !ok {
			return ErrFormat
		}
		if err := each(key); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

func str(dec *json.Decoder) (string, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", err
	}
	s, ok := tok.(string)
	if !ok {
		return "", ErrFormat
	}
	return s, nil
}

// Marshal writes the lock file as restore does (Newtonsoft.Json, indented
// by two spaces), lines ending in newline, with no newline at the end.
func (l *Lockfile) Marshal(newline string) []byte {
	var b bytes.Buffer
	w := writer{b: &b, nl: newline}
	w.open()
	w.key(1, "version")
	b.WriteString(strconv.Itoa(l.Version))
	b.WriteByte(',')
	w.key(1, "dependencies")
	if len(l.Targets) == 0 {
		b.WriteString("{}")
	} else {
		w.open()
		for i, t := range l.Targets {
			w.key(2, t.Name)
			if len(t.Entries) == 0 {
				b.WriteString("{}")
			} else {
				w.open()
				for j, e := range t.Entries {
					w.key(3, e.ID)
					w.open()
					fields := []Pair{{"type", e.Type}}
					if e.Requested != "" {
						fields = append(fields, Pair{"requested", e.Requested})
					}
					if e.Resolved != "" {
						fields = append(fields, Pair{"resolved", e.Resolved})
					}
					if e.ContentHash != "" {
						fields = append(fields, Pair{"contentHash", e.ContentHash})
					}
					for k, f := range fields {
						w.key(4, f.ID)
						w.str(f.Range)
						if k < len(fields)-1 || len(e.Dependencies) > 0 {
							b.WriteByte(',')
						}
					}
					if len(e.Dependencies) > 0 {
						w.key(4, "dependencies")
						w.open()
						for k, d := range e.Dependencies {
							w.key(5, d.ID)
							w.str(d.Range)
							if k < len(e.Dependencies)-1 {
								b.WriteByte(',')
							}
						}
						w.close(4)
					}
					w.close(3)
					if j < len(t.Entries)-1 {
						b.WriteByte(',')
					}
				}
				w.close(2)
			}
			if i < len(l.Targets)-1 {
				b.WriteByte(',')
			}
		}
		w.close(1)
	}
	w.close(0)
	return b.Bytes()
}

type writer struct {
	b  *bytes.Buffer
	nl string
}

func (w writer) open() { w.b.WriteByte('{') }

func (w writer) close(depth int) {
	w.b.WriteString(w.nl)
	w.b.WriteString(strings.Repeat("  ", depth))
	w.b.WriteByte('}')
}

func (w writer) key(depth int, k string) {
	w.b.WriteString(w.nl)
	w.b.WriteString(strings.Repeat("  ", depth))
	w.str(k)
	w.b.WriteString(": ")
}

// str writes s as Newtonsoft.Json does by default: quotes, backslashes and
// control characters escaped, the rest as it is.
func (w writer) str(s string) {
	w.b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			w.b.WriteString(`\"`)
		case '\\':
			w.b.WriteString(`\\`)
		case '\n':
			w.b.WriteString(`\n`)
		case '\r':
			w.b.WriteString(`\r`)
		case '\t':
			w.b.WriteString(`\t`)
		case '\b':
			w.b.WriteString(`\b`)
		case '\f':
			w.b.WriteString(`\f`)
		case '\u0085', '\u2028', '\u2029':
			fmt.Fprintf(w.b, `\u%04x`, r)
		default:
			if r < 0x20 {
				fmt.Fprintf(w.b, `\u%04x`, r)
			} else {
				w.b.WriteRune(r)
			}
		}
	}
	w.b.WriteByte('"')
}
