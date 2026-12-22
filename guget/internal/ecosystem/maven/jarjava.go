package maven

import (
	"bytes"
	"cmp"
	"compress/flate"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// A version with no Gradle Module Metadata, or one that names no Java
// version, is built by Maven or by Gradle without the attribute. Its jar
// still says which Java it needs: every class file names the class file
// version javac wrote for its release (52 for Java 8, 61 for Java 17).
// guget reads that from a few classes with HTTP range requests, a few
// kilobytes from the end of the jar and from each class, never the whole
// jar.

const (
	// jarTail is how much of a jar's end is read first: the end of the
	// central directory record, and the central directory itself when it
	// is small.
	jarTail = 64 << 10
	// maxCentralDir bounds how much of a central directory is read.
	maxCentralDir = 8 << 20
	// jarClasses is how many classes are read; the jar needs the highest
	// Java any of them needs.
	jarClasses = 3
	// classPrefix is how much of a deflated class is read: enough for the
	// block's Huffman tables and the first bytes of the class.
	classPrefix = 1 << 10
	// jarGap is how far apart two classes' bytes may be and still be read
	// in one request.
	jarGap = 8 << 10
)

// jarURL is where repo keeps g's jar: beside its POM.
func jarURL(repo string, g gav) string {
	return strings.TrimSuffix(pomURL(repo, g.group, g.artifact, g.version), ".pom") + ".jar"
}

// jarJava is the Java g's jar in repo needs, asked with cred (nil for
// none): the highest of the releases a few of its classes were compiled
// for. It is 0 when that cannot be told without downloading the jar: no
// jar (a POM-only artifact, an Android AAR), a server that ignores range
// requests, or a jar guget cannot read. An error is a failure to reach
// repo. A published jar does not change, so the answer is kept as POMs
// are.
func (a *Adapter) jarJava(ctx context.Context, repo string, cred *credential, g gav) (int, error) {
	base := fetch.Request{URL: jarURL(repo, g)}
	cctx := cred.apply(ctx, &base)
	return a.jars.Get(cctx, cacheKey(base), func(ctx context.Context, _ *int) (int, error) {
		java, err := (&jarReader{a: a, base: base}).java(ctx)
		if err == nil || errors.Is(err, errJarUnread) || fetch.IsNotFound(err) || errors.Is(err, fetch.ErrRangeIgnored) ||
			fetch.StatusCode(err) == http.StatusRequestedRangeNotSatisfiable {
			return java, nil // not checked
		}
		return 0, err
	})
}

// errJarUnread is a jar whose contents do not say which Java it needs.
var errJarUnread = errors.New("jar not read")

// jarReader reads parts of one jar.
type jarReader struct {
	a    *Adapter
	base fetch.Request
	size int64
}

// read is n bytes of the jar from off, and where they start; it learns the
// jar's size. A negative off reads the last n bytes.
func (r *jarReader) read(ctx context.Context, off, n int64) ([]byte, int64, error) {
	data, start, size, err := r.readRange(ctx, off, n)
	if err == nil {
		r.size = size
	}
	return data, start, err
}

// readRange is read without learning the size, for reads at once.
func (r *jarReader) readRange(ctx context.Context, off, n int64) (data []byte, start, size int64, err error) {
	req := r.base
	req.Header = req.Header.Clone()
	if req.Header == nil {
		req.Header = http.Header{}
	}
	if off < 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=-%d", n))
	} else {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+n-1))
	}
	req.Partial = true
	req.MaxBody = n
	resp, err := r.a.fetch.Do(ctx, req)
	if err != nil {
		return nil, 0, 0, err
	}
	start, size, ok := contentRange(resp.Header.Get("Content-Range"))
	switch {
	case !ok:
		return nil, 0, 0, errJarUnread
	case off >= 0 && start != off:
		return nil, 0, 0, errJarUnread
	case off < 0 && start+int64(len(resp.Body)) != size:
		return nil, 0, 0, errJarUnread
	}
	return resp.Body, start, size, nil
}

