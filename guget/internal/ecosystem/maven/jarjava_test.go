package maven

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
	"github.com/nulifyer/guget/internal/updates"
)

// classFile is a class file compiled for major (52 is Java 8), padded
// with a constant pool-like body so that it deflates like a real one.
func classFile(major int, size int) []byte {
	b := make([]byte, 8, size)
	binary.BigEndian.PutUint32(b, 0xcafebabe)
	binary.BigEndian.PutUint16(b[6:], uint16(major))
	rng := rand.New(rand.NewPCG(uint64(major), uint64(size)))
	words := []string{"java/lang/Object", "<init>", "()V", "Code", "LineNumberTable", "SourceFile", "this", "Lcom/example/"}
	for len(b) < size {
		if rng.IntN(4) == 0 {
			b = append(b, byte(rng.IntN(256)))
		} else {
			b = append(b, words[rng.IntN(len(words))]...)
		}
	}
	return b[:size]
}

// jarEntry is one file of a test jar: a class at major, or data.
type jarEntry struct {
	name   string
	major  int
	data   []byte
	stored bool
}

// buildJar zips entries with Go's archive/zip.
func buildJar(t *testing.T, entries ...jarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for i, e := range entries {
		method := zip.Deflate
		if e.stored {
			method = zip.Store
		}
		f, err := w.CreateHeader(&zip.FileHeader{Name: e.name, Method: method})
		if err != nil {
			t.Fatal(err)
		}
		data := e.data
		if data == nil {
			data = classFile(e.major, 300+37*i%900)
		}
		if _, err := f.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// classes are n classes at major in pkg.
func classes(pkg string, n, major int, stored bool) []jarEntry {
	out := make([]jarEntry, n)
	for i := range out {
		out[i] = jarEntry{name: fmt.Sprintf("%s/C%d.class", pkg, i), major: major, stored: stored}
	}
	return out
}

// zip64 rewrites a zip into its ZIP64 form: every central directory entry
// keeps its sizes and offset in a ZIP64 extra field, and a ZIP64 end
// record and locator come before the end record, which marks its fields
// as all ones.
func zip64(t *testing.T, data []byte) []byte {
	t.Helper()
	end := len(data) - 22
	if binary.LittleEndian.Uint32(data[end:]) != sigEnd {
		t.Fatal("zip has a comment")
	}
	count := binary.LittleEndian.Uint16(data[end+10:])
	dirAt := int(binary.LittleEndian.Uint32(data[end+16:]))
	out := append([]byte(nil), data[:dirAt]...)
	dir := data[dirAt:end]
	for len(dir) > 0 {
		nameLen := int(binary.LittleEndian.Uint16(dir[28:]))
		extraLen := int(binary.LittleEndian.Uint16(dir[30:]))
		commentLen := int(binary.LittleEndian.Uint16(dir[32:]))
		head := append([]byte(nil), dir[:46+nameLen]...)
		extra := make([]byte, 28)
		binary.LittleEndian.PutUint16(extra, 0x0001)
		binary.LittleEndian.PutUint16(extra[2:], 24)
		binary.LittleEndian.PutUint64(extra[4:], uint64(binary.LittleEndian.Uint32(head[24:])))
		binary.LittleEndian.PutUint64(extra[12:], uint64(binary.LittleEndian.Uint32(head[20:])))
		binary.LittleEndian.PutUint64(extra[20:], uint64(binary.LittleEndian.Uint32(head[42:])))
		for _, at := range []int{20, 24, 42} {
			binary.LittleEndian.PutUint32(head[at:], 0xffffffff)
		}
		binary.LittleEndian.PutUint16(head[30:], uint16(len(extra)+extraLen))
		out = append(out, head...)
		out = append(out, extra...)
		out = append(out, dir[46+nameLen:46+nameLen+extraLen+commentLen]...)
		dir = dir[46+nameLen+extraLen+commentLen:]
	}
	dirSize := len(out) - dirAt
	end64 := len(out)
	rec := make([]byte, 56)
	binary.LittleEndian.PutUint32(rec, sigEnd64)
	binary.LittleEndian.PutUint64(rec[4:], 44)
	binary.LittleEndian.PutUint16(rec[12:], 45)
	binary.LittleEndian.PutUint16(rec[14:], 45)
	binary.LittleEndian.PutUint64(rec[24:], uint64(count))
	binary.LittleEndian.PutUint64(rec[32:], uint64(count))
	binary.LittleEndian.PutUint64(rec[40:], uint64(dirSize))
	binary.LittleEndian.PutUint64(rec[48:], uint64(dirAt))
	out = append(out, rec...)
	locator := make([]byte, 20)
	binary.LittleEndian.PutUint32(locator, sigEnd64Locate)
	binary.LittleEndian.PutUint64(locator[8:], uint64(end64))
	binary.LittleEndian.PutUint32(locator[16:], 1)
	out = append(out, locator...)
	eocd := make([]byte, 22)
	binary.LittleEndian.PutUint32(eocd, sigEnd)
	binary.LittleEndian.PutUint16(eocd[8:], 0xffff)
	binary.LittleEndian.PutUint16(eocd[10:], 0xffff)
	binary.LittleEndian.PutUint32(eocd[12:], 0xffffffff)
	binary.LittleEndian.PutUint32(eocd[16:], 0xffffffff)
	out = append(out, eocd...)
	// Go's reader agrees it is a valid zip.
	r, err := zip.NewReader(bytes.NewReader(out), int64(len(out)))
	if err != nil || len(r.File) != int(count) {
		t.Fatalf("zip64: %v", err)
	}
	return out
}

// jarServer serves files by path, with range requests unless noRange is
// set, and counts the requests and the bytes it sent.
type jarServer struct {
	files    map[string][]byte
	noRange  bool
	requests atomic.Int64
	sent     atomic.Int64
}

func (s *jarServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	data, ok := s.files[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.requests.Add(1)
	if s.noRange {
		r.Header.Del("Range")
	}
	cw := &countingWriter{ResponseWriter: w, n: &s.sent}
	http.ServeContent(cw, r, filepath.Base(r.URL.Path), time.Time{}, bytes.NewReader(data))
}

type countingWriter struct {
	http.ResponseWriter
	n *atomic.Int64
}

func (w *countingWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	w.n.Add(int64(n))
	return n, err
}

// readCounter counts the response body bytes a client reads.
type readCounter struct {
	next http.RoundTripper
	read atomic.Int64
}

func (c *readCounter) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := c.next.RoundTrip(r)
	if err == nil {
		resp.Body = &countedBody{resp.Body, &c.read}
	}
	return resp, err
}

type countedBody struct {
	io.ReadCloser
	n *atomic.Int64
}

func (b *countedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n.Add(int64(n))
	return n, err
}

// jarAdapter is an adapter whose repository is s, and the count of body
// bytes its client reads.
func jarAdapter(t *testing.T, s http.Handler) (*Adapter, string, *readCounter) {
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	counter := &readCounter{next: srv.Client().Transport}
	client := &http.Client{Transport: counter}
	osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"results":[]}`)
	}))
	t.Cleanup(osvSrv.Close)
	a := New(Options{
		HTTP: client, Central: srv.URL + "/central/", Google: srv.URL + "/google/", PluginPortal: srv.URL + "/portal/",
		OSV:           osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL}),
		MavenSettings: filepath.Join(t.TempDir(), "settings.xml"),
	})
	return a, srv.URL + "/central/", counter
}

func TestJarJava(t *testing.T) {
	// The directory's end names only resources: the classes are found
	// further back.
	var resources []jarEntry
	for i := range 3000 {
		resources = append(resources, jarEntry{name: fmt.Sprintf("META-INF/resources/a-rather-long-resource-name-%04d.txt", i), data: []byte("x")})
	}
	cases := []struct {
		name    string
		entries []jarEntry
		zip64   bool
		prefix  string
		want    int
	}{
		{name: "deflated", entries: append(classes("a", 4, 55, false), classes("b", 4, 55, false)...), want: 11},
		{name: "stored", entries: append(classes("a", 2, 61, true), classes("b", 2, 61, true)...), want: 17},
		{name: "highest of the classes read", entries: []jarEntry{{name: "a/A.class", major: 52}, {name: "b/B.class", major: 55}, {name: "c/C.class", major: 52}}, want: 11},
		{name: "multi-release", entries: append(append(
			[]jarEntry{{name: "META-INF/MANIFEST.MF", data: []byte("Multi-Release: true\n")}},
			classes("org/example", 4, 52, false)...),
			jarEntry{name: "META-INF/versions/17/org/example/C0.class", major: 61},
			jarEntry{name: "META-INF/versions/17/org/example/C1.class", major: 61},
			jarEntry{name: "META-INF/versions/9/module-info.class", major: 53},
			jarEntry{name: "module-info.class", major: 53},
		), want: 8},
		{name: "zip64", entries: append(classes("a", 3, 65, false), classes("b", 3, 65, true)...), zip64: true, want: 21},
		{name: "large directory", entries: classes("org/example/big", 3000, 61, false), want: 17},
		{name: "classes before many resources", entries: append(classes("org/example", 5, 55, false), resources...), want: 11},
		{name: "bytes before the zip", entries: classes("p", 3, 55, false), prefix: "#!/bin/sh\nexec java -jar \"$0\"\n", want: 11},
	}
	// Each jar is read as it is, and with a large file after its classes,
	// so that they are not in the bytes read for the directory.
	blob := jarEntry{name: "z/blob.bin", data: bytes.Repeat([]byte("0123456789abcdef"), 16<<10), stored: true}
	for _, tc := range cases {
		for _, far := range []bool{false, true} {
			name := tc.name
			entries := tc.entries
			if far {
				name += ", far"
				entries = append(slices.Clone(entries), blob)
			}
			t.Run(name, func(t *testing.T) {
				jar := buildJar(t, entries...)
				if tc.zip64 {
					jar = zip64(t, jar)
				}
				jar = append([]byte(tc.prefix), jar...)
				s := &jarServer{files: map[string][]byte{"/central/com/example/lib/1.0/lib-1.0.jar": jar}}
				a, repo, _ := jarAdapter(t, s)
				got, err := a.jarJava(context.Background(), repo, nil, gav{"com.example", "lib", "1.0"})
				if err != nil || got != tc.want {
					t.Fatalf("jarJava = %d, %v; want %d", got, err, tc.want)
				}
				t.Logf("%d requests, %d of %d bytes", s.requests.Load(), s.sent.Load(), len(jar))
				if sent := s.sent.Load(); len(jar) > 2*jarTail && sent > int64(len(jar))/2 {
					t.Errorf("sent %d bytes of a %d-byte jar", sent, len(jar))
				}
				// The tail, more of the directory when its end names
				// too few classes, and each class at most.
				if n := s.requests.Load(); n > 2+jarClasses {
					t.Errorf("%d requests", n)
				}
				// The answer is kept.
				before := s.requests.Load()
				if again, _ := a.jarJava(context.Background(), repo, nil, gav{"com.example", "lib", "1.0"}); again != got || s.requests.Load() != before {
					t.Errorf("second read: %d, %d requests", again, s.requests.Load()-before)
				}
			})
		}
	}
}

// A large jar reads its tail, the classes, and nothing else.
func TestJarJavaReadsLittle(t *testing.T) {
	entries := classes("org/example/core", 400, 61, false)
	entries = append(entries, jarEntry{name: "org/example/blob.bin", data: bytes.Repeat([]byte{0, 1, 2, 3, 4, 5, 6, 7}, 512<<10), stored: true})
	entries = append(entries, classes("org/example/api", 400, 61, false)...)
	jar := buildJar(t, entries...)
	s := &jarServer{files: map[string][]byte{"/central/com/example/lib/1.0/lib-1.0.jar": jar}}
	a, repo, _ := jarAdapter(t, s)
	got, err := a.jarJava(context.Background(), repo, nil, gav{"com.example", "lib", "1.0"})
	if err != nil || got != 17 {
		t.Fatalf("jarJava = %d, %v", got, err)
	}
	if sent := s.sent.Load(); sent > 2*jarTail+16<<10 {
		t.Errorf("sent %d bytes of a %d-byte jar", sent, len(jar))
	}
}

// The classes far apart are read in requests sent at once, one each.
func TestJarJavaReadsClassesAtOnce(t *testing.T) {
	blob := func(name string) jarEntry {
		return jarEntry{name: name, data: bytes.Repeat([]byte("0123456789abcdef"), 16<<10), stored: true}
	}
	jar := buildJar(t, jarEntry{name: "a/A.class", major: 52}, blob("a/blob.bin"), jarEntry{name: "b/B.class", major: 55},
		blob("b/blob.bin"), jarEntry{name: "c/C.class", major: 52}, blob("c/blob.bin"))
	files := &jarServer{files: map[string][]byte{"/central/com/example/lib/1.0/lib-1.0.jar": jar}}
	var mu sync.Mutex
	var ranges []string
	arrived := make(chan struct{}, 8)
	all := make(chan struct{})
	go func() {
		for range jarClasses {
			<-arrived
		}
		close(all)
	}()
	a, repo, _ := jarAdapter(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rng := r.Header.Get("Range")
		mu.Lock()
		ranges = append(ranges, rng)
		mu.Unlock()
		if !strings.HasPrefix(rng, "bytes=-") {
			arrived <- struct{}{}
			select {
			case <-all:
			case <-time.After(5 * time.Second):
				http.Error(w, "classes read one by one", http.StatusTeapot)
				return
			}
		}
		files.ServeHTTP(w, r)
	}))
	got, err := a.jarJava(context.Background(), repo, nil, gav{"com.example", "lib", "1.0"})
	if err != nil || got != 11 {
		t.Fatalf("jarJava = %d, %v; ranges %v", got, err, ranges)
	}
	if len(ranges) != 1+jarClasses {
		t.Errorf("ranges %v, want the tail and one per class", ranges)
	}
}

// A server that ignores Range is not asked for the whole jar: the answer
// is "not checked", and the body is dropped unread.
func TestJarJavaNoRange(t *testing.T) {
	jar := buildJar(t, append(classes("a", 3, 61, false), jarEntry{name: "blob", data: bytes.Repeat([]byte("0123456789abcdef"), 1<<17), stored: true})...)
	s := &jarServer{files: map[string][]byte{"/central/com/example/lib/1.0/lib-1.0.jar": jar}, noRange: true}
	a, repo, counter := jarAdapter(t, s)
	got, err := a.jarJava(context.Background(), repo, nil, gav{"com.example", "lib", "1.0"})
	if err != nil || got != 0 {
		t.Fatalf("jarJava = %d, %v; want not checked", got, err)
	}
	if n := s.requests.Load(); n != 1 {
		t.Errorf("%d requests", n)
	}
	if read := counter.read.Load(); read > 64<<10 {
		t.Errorf("read %d bytes of a %d-byte body", read, len(jar))
	}
}

// No jar, or a file that is not a jar, is not checked; an error reaching
// the repository is an error.
func TestJarJavaNotChecked(t *testing.T) {
	s := &jarServer{files: map[string][]byte{
		"/central/com/example/notzip/1.0/notzip-1.0.jar":   bytes.Repeat([]byte("<html>"), 100),
		"/central/com/example/noclass/1.0/noclass-1.0.jar": buildJar(t, jarEntry{name: "README", data: []byte("hi")}),
	}}
	a, repo, _ := jarAdapter(t, s)
	for _, art := range []string{"missing", "notzip", "noclass"} {
		got, err := a.jarJava(context.Background(), repo, nil, gav{"com.example", art, "1.0"})
		if err != nil || got != 0 {
			t.Errorf("%s: %d, %v", art, got, err)
		}
	}
	failing, frepo, _ := jarAdapter(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusForbidden)
	}))
	if _, err := failing.jarJava(context.Background(), frepo, nil, gav{"com.example", "lib", "1.0"}); err == nil {
		t.Error("403: no error")
	}
}

// jarRepo is a javaRepo that also serves POMs and jars.
type jarRepo struct {
	*javaRepo
	mu      sync.Mutex
	jars    map[string][]byte // by group:artifact:version
	poms    map[string]string
	jarHits map[string]int
}

func (r *jarRepo) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	path := strings.TrimPrefix(req.URL.Path, "/central/")
	for coord, jar := range r.jars {
		parts := strings.Split(coord, ":")
		base := strings.ReplaceAll(parts[0], ".", "/") + "/" + parts[1] + "/" + parts[2] + "/" + parts[1] + "-" + parts[2]
		if path == base+".jar" {
			r.mu.Lock()
			r.jarHits[parts[0]+":"+parts[1]]++
			r.mu.Unlock()
			http.ServeContent(w, req, "x.jar", time.Time{}, bytes.NewReader(jar))
			return
		}
	}
	for coord, pom := range r.poms {
		parts := strings.Split(coord, ":")
		if path == strings.ReplaceAll(parts[0], ".", "/")+"/"+parts[1]+"/"+parts[2]+"/"+parts[1]+"-"+parts[2]+".pom" {
			fmt.Fprint(w, pom)
			return
		}
	}
	if strings.HasSuffix(path, ".jar") {
		r.mu.Lock()
		r.jarHits[path]++
		r.mu.Unlock()
	}
	r.javaRepo.ServeHTTP(w, req)
}

// Assess reads a version's jar when it has no .module or one that names
// no Java version, and only then.
func TestAssessJavaFromJar(t *testing.T) {
	jar := func(major int) []byte {
		return buildJar(t, append(classes("a", 2, major, false), classes("b", 2, major, false)...)...)
	}
	repo := &jarRepo{
		javaRepo: &javaRepo{hits: map[string]int{}, artifacts: map[string][][2]any{
			// Hibernate: the newest versions publish a .module; those
			// before them do not, and need Java 17 too.
			"com.example:orm": versionsNeeding("6.0", -1, "6.1", -1, "7.0", -1, "7.1", -1, "7.2", 17),
			// Jackson: a .module that names no Java version.
			"com.example:noattr": versionsNeeding("1.0", 0, "2.0", 0),
			// A module that names its Java: the jar is not read.
			"com.example:named": versionsNeeding("1.0", 8, "2.0", 11),
			// A POM-only artifact.
			"com.example:pomonly": versionsNeeding("1.0", -1, "2.0", -1),
		}},
		jars: map[string][]byte{
			"com.example:orm:6.0": jar(55), "com.example:orm:6.1": jar(55), "com.example:orm:7.0": jar(61), "com.example:orm:7.1": jar(61),
			"com.example:noattr:1.0": jar(52), "com.example:noattr:2.0": jar(52),
			"com.example:named:1.0": jar(52), "com.example:named:2.0": jar(52),
		},
		poms: map[string]string{
			"com.example:pomonly:2.0": `<project><groupId>com.example</groupId><artifactId>pomonly</artifactId><version>2.0</version><packaging>pom</packaging></project>`,
		},
		jarHits: map[string]int{},
	}
	a, _, _ := jarAdapter(t, repo)
	root := writeTree(t, map[string]string{
		"pom.xml": `<project><groupId>g</groupId><artifactId>app</artifactId><version>1</version>
  <properties><maven.compiler.release>11</maven.compiler.release></properties>
  <dependencies>
    <dependency><groupId>com.example</groupId><artifactId>orm</artifactId><version>6.0</version></dependency>
    <dependency><groupId>com.example</groupId><artifactId>noattr</artifactId><version>1.0</version></dependency>
    <dependency><groupId>com.example</groupId><artifactId>named</artifactId><version>1.0</version></dependency>
    <dependency><groupId>com.example</groupId><artifactId>pomonly</artifactId><version>1.0</version><type>pom</type></dependency>
  </dependencies>
</project>`,
	})
	projects := loadTree(t, a, root)
	app := projects[0]
	out := ecosystem.AssessAll(context.Background(), a, projects)
	check := func(name, wantUpdate string, wantCompat map[string]ecosystem.Compatibility) {
		t.Helper()
		j := depIndex(t, app, name)
		dep, r := app.Dependencies[j], out[0][j]
		if r.Err != "" {
			t.Fatalf("%s: %s", name, r.Err)
		}
		o := updates.Choose(updates.Input{V: Versioning{}, Versions: r.Versions, Floors: []updates.Floor{{Version: dep.Resolved, Spec: dep.EffectiveSpec}}, PastSpec: true}, updates.CompatibleStable)
		if o.Update != wantUpdate {
			t.Errorf("%s: update %q, want %q", name, o.Update, wantUpdate)
		}
		for _, pv := range r.Versions {
			if want, ok := wantCompat[pv.Version]; ok && pv.Compat != want {
				t.Errorf("%s %s: %v, want %v (%s)", name, pv.Version, pv.Compat, want, pv.Reason)
			}
		}
	}
	check("com.example:orm", "6.1", map[string]ecosystem.Compatibility{"6.1": ecosystem.Compatible, "7.0": ecosystem.Incompatible, "7.2": ecosystem.Incompatible})
	check("com.example:noattr", "2.0", map[string]ecosystem.Compatibility{"2.0": ecosystem.Compatible})
	check("com.example:named", "2.0", map[string]ecosystem.Compatibility{"2.0": ecosystem.Compatible})
	check("com.example:pomonly", "2.0", map[string]ecosystem.Compatibility{"2.0": ecosystem.CompatUnknown})
	if got := out[0][depIndex(t, app, "com.example:orm")].Versions[0].Reason; got != "7.2 needs Java 17, but this project builds for Java 11." {
		t.Errorf("orm 7.2 reason: %q", got)
	}
	repo.mu.Lock()
	defer repo.mu.Unlock()
	if n := repo.jarHits["com.example:named"]; n != 0 {
		t.Errorf("named: %d jar reads", n)
	}
}
