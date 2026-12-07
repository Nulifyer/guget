package gomod

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// fakeGit is one git repository served over smart HTTP, protocol version
// 2 or (v0) version 0, written in Go so that tests need no git.
type fakeGit struct {
	objects  map[string]gitObject
	refs     map[string]string // ref name to object (a tag object for an annotated tag)
	v0       bool
	noFilter bool
	// noBlobWant refuses a want of a blob, as a server without
	// uploadpack.allowAnySHA1InWant does.
	noBlobWant bool
	// blobNoneOnly refuses every filter but blob:none.
	blobNoneOnly bool
	// dropTreeWants leaves out a tree asked for with tree:0.
	dropTreeWants bool
	// user and password, when set, are the Basic credentials it needs.
	user, password string
}

func newFakeGit() *fakeGit {
	return &fakeGit{objects: map[string]gitObject{}, refs: map[string]string{}}
}

func (g *fakeGit) put(kind string, data []byte) string {
	o := gitObject{kind: kind, data: data}
	h := objectHash(o)
	g.objects[h] = o
	return h
}

// commit stores a commit of files (slash-separated path to content) made
// at when, and returns its hash.
func (g *fakeGit) commit(files map[string]string, when time.Time) string {
	root := g.tree(files)
	return g.put("commit", fmt.Appendf(nil, "tree %s\nauthor A <a@example.com> %d +0000\ncommitter A <a@example.com> %d +0000\n\nchange\n",
		root, when.Unix(), when.Unix()))
}