// contentRange reads "bytes 100-199/2000": the first byte's offset and the
// whole size.
func contentRange(h string) (start, size int64, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(h), "bytes ")
	if !found {
		return 0, 0, false
	}
	span, total, found := strings.Cut(rest, "/")
	first, _, found2 := strings.Cut(span, "-")
	if !found || !found2 {
		return 0, 0, false
	}
	start, err1 := strconv.ParseInt(first, 10, 64)
	size, err2 := strconv.ParseInt(total, 10, 64)
	if err1 != nil || err2 != nil || start < 0 || start >= size {
		return 0, 0, false
	}
	return start, size, true
}

// jarBytes are bytes of the jar from start.
type jarBytes struct {
	start int64
	data  []byte
}

// slice is the n bytes at off, if b holds them.
func (b jarBytes) slice(off, n int64) ([]byte, bool) {
	if off < b.start || off+n > b.start+int64(len(b.data)) {
		return nil, false
	}
	return b.data[off-b.start : off-b.start+n], true
}

// java reads the jar's end, the part of its central directory that names
// a few classes, and those classes' first bytes.
func (r *jarReader) java(ctx context.Context) (int, error) {
	data, start, err := r.read(ctx, -1, jarTail)
	if err != nil {
		return 0, err
	}
	tail := jarBytes{start, data}
	dirStart, dirEnd, shift, err := r.directory(ctx, tail)
	if err != nil {
		return 0, err
	}
	// The directory is read from its end, which the tail usually holds,
	// and further back only while too few classes are found.
	have := min(max(dirStart, tail.start), dirEnd)
	dir, _ := tail.slice(have, dirEnd-have)
	for {
		classes := jarClassEntries(dir, have == dirStart)
		if len(classes) >= jarClasses || have == dirStart {
			if len(classes) == 0 {
				return 0, errJarUnread
			}
			for i := range classes {
				classes[i].offset += shift
			}
			return r.classesJava(ctx, tail, pickClasses(classes, tail))
		}
		if dirEnd-have >= maxCentralDir {
			return 0, errJarUnread
		}
		from := max(dirStart, have-max(int64(len(dir)), jarTail), dirEnd-maxCentralDir)
		more, _, err := r.read(ctx, from, have-from)
		if err != nil {
			return 0, err
		}
		dir = append(more, dir...)
		have = from
	}
}

// Zip record signatures.
const (
	sigLocal       = 0x04034b50
	sigCentral     = 0x02014b50
	sigEnd         = 0x06054b50
	sigEnd64       = 0x06064b50
	sigEnd64Locate = 0x07064b50
)

// directory finds the central directory from the end of the jar, which
// tail holds: its first and end offsets in the jar, and how far bytes
// before the zip (a launcher script) shift the offsets it records. A
// ZIP64 jar's directory is found through its ZIP64 end record.
func (r *jarReader) directory(ctx context.Context, tail jarBytes) (start, end, shift int64, err error) {
	at := -1
	for i := len(tail.data) - 22; i >= 0 && i >= len(tail.data)-22-0xffff; i-- {
		if binary.LittleEndian.Uint32(tail.data[i:]) == sigEnd &&
			i+22+int(binary.LittleEndian.Uint16(tail.data[i+20:])) == len(tail.data) {
			at = i
			break
		}
	}
	if at < 0 {
		return 0, 0, 0, errJarUnread
	}
	rec := tail.data[at:]
	endAt := tail.start + int64(at)
	size := int64(binary.LittleEndian.Uint32(rec[12:]))
	offset := int64(binary.LittleEndian.Uint32(rec[16:]))
	if binary.LittleEndian.Uint16(rec[10:]) == 0xffff || size == 0xffffffff || offset == 0xffffffff {
		locator, ok := tail.slice(endAt-20, 20)
		if !ok || binary.LittleEndian.Uint32(locator) != sigEnd64Locate {
			return 0, 0, 0, errJarUnread
		}
		endAt = int64(binary.LittleEndian.Uint64(locator[8:]))
		rec, ok = tail.slice(endAt, 56)
		if !ok {
			if rec, _, err = r.read(ctx, endAt, 56); err != nil {
				return 0, 0, 0, err
			}
		}
		if len(rec) < 56 || binary.LittleEndian.Uint32(rec) != sigEnd64 {
			return 0, 0, 0, errJarUnread
		}
		size = int64(binary.LittleEndian.Uint64(rec[40:]))
		offset = int64(binary.LittleEndian.Uint64(rec[48:]))
	}
	// The directory ends where its end record starts.
	start = endAt - size
	if size < 0 || start < 0 || offset > start {
		return 0, 0, 0, errJarUnread
	}
	return start, endAt, start - offset, nil
}

