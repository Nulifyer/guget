package pypi

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
)

// release is one version a wheelIndex serves, as one pure-Python wheel.
type release struct {
	version  string
	requires []string // Requires-Dist lines
	yanked   any      // nil, true, or a reason
	// uploaded is the PEP 700 upload time; empty leaves it out.
	uploaded string
	summary  string
	// meta adds core metadata header lines (Author: ..., Project-URL: ...).
	meta []string
	// noMetadata leaves out the PEP 658 .metadata file.
	noMetadata bool
}

// wheelIndex is a package index serving real wheels: PEP 691 JSON or PEP
// 503 HTML project pages, PEP 658 metadata files, and, when jsonAPI is set,
// PyPI's JSON API. Real tools (pip, uv, Poetry) install from it.
type wheelIndex struct {
	t        testing.TB
	packages map[string][]release // by display name
	jsonAPI  bool
	// htmlOnly answers project pages in HTML whatever is asked.
	htmlOnly bool
	// auth, when set, is the Authorization header every request needs.
	auth string
	// status marks a project with a PEP 792 status.
	status map[string]string

	mu   sync.Mutex
	hits map[string]int
}

func newWheelIndex(t testing.TB, packages map[string][]release) *wheelIndex {
	return &wheelIndex{t: t, packages: packages, hits: map[string]int{}}
}

var wheelSep = regexp.MustCompile(`[-_.]+`)

func wheelName(name string) string { return wheelSep.ReplaceAllString(name, "_") }

func (w *wheelIndex) find(norm string) (string, []release, bool) {
	for name, rels := range w.packages {
		if normalize(name) == norm {
			return name, rels, true
		}
	}
	return "", nil, false
}

func (w *wheelIndex) count(path string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.hits[path]
}

func (w *wheelIndex) metadata(name string, r release) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "Metadata-Version: 2.1\nName: %s\nVersion: %s\n", name, r.version)
	summary := r.summary
	if summary == "" {
		summary = "The " + name + " package"
	}
	fmt.Fprintf(&b, "Summary: %s\n", summary)
	for _, m := range r.meta {
		b.WriteString(m + "\n")
	}
	extras := map[string]bool{}
	for _, req := range r.requires {
		fmt.Fprintf(&b, "Requires-Dist: %s\n", req)
		for _, m := range regexp.MustCompile(`extra == "([^"]+)"`).FindAllStringSubmatch(req, -1) {
			extras[m[1]] = true
		}
	}
	var names []string
	for e := range extras {
		names = append(names, e)
	}
	sort.Strings(names)
	for _, e := range names {
		fmt.Fprintf(&b, "Provides-Extra: %s\n", e)
	}
	return []byte(b.String())
}

func (w *wheelIndex) filename(name string, r release) string {
	return fmt.Sprintf("%s-%s-py3-none-any.whl", wheelName(name), r.version)
}