func (g *fakeGit) tree(files map[string]string) string {
	type entry struct{ mode, name, hash string }
	var entries []entry
	sub := map[string]map[string]string{}
	for p, content := range files {
		first, rest, nested := strings.Cut(p, "/")
		if nested {
			if sub[first] == nil {
				sub[first] = map[string]string{}
			}
			sub[first][rest] = content
			continue
		}
		entries = append(entries, entry{"100644", first, g.put("blob", []byte(content))})
	}
	for name, files := range sub {
		entries = append(entries, entry{"40000", name, g.tree(files)})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	var buf bytes.Buffer
	for _, e := range entries {
		buf.WriteString(e.mode + " " + e.name + "\x00")
		h, _ := hex.DecodeString(e.hash)
		buf.Write(h)
	}
	return g.put("tree", buf.Bytes())
}

// tag points refs/tags/name at commit, through a tag object when
// annotated.
func (g *fakeGit) tag(name, commit string, annotated bool) {
	if annotated {
		commit = g.put("tag", fmt.Appendf(nil, "object %s\ntype commit\ntag %s\ntagger A <a@example.com> 0 +0000\n\nrelease\n", commit, name))
	}
	g.refs["refs/tags/"+name] = commit
}

// peel is the commit an annotated tag object names, or "".
func (g *fakeGit) peel(hash string) string {
	if o := g.objects[hash]; o.kind == "tag" {
		if obj, ok := strings.CutPrefix(strings.SplitN(string(o.data), "\n", 2)[0], "object "); ok {
			return obj
		}
	}
	return ""
}

func (g *fakeGit) sortedRefs() []string {
	names := make([]string, 0, len(g.refs))
	for name := range g.refs {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func pktLines(body []byte) []string {
	var out []string
	for len(body) >= 4 {
		payload, special, rest, err := readPkt(body)
		if err != nil {
			break
		}
		body = rest
		if special == 0 {
			out = append(out, strings.TrimSuffix(string(payload), "\n"))
		}
	}
	return out
}

func (g *fakeGit) serve(w http.ResponseWriter, r *http.Request, path string) {
	if g.user != "" {
		if u, p, ok := r.BasicAuth(); !ok || u != g.user || p != g.password {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
	}
	v2 := !g.v0 && strings.Contains(r.Header.Get("Git-Protocol"), "version=2")
	var b bytes.Buffer
	switch {
	case strings.HasSuffix(path, "/info/refs") && r.URL.Query().Get("service") == "git-upload-pack":
		pktLine(&b, "# service=git-upload-pack\n")
		b.WriteString("0000")
		if v2 {
			pktLine(&b, "version 2\n")
			pktLine(&b, "ls-refs=unborn\n")
			if g.noFilter {
				pktLine(&b, "fetch=shallow\n")
			} else {
				pktLine(&b, "fetch=shallow filter\n")
			}
			b.WriteString("0000")
			break
		}
		caps := "side-band-64k ofs-delta shallow no-progress"
		if !g.noFilter {
			caps += " filter"
		}
		for i, name := range g.sortedRefs() {
			line := g.refs[name] + " " + name
			if i == 0 {
				line += "\x00" + caps
			}
			pktLine(&b, line+"\n")
			if c := g.peel(g.refs[name]); c != "" {
				pktLine(&b, c+" "+name+"^{}\n")
			}
		}
		b.WriteString("0000")
	case strings.HasSuffix(path, "/git-upload-pack") && r.Method == http.MethodPost:
		body, _ := io.ReadAll(r.Body)
		lines := pktLines(body)
		if v2 && len(lines) > 0 && lines[0] == "command=ls-refs" {
			var prefixes []string
			for _, l := range lines {
				if p, ok := strings.CutPrefix(l, "ref-prefix "); ok {
					prefixes = append(prefixes, p)
				}
			}
			for _, name := range g.sortedRefs() {
				for _, p := range prefixes {
					if strings.HasPrefix(name, p) {
						line := g.refs[name] + " " + name
						if c := g.peel(g.refs[name]); c != "" {
							line += " peeled:" + c
						}
						pktLine(&b, line+"\n")
						break
					}
				}
			}
			b.WriteString("0000")
			break
		}
		var wants []string
		blobNone, wantedOnly := false, false
		for _, l := range lines {
			if w, ok := strings.CutPrefix(l, "want "); ok {
				wants = append(wants, strings.Fields(w)[0])
			}
			if f, ok := strings.CutPrefix(l, "filter "); ok {
				if g.noFilter {
					http.Error(w, "filter not offered", http.StatusBadRequest)
					return
				}
				if g.blobNoneOnly && f != "blob:none" {
					pktLine(&b, "ERR filter '"+f+"' not supported\n")
					w.Write(b.Bytes())
					return
				}
				blobNone = f == "blob:none"
				wantedOnly = f == "tree:0"
			}
		}
		var objs []gitObject
		seen := map[string]bool{}
		var add func(h string)
		add = func(h string) {
			o, ok := g.objects[h]
			if !ok || seen[h] || o.kind == "blob" && blobNone {
				return
			}
			seen[h] = true
			objs = append(objs, o)
			if wantedOnly {
				return
			}
			switch o.kind {
			case "commit":
				tree, _ := commitInfo(o.data)
				add(tree)
			case "tree":
				for data := o.data; len(data) > 0; {
					nul := bytes.IndexByte(data, 0)
					add(hex.EncodeToString(data[nul+1 : nul+21]))
					data = data[nul+21:]
				}
			}
		}
		for _, want := range wants {
			if o, ok := g.objects[want]; ok && o.kind == "tree" && wantedOnly && g.dropTreeWants {
				continue
			}
			if o, ok := g.objects[want]; ok && o.kind == "blob" {
				if g.noBlobWant {
					pktLine(&b, "ERR upload-pack: not our ref "+want+"\n")
					w.Write(b.Bytes())
					return
				}
				seen[want] = true
				objs = append(objs, o)
				continue
			}
			add(want)
		}
		if v2 {
			pktLine(&b, "packfile\n")
		} else {
			pktLine(&b, "NAK\n")
		}
		pack := packOf(objs)
		for len(pack) > 0 {
			n := min(len(pack), 1000)
			pktLine(&b, "\x01"+string(pack[:n]))
			pack = pack[n:]
		}
		b.WriteString("0000")
	default:
		http.NotFound(w, r)
		return
	}
	w.Write(b.Bytes())
}

var gitKindNumbers = map[string]int{"commit": 1, "tree": 2, "blob": 3, "tag": 4}

// packHeader writes a pack entry's type and size.
func packHeader(b *bytes.Buffer, kind, size int) {
	c := byte(kind<<4) | byte(size&15)
	size >>= 4
	for size > 0 {
		b.WriteByte(c | 0x80)
		c = byte(size & 0x7f)
		size >>= 7
	}
	b.WriteByte(c)
}

func zlibBytes(data []byte) []byte {
	var b bytes.Buffer
	zw := zlib.NewWriter(&b)
	zw.Write(data)
	zw.Close()
	return b.Bytes()
}

// packOf is a version 2 packfile of objs, without deltas.
func packOf(objs []gitObject) []byte {
	var b bytes.Buffer
	b.WriteString("PACK")
	binary.Write(&b, binary.BigEndian, uint32(2))
	binary.Write(&b, binary.BigEndian, uint32(len(objs)))
	for _, o := range objs {
		packHeader(&b, gitKindNumbers[o.kind], len(o.data))
		b.Write(zlibBytes(o.data))
	}
	sum := sha1.Sum(b.Bytes())
	b.Write(sum[:])
	return b.Bytes()
}

// gitHost serves, over TLS, go-get pages, git repositories, and module
// proxies under any host name: its doer sends every request there and
// records it as host+path?query.
type gitHost struct {
	t     *testing.T
	srv   *httptest.Server
	mu    sync.Mutex
	seen  []string
	metas map[string]string            // import path to its go-import meta contents
	repos map[string]*fakeGit          // host/path of a repository
	files map[string]map[string]string // module proxy base to path to body
}

func newGitHost(t *testing.T) *gitHost {
	h := &gitHost{t: t, metas: map[string]string{}, repos: map[string]*fakeGit{}, files: map[string]map[string]string{}}
	h.srv = httptest.NewTLSServer(http.HandlerFunc(h.serve))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *gitHost) requests() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.seen...)
}

func (h *gitHost) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	if r.URL.Query().Get("go-get") == "1" {
		// A host answers for every path under a meta's prefix, as real
		// hosts do; the longest prefix wins.
		best := ""
		for p := range h.metas {
			if (path == p || strings.HasPrefix(path, p+"/")) && len(p) > len(best) {
				best = p
			}
		}
		if best == "" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, "<!DOCTYPE html>\n<html><head>\n<meta charset=\"utf-8\">\n<meta name=\"go-import\" content=\"%s\">\n<meta name=\"go-source\" content=\"x\">\n</head><body>go get %s</body></html>\n", h.metas[best], path)
		return
	}
	for base, files := range h.files {
		if rest, ok := strings.CutPrefix(path, base+"/"); ok {
			if body, ok := files[rest]; ok {
				w.Write([]byte(body))
				return
			}
			http.NotFound(w, r)
			return
		}
	}
	for root, g := range h.repos {
		if strings.HasPrefix(path, root+"/") {
			g.serve(w, r, path)
			return
		}
	}
	http.NotFound(w, r)
}

func (h *gitHost) doer() ecosystem.HTTPDoer {
	target, _ := url.Parse(h.srv.URL)
	return doerFunc(func(r *http.Request) (*http.Response, error) {
		h.mu.Lock()
		seen := r.URL.Host + r.URL.Path
		if r.URL.RawQuery != "" {
			seen += "?" + r.URL.RawQuery
		}
		if r.Method != http.MethodGet {
			seen = r.Method + " " + seen
		}
		h.seen = append(h.seen, seen)
		h.mu.Unlock()
		r = r.Clone(r.Context())
		r.URL.Path = "/" + r.URL.Host + r.URL.Path
		r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
		return h.srv.Client().Do(r)
	})
}