// classEntry is a class the central directory names.
type classEntry struct {
	name       string
	method     uint16
	compressed int64
	offset     int64 // of its local header
}

// jarClassEntries lists the classes dir names that tell the jar's Java:
// not those for a later Java in a multi-release jar
// (META-INF/versions/N/), not module-info, stored or deflated. dir is the
// end of the central directory, whole when complete; otherwise it is read
// from the first entry whose chain of entries ends exactly at its end.
func jarClassEntries(dir []byte, complete bool) []classEntry {
	for from := 0; from+46 <= len(dir); from++ {
		if binary.LittleEndian.Uint32(dir[from:]) != sigCentral {
			if complete {
				return nil
			}
			continue
		}
		if entries, ok := centralEntries(dir[from:]); ok {
			return entries
		} else if complete {
			return nil
		}
	}
	return nil
}

// centralEntries reads central directory entries from the start of dir to
// its end; ok is false when they do not end exactly there.
func centralEntries(dir []byte) (out []classEntry, ok bool) {
	for len(dir) > 0 {
		if len(dir) < 46 || binary.LittleEndian.Uint32(dir) != sigCentral {
			return nil, false
		}
		flags := binary.LittleEndian.Uint16(dir[8:])
		method := binary.LittleEndian.Uint16(dir[10:])
		compressed := int64(binary.LittleEndian.Uint32(dir[20:]))
		uncompressed := int64(binary.LittleEndian.Uint32(dir[24:]))
		nameLen := int(binary.LittleEndian.Uint16(dir[28:]))
		extraLen := int(binary.LittleEndian.Uint16(dir[30:]))
		commentLen := int(binary.LittleEndian.Uint16(dir[32:]))
		offset := int64(binary.LittleEndian.Uint32(dir[42:]))
		n := 46 + nameLen + extraLen + commentLen
		if len(dir) < n {
			return nil, false
		}
		name := string(dir[46 : 46+nameLen])
		// A ZIP64 extra field holds, in order, each size and the offset
		// whose own field is all ones.
		extra := dir[46+nameLen : 46+nameLen+extraLen]
		for len(extra) >= 4 {
			id, size := binary.LittleEndian.Uint16(extra), int(binary.LittleEndian.Uint16(extra[2:]))
			if len(extra) < 4+size {
				break
			}
			if id == 0x0001 {
				field := extra[4 : 4+size]
				for _, v := range []*int64{&uncompressed, &compressed, &offset} {
					if *v != 0xffffffff {
						continue
					}
					if len(field) < 8 {
						break
					}
					*v = int64(binary.LittleEndian.Uint64(field))
					field = field[8:]
				}
			}
			extra = extra[4+size:]
		}
		dir = dir[n:]
		if flags&1 != 0 || (method != 0 && method != 8) || !strings.HasSuffix(name, ".class") ||
			strings.HasPrefix(name, "META-INF/") || path.Base(name) == "module-info.class" || compressed < 8 || offset < 0 {
			continue
		}
		out = append(out, classEntry{name: name, method: method, compressed: compressed, offset: offset})
	}
	return out, true
}

// pickClasses chooses which classes to read: those whose bytes tail holds
// already, then the smallest, each from another package while it can, so
// that one package compiled apart (a shaded library) does not decide.
func pickClasses(classes []classEntry, tail jarBytes) []classEntry {
	inTail := func(c classEntry) bool { return c.offset >= tail.start }
	slices.SortStableFunc(classes, func(x, y classEntry) int {
		if inTail(x) != inTail(y) {
			if inTail(x) {
				return -1
			}
			return 1
		}
		return cmp.Compare(x.compressed, y.compressed)
	})
	var picked []classEntry
	packages := map[string]bool{}
	for _, distinct := range []bool{true, false} {
		for _, c := range classes {
			if len(picked) == jarClasses {
				return picked
			}
			if distinct && packages[path.Dir(c.name)] || slices.Contains(picked, c) {
				continue
			}
			packages[path.Dir(c.name)] = true
			picked = append(picked, c)
		}
	}
	return picked
}