func (w *wheelIndex) wheel(name string, r release) []byte {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	info := fmt.Sprintf("%s-%s.dist-info", wheelName(name), r.version)
	files := map[string]string{
		info + "/METADATA": string(w.metadata(name, r)),
		info + "/WHEEL":    "Wheel-Version: 1.0\nGenerator: guget-test\nRoot-Is-Purelib: true\nTag: py3-none-any\n",
		info + "/RECORD":   info + "/METADATA,,\n" + info + "/WHEEL,,\n" + info + "/RECORD,,\n",
	}
	for _, n := range []string{info + "/METADATA", info + "/WHEEL", info + "/RECORD"} {
		f, _ := z.Create(n)
		f.Write([]byte(files[n]))
	}
	z.Close()
	return buf.Bytes()
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func (w *wheelIndex) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	w.hits[r.URL.Path]++
	w.mu.Unlock()
	if w.auth != "" && r.Header.Get("Authorization") != w.auth {
		http.Error(rw, "who are you", http.StatusUnauthorized)
		return
	}
	path := r.URL.Path
	switch {
	case strings.HasPrefix(path, "/simple/"):
		norm := strings.Trim(strings.TrimPrefix(path, "/simple/"), "/")
		name, rels, ok := w.find(norm)
		if !ok {
			http.NotFound(rw, r)
			return
		}
		type file struct {
			Filename     string            `json:"filename"`
			URL          string            `json:"url"`
			Hashes       map[string]string `json:"hashes"`
			Yanked       any               `json:"yanked"`
			CoreMetadata any               `json:"core-metadata,omitempty"`
			UploadTime   string            `json:"upload-time,omitempty"`
		}
		var files []file
		var versions []string
		for _, rel := range rels {
			fn := w.filename(name, rel)
			f := file{Filename: fn, URL: "../../files/" + fn, Hashes: map[string]string{"sha256": sha(w.wheel(name, rel))}, Yanked: false, UploadTime: rel.uploaded}
			if rel.yanked != nil {
				f.Yanked = rel.yanked
			}
			if !rel.noMetadata {
				f.CoreMetadata = map[string]string{"sha256": sha(w.metadata(name, rel))}
			}
			files = append(files, f)
			versions = append(versions, rel.version)
		}
		if strings.Contains(r.Header.Get("Accept"), "application/vnd.pypi.simple.v1+json") && !w.htmlOnly {
			doc := map[string]any{"meta": map[string]string{"api-version": "1.1"}, "name": normalize(name), "files": files, "versions": versions}
			if s := w.status[norm]; s != "" {
				doc["project-status"] = map[string]string{"status": s, "reason": "see the docs"}
			}
			rw.Header().Set("Content-Type", "application/vnd.pypi.simple.v1+json")
			json.NewEncoder(rw).Encode(doc)
			return
		}
		rw.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(rw, "<!DOCTYPE html>\n<html><body><h1>Links for %s</h1>\n", html.EscapeString(name))
		for _, f := range files {
			attrs := ""
			if f.CoreMetadata != nil {
				attrs += fmt.Sprintf(` data-core-metadata="sha256=%s"`, f.CoreMetadata.(map[string]string)["sha256"])
			}
			switch y := f.Yanked.(type) {
			case string:
				attrs += fmt.Sprintf(` data-yanked="%s"`, html.EscapeString(y))
			case bool:
				if y {
					attrs += ` data-yanked=""`
				}
			}
			fmt.Fprintf(rw, "<a href=\"%s#sha256=%s\"%s>%s</a><br/>\n", f.URL, f.Hashes["sha256"], attrs, f.Filename)
		}
		fmt.Fprint(rw, "</body></html>\n")
	case strings.HasPrefix(path, "/files/"):
		fn := strings.TrimPrefix(path, "/files/")
		meta := strings.HasSuffix(fn, ".metadata")
		fn = strings.TrimSuffix(fn, ".metadata")
		for name, rels := range w.packages {
			for _, rel := range rels {
				if w.filename(name, rel) != fn {
					continue
				}
				if meta {
					if rel.noMetadata {
						http.NotFound(rw, r)
						return
					}
					rw.Write(w.metadata(name, rel))
					return
				}
				rw.Write(w.wheel(name, rel))
				return
			}
		}
		http.NotFound(rw, r)
	case w.jsonAPI && strings.HasPrefix(path, "/pypi/") && strings.HasSuffix(path, "/json"):
		parts := strings.Split(strings.Trim(path, "/"), "/")
		name, rels, ok := w.find(normalize(parts[1]))
		if !ok {
			http.NotFound(rw, r)
			return
		}
		pick := rels[len(rels)-1]
		if len(parts) == 4 {
			found := false
			for _, rel := range rels {
				if rel.version == parts[2] {
					pick, found = rel, true
				}
			}
			if !found {
				http.NotFound(rw, r)
				return
			}
		}
		info := map[string]any{"name": name, "version": pick.version, "summary": pick.summary, "requires_dist": pick.requires,
			"license": "MIT", "author": "Ada", "project_urls": map[string]string{"Source": "https://github.com/example/" + normalize(name)}}
		if pick.summary == "" {
			info["summary"] = "The " + name + " package"
		}
		releases := map[string]any{}
		for _, rel := range rels {
			releases[rel.version] = []map[string]any{{"filename": w.filename(name, rel), "upload_time_iso_8601": rel.uploaded, "yanked": rel.yanked != nil}}
		}
		rw.Header().Set("Content-Type", "application/json")
		json.NewEncoder(rw).Encode(map[string]any{"info": info, "releases": releases})
	default:
		http.NotFound(rw, r)
	}
}