// classSpan is how much of the jar from c's local header is read for it:
// the header, with room for a name and extra field as long as the
// directory's, and the start of its data.
func classSpan(c classEntry) int64 {
	n := int64(30 + 2*len(c.name) + 256)
	if c.method == 0 {
		return n + 8
	}
	return n + min(c.compressed, classPrefix)
}

// classesJava reads each class's first bytes, in as few requests as the
// classes' places in the jar allow, sent at once, and returns the highest
// Java they need.
func (r *jarReader) classesJava(ctx context.Context, tail jarBytes, classes []classEntry) (int, error) {
	slices.SortFunc(classes, func(x, y classEntry) int { return cmp.Compare(x.offset, y.offset) })
	spans := make([]int64, len(classes))
	for i, c := range classes {
		spans[i] = min(classSpan(c), r.size-c.offset)
	}
	// A class the tail does not hold is read with the next ones near it.
	type group struct {
		off, end int64
		got      jarBytes
		err      error
	}
	var groups []*group
	for i, c := range classes {
		if _, ok := tail.slice(c.offset, spans[i]); ok {
			continue
		}
		if n := len(groups); n > 0 && c.offset >= groups[n-1].off && c.offset+spans[i] <= groups[n-1].end {
			continue
		}
		end := c.offset + spans[i]
		for _, next := range classes[i+1:] {
			if next.offset-end > jarGap {
				break
			}
			end = max(end, min(next.offset+classSpan(next), r.size))
		}
		groups = append(groups, &group{off: c.offset, end: end})
	}
	var wg sync.WaitGroup
	for _, g := range groups {
		wg.Go(func() {
			data, _, _, err := r.readRange(ctx, g.off, g.end-g.off)
			g.got, g.err = jarBytes{g.off, data}, err
		})
	}
	wg.Wait()
	java := 0
	for i, c := range classes {
		data, ok := tail.slice(c.offset, spans[i])
		for _, g := range groups {
			if ok || c.offset < g.off || c.offset >= g.end {
				continue
			}
			if g.err != nil {
				return 0, g.err
			}
			data, ok = g.got.slice(c.offset, spans[i])
			break
		}
		if !ok {
			// A server that answered less than the range asked for.
			got, _, err := r.read(ctx, c.offset, spans[i])
			if err != nil {
				return 0, err
			}
			data = got
		}
		need, err := r.classJava(ctx, c, data)
		if err != nil {
			return 0, err
		}
		java = max(java, need)
	}
	if java == 0 {
		return 0, errJarUnread
	}
	return java, nil
}

// classJava is the Java a class needs, from data, the start of its local
// header: Java N writes class file version 44+N. It is 0 when the bytes
// are not a class. A header longer than the directory's suggests is read
// again in full.
func (r *jarReader) classJava(ctx context.Context, c classEntry, data []byte) (int, error) {
	if len(data) < 30 || binary.LittleEndian.Uint32(data) != sigLocal {
		return 0, nil
	}
	at := int64(30 + int(binary.LittleEndian.Uint16(data[26:])) + int(binary.LittleEndian.Uint16(data[28:])))
	want := int64(8)
	if c.method == 8 {
		want = min(c.compressed, classPrefix)
	}
	if int64(len(data)) < at+want && c.offset+at+want <= r.size {
		more, _, err := r.read(ctx, c.offset, at+want)
		if err != nil {
			return 0, err
		}
		data = more
	}
	if int64(len(data)) < at+want {
		return 0, nil
	}
	body := data[at : at+want]
	var head [8]byte
	if c.method == 8 {
		// The first bytes inflate from the start of the stream; the rest
		// of it is not needed.
		if _, err := io.ReadFull(flate.NewReader(bytes.NewReader(body)), head[:]); err != nil {
			return 0, nil
		}
	} else {
		copy(head[:], body)
	}
	if binary.BigEndian.Uint32(head[:]) != 0xcafebabe {
		return 0, nil
	}
	major := int(binary.BigEndian.Uint16(head[6:]))
	if major < 45 || major > 44+99 {
		return 0, nil
	}
	return max(major-44, 1), nil
}
