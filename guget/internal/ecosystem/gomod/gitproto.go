package gomod

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// guget reads a git repository over smart HTTP itself, as `git
// ls-remote` and a shallow `git fetch` would
// (Documentation/gitprotocol-http.txt, gitprotocol-v2.txt,
// gitformat-pack.txt): the refs a repository advertises, and a few files of
// a few commits. It never clones. Where the server filters (filter tree:0,
// as partial clones use), it fetches each commit alone, then only the trees
// on the way to the files, a level at a time, then the files' blobs; the
// whole of a large repository never comes down.

// maxPack bounds a packfile guget reads.
const maxPack = 64 << 20

// gitRef is one advertised ref and the commit it names (peeled, for an
// annotated tag).
type gitRef struct {
	name, hash string
}

// gitRepo is one repository over smart HTTP.
type gitRepo struct {
	c   *proxyClient
	url string // without a trailing slash

	// v2 is true when the server speaks protocol version 2; caps are its
	// capabilities ("fetch" carries "filter" when it filters).
	v2   bool
	caps map[string]string
	// refs and v0caps are the advertised refs and capabilities when the
	// server spoke version 0 or 1.
	refs   []gitRef
	v0caps map[string]bool

	// objects holds every object fetched so far, by hash.
	objects map[string]gitObject
	// filter is the filter commits are fetched with: "tree:0" until the
	// server refuses it, then "blob:none", then "" (none).
	filter  string
	triedTo bool
	// noTreeWant is true once the server has left out a tree asked for
	// with tree:0.
	noTreeWant bool
}

// pktLine appends s as one pkt-line.
func pktLine(buf *bytes.Buffer, s string) {
	fmt.Fprintf(buf, "%04x%s", len(s)+4, s)
}

// readPkt reads one pkt-line from data: its payload, and flush (0000),
// delim (0001), or response-end (0002) as special.
func readPkt(data []byte) (payload []byte, special int, rest []byte, err error) {
	if len(data) < 4 {
		return nil, 0, nil, errors.New("git: truncated pkt-line")
	}
	n, err := strconv.ParseUint(string(data[:4]), 16, 16)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("git: bad pkt-line length %q", data[:4])
	}
	if n < 4 {
		return nil, int(n) + 1, data[4:], nil
	}
	if int(n) > len(data) {
		return nil, 0, nil, errors.New("git: truncated pkt-line")
	}
	return data[4:n], 0, data[n:], nil
}

// request sends one smart-HTTP request with the repository's
// credentials.
func (r *gitRepo) request(ctx context.Context, method, target string, body []byte, contentType string, v2 bool) ([]byte, error) {
	req := fetch.Request{Method: method, URL: target, Body: body, MaxBody: maxPack, Header: http.Header{}}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Accept", strings.Replace(contentType, "-request", "-result", 1))
	}
	if v2 {
		req.Header.Set("Git-Protocol", "version=2")
	}
	return r.c.gitDo(ctx, r.url, req)
}

// discover reads the repository's advertisement: protocol version 2's
// capabilities, or version 0's refs.
func (r *gitRepo) discover(ctx context.Context) error {
	body, err := r.request(ctx, http.MethodGet, r.url+"/info/refs?service=git-upload-pack", nil, "", true)
	if err != nil {
		return err
	}
	var lines []string
	for data := body; len(data) > 0; {
		payload, special, rest, err := readPkt(data)
		if err != nil {
			return err
		}
		data = rest
		if special == 0 {
			lines = append(lines, strings.TrimSuffix(string(payload), "\n"))
		}
	}
	if len(lines) > 0 && strings.HasPrefix(lines[0], "# service=") {
		lines = lines[1:]
	}
	if len(lines) == 0 {
		return nil // an empty repository
	}
	if lines[0] == "version 2" {
		r.v2 = true
		r.caps = map[string]string{}
		for _, l := range lines[1:] {
			k, v, _ := strings.Cut(l, "=")
			r.caps[k] = v
		}
		return nil
	}
	// Version 0: "<hash> <ref>\0<capabilities>", then "<hash> <ref>"; an
	// annotated tag is followed by "<hash> <ref>^{}", its commit.
	peeled := map[string]string{}
	r.v0caps = map[string]bool{}
	for i, l := range lines {
		if i == 0 {
			var caps string
			l, caps, _ = strings.Cut(l, "\x00")
			for _, c := range strings.Fields(caps) {
				name, _, _ := strings.Cut(c, "=")
				r.v0caps[name] = true
			}
		}
		hash, name, ok := strings.Cut(l, " ")
		if !ok || len(hash) != 40 {
			continue
		}
		if base, ok := strings.CutSuffix(name, "^{}"); ok {
			peeled[base] = hash
			continue
		}
		r.refs = append(r.refs, gitRef{name: name, hash: hash})
	}
	for i := range r.refs {
		if h, ok := peeled[r.refs[i].name]; ok {
			r.refs[i].hash = h
		}
	}
	return nil
}

// listRefs returns the refs under prefixes, and HEAD.
func (r *gitRepo) listRefs(ctx context.Context, prefixes ...string) ([]gitRef, error) {
	if !r.v2 {
		var out []gitRef
		for _, ref := range r.refs {
			for _, p := range prefixes {
				if strings.HasPrefix(ref.name, p) || ref.name == "HEAD" {
					out = append(out, ref)
					break
				}
			}
		}
		return out, nil
	}
	var buf bytes.Buffer
	pktLine(&buf, "command=ls-refs\n")
	buf.WriteString("0001")
	pktLine(&buf, "peel\n")
	pktLine(&buf, "symrefs\n")
	pktLine(&buf, "ref-prefix HEAD\n")
	for _, p := range prefixes {
		pktLine(&buf, "ref-prefix "+p+"\n")
	}
	buf.WriteString("0000")
	body, err := r.request(ctx, http.MethodPost, r.url+"/git-upload-pack", buf.Bytes(), "application/x-git-upload-pack-request", true)
	if err != nil {
		return nil, err
	}
	var out []gitRef
	for data := body; len(data) > 0; {
		payload, special, rest, err := readPkt(data)
		if err != nil {
			return nil, err
		}
		data = rest
		if special != 0 {
			continue
		}
		// "<hash> <ref> [symref-target:<t>] [peeled:<hash>]"
		fields := strings.Fields(string(payload))
		if len(fields) < 2 || len(fields[0]) != 40 {
			continue
		}
		ref := gitRef{name: fields[1], hash: fields[0]}
		for _, f := range fields[2:] {
			if h, ok := strings.CutPrefix(f, "peeled:"); ok {
				ref.hash = h
			}
		}
		out = append(out, ref)
	}
	return out, nil
}

// gitObject is one object of a packfile.
type gitObject struct {
	kind string // commit, tree, blob, tag
	data []byte
}

// fetchObjects fetches wants, with the fetch arguments args (deepen,
// filter), and returns the objects of the pack, by hash.
func (r *gitRepo) fetchObjects(ctx context.Context, wants []string, args ...string) (map[string]gitObject, error) {
	var buf bytes.Buffer
	if r.v2 {
		pktLine(&buf, "command=fetch\n")
		buf.WriteString("0001")
		pktLine(&buf, "no-progress\n")
		pktLine(&buf, "ofs-delta\n")
		for _, a := range args {
			pktLine(&buf, a+"\n")
		}
		for _, w := range wants {
			pktLine(&buf, "want "+w+"\n")
		}
		pktLine(&buf, "done\n")
		buf.WriteString("0000")
	} else {
		// Version 0: the first want carries the capabilities guget uses.
		caps := []string{}
		for _, c := range []string{"side-band-64k", "ofs-delta", "shallow", "no-progress"} {
			if r.v0caps[c] {
				caps = append(caps, c)
			}
		}
		if !r.v0caps["side-band-64k"] {
			return nil, errors.New("git: the server does not offer side-band-64k")
		}
		for i, w := range wants {
			line := "want " + w
			if i == 0 {
				line += " " + strings.Join(caps, " ")
			}
			pktLine(&buf, line+"\n")
		}
		for _, a := range args {
			if strings.HasPrefix(a, "deepen ") && !r.v0caps["shallow"] || strings.HasPrefix(a, "filter ") && !r.v0caps["filter"] {
				continue
			}
			pktLine(&buf, a+"\n")
		}
		buf.WriteString("0000")
		pktLine(&buf, "done\n")
	}
	body, err := r.request(ctx, http.MethodPost, r.url+"/git-upload-pack", buf.Bytes(), "application/x-git-upload-pack-request", r.v2)
	if err != nil {
		return nil, err
	}
	// Version 2 sends sections (shallow-info, then packfile); version 0
	// sends shallow lines and NAK. Then the pack comes as side-band lines:
	// 1 is pack data, 2 progress, 3 an error.
	var pack bytes.Buffer
	inPack := false
	for data := body; len(data) > 0; {
		payload, special, rest, err := readPkt(data)
		if err != nil {
			return nil, err
		}
		data = rest
		switch {
		case special != 0:
			continue
		case !inPack:
			line := strings.TrimSuffix(string(payload), "\n")
			if line == "packfile" || line == "NAK" || strings.HasPrefix(line, "ACK ") {
				inPack = true
			} else if msg, ok := strings.CutPrefix(line, "ERR "); ok {
				return nil, fmt.Errorf("git: %s", msg)
			}
		case len(payload) > 0 && payload[0] == 1:
			pack.Write(payload[1:])
		case len(payload) > 0 && payload[0] == 3:
			return nil, fmt.Errorf("git: %s", strings.TrimSpace(string(payload[1:])))
		}
	}
	return parsePack(pack.Bytes())
}

var gitKinds = map[int]string{1: "commit", 2: "tree", 3: "blob", 4: "tag"}

// parsePack reads a version 2 or 3 packfile, resolving deltas against
// objects in the same pack.
func parsePack(data []byte) (map[string]gitObject, error) {
	if len(data) < 12 || string(data[:4]) != "PACK" {
		return nil, errors.New("git: the server sent no packfile")
	}
	if v := binary.BigEndian.Uint32(data[4:]); v != 2 && v != 3 {
		return nil, fmt.Errorf("git: packfile version %d", v)
	}
	count := int(binary.BigEndian.Uint32(data[8:]))
	type entry struct {
		kind    int
		data    []byte
		base    int    // offset of an ofs-delta's base
		baseRef string // hash of a ref-delta's base
	}
	entries := map[int]*entry{}
	var order []int
	pos := 12
	for i := 0; i < count; i++ {
		start := pos
		if pos >= len(data) {
			return nil, errors.New("git: truncated packfile")
		}
		b := data[pos]
		pos++
		kind := int(b>>4) & 7
		size := uint64(b & 15)
		shift := 4
		for b&0x80 != 0 {
			if pos >= len(data) || shift > 56 {
				return nil, errors.New("git: truncated packfile")
			}
			b = data[pos]
			pos++
			size |= uint64(b&0x7f) << shift
			shift += 7
		}
		e := &entry{kind: kind}
		switch kind {
		case 6: // ofs-delta
			if pos >= len(data) {
				return nil, errors.New("git: truncated packfile")
			}
			b = data[pos]
			pos++
			off := int(b & 0x7f)
			for b&0x80 != 0 {
				if pos >= len(data) || off > 1<<40 {
					return nil, errors.New("git: truncated packfile")
				}
				b = data[pos]
				pos++
				off = (off+1)<<7 | int(b&0x7f)
			}
			e.base = start - off
		case 7: // ref-delta
			if pos+20 > len(data) {
				return nil, errors.New("git: truncated packfile")
			}
			e.baseRef = hex.EncodeToString(data[pos : pos+20])
			pos += 20
		}
		if size > maxPack {
			return nil, errors.New("git: object too large")
		}
		rd := bytes.NewReader(data[pos:])
		zr, err := zlib.NewReader(rd)
		if err != nil {
			return nil, fmt.Errorf("git: %w", err)
		}
		e.data, err = io.ReadAll(io.LimitReader(zr, int64(size)+1))
		if err != nil {
			return nil, fmt.Errorf("git: %w", err)
		}
		// Read the stream's end so rd stops after it.
		io.Copy(io.Discard, zr)
		if uint64(len(e.data)) != size {
			return nil, errors.New("git: object size mismatch")
		}
		pos = len(data) - rd.Len()
		entries[start] = e
		order = append(order, start)
	}

	out := map[string]gitObject{}
	resolved := map[int]gitObject{}
	var resolve func(off int, depth int) (gitObject, error)
	resolve = func(off int, depth int) (gitObject, error) {
		if o, ok := resolved[off]; ok {
			return o, nil
		}
		e := entries[off]
		if e == nil || depth > 64 {
			return gitObject{}, errors.New("git: bad delta base")
		}
		var o gitObject
		switch e.kind {
		case 1, 2, 3, 4:
			o = gitObject{kind: gitKinds[e.kind], data: e.data}
		case 6, 7:
			var base gitObject
			var err error
			if e.kind == 6 {
				base, err = resolve(e.base, depth+1)
			} else {
				var ok bool
				if base, ok = out[e.baseRef]; !ok {
					for _, other := range order {
						if other == off {
							continue
						}
						if b, err := resolve(other, depth+1); err == nil && objectHash(b) == e.baseRef {
							base, ok = b, true
							break
						}
					}
				}
				if !ok {
					err = errors.New("git: delta base not in the pack")
				}
			}
			if err != nil {
				return gitObject{}, err
			}
			data, err := applyDelta(base.data, e.data)
			if err != nil {
				return gitObject{}, err
			}
			o = gitObject{kind: base.kind, data: data}
		default:
			return gitObject{}, fmt.Errorf("git: object type %d", e.kind)
		}
		resolved[off] = o
		return o, nil
	}
	for _, off := range order {
		o, err := resolve(off, 0)
		if err != nil {
			return nil, err
		}
		out[objectHash(o)] = o
	}
	return out, nil
}

func objectHash(o gitObject) string {
	h := sha1.New()
	fmt.Fprintf(h, "%s %d\x00", o.kind, len(o.data))
	h.Write(o.data)
	return hex.EncodeToString(h.Sum(nil))
}

// applyDelta applies a git delta to base.
func applyDelta(base, delta []byte) ([]byte, error) {
	bad := errors.New("git: bad delta")
	varint := func() (uint64, bool) {
		var v uint64
		for shift := 0; shift < 64; shift += 7 {
			if len(delta) == 0 {
				return 0, false
			}
			b := delta[0]
			delta = delta[1:]
			v |= uint64(b&0x7f) << shift
			if b&0x80 == 0 {
				return v, true
			}
		}
		return 0, false
	}
	srcSize, ok1 := varint()
	dstSize, ok2 := varint()
	if !ok1 || !ok2 || srcSize != uint64(len(base)) || dstSize > maxPack {
		return nil, bad
	}
	out := make([]byte, 0, dstSize)
	for len(delta) > 0 {
		op := delta[0]
		delta = delta[1:]
		if op&0x80 != 0 {
			var off, size uint32
			for i := 0; i < 4; i++ {
				if op&(1<<i) != 0 {
					if len(delta) == 0 {
						return nil, bad
					}
					off |= uint32(delta[0]) << (8 * i)
					delta = delta[1:]
				}
			}
			for i := 0; i < 3; i++ {
				if op&(0x10<<i) != 0 {
					if len(delta) == 0 {
						return nil, bad
					}
					size |= uint32(delta[0]) << (8 * i)
					delta = delta[1:]
				}
			}
			if size == 0 {
				size = 0x10000
			}
			if uint64(off)+uint64(size) > uint64(len(base)) {
				return nil, bad
			}
			out = append(out, base[off:off+size]...)
		} else if op != 0 {
			if int(op) > len(delta) {
				return nil, bad
			}
			out = append(out, delta[:op]...)
			delta = delta[op:]
		} else {
			return nil, bad
		}
	}
	if uint64(len(out)) != dstSize {
		return nil, bad
	}
	return out, nil
}

// treeEntry finds name in a tree object: its hash and whether it is a
// directory.
func treeEntry(tree []byte, name string) (hash string, dir bool, ok bool) {
	for len(tree) > 0 {
		sp := bytes.IndexByte(tree, ' ')
		nul := bytes.IndexByte(tree, 0)
		if sp < 0 || nul < sp || nul+21 > len(tree) {
			return "", false, false
		}
		mode, entry := string(tree[:sp]), string(tree[sp+1:nul])
		h := hex.EncodeToString(tree[nul+1 : nul+21])
		tree = tree[nul+21:]
		if entry == name {
			return h, mode == "40000", true
		}
	}
	return "", false, false
}

// commitInfo reads a commit object's tree and committer time.
func commitInfo(data []byte) (tree string, when time.Time) {
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			break
		}
		if t, ok := strings.CutPrefix(line, "tree "); ok {
			tree = t
		}
		if c, ok := strings.CutPrefix(line, "committer "); ok {
			fields := strings.Fields(c)
			if len(fields) >= 2 {
				if sec, err := strconv.ParseInt(fields[len(fields)-2], 10, 64); err == nil {
					when = time.Unix(sec, 0).UTC()
				}
			}
		}
	}
	return tree, when
}

// filters reports whether the server filters objects in a fetch.
func (r *gitRepo) filters() bool {
	if r.v2 {
		return strings.Contains(" "+r.caps["fetch"]+" ", " filter ")
	}
	return r.v0caps["filter"]
}

// fetchInto fetches wants with args into r.objects.
func (r *gitRepo) fetchInto(ctx context.Context, wants []string, args ...string) error {
	objs, err := r.fetchObjects(ctx, wants, args...)
	if err != nil {
		return err
	}
	if r.objects == nil {
		r.objects = map[string]gitObject{}
	}
	for h, o := range objs {
		r.objects[h] = o
	}
	return nil
}

// missing is the hashes of hashes not yet fetched, without repeats.
func (r *gitRepo) missing(hashes []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, h := range hashes {
		if _, ok := r.objects[h]; !ok && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out
}

// fetchCommits fetches commits, each alone where the server filters: with
// tree:0, else blob:none (every tree), else everything.
func (r *gitRepo) fetchCommits(ctx context.Context, commits []string) error {
	wants := r.missing(commits)
	if len(wants) == 0 {
		return nil
	}
	if !r.triedTo {
		r.triedTo = true
		if r.filters() {
			r.filter = "tree:0"
		}
	}
	for {
		args := []string{"deepen 1"}
		if r.filter != "" {
			args = append(args, "filter "+r.filter)
		}
		err := r.fetchInto(ctx, wants, args...)
		if err == nil || fetch.IsContext(err) || r.filter == "" {
			return err
		}
		// A server that filters but not this way: GitHub takes tree:0 and
		// blob:none, and some servers blob:none only.
		if r.filter == "tree:0" {
			r.filter = "blob:none"
		} else {
			r.filter = ""
		}
	}
}

// fetchTrees fetches trees not yet fetched, each alone with tree:0 where
// the server sends a tree it is asked for that way; else with blob:none,
// which brings the trees under it too.
func (r *gitRepo) fetchTrees(ctx context.Context, trees []string) error {
	wants := r.missing(trees)
	if len(wants) == 0 {
		return nil
	}
	if r.filter == "" {
		// An unfiltered fetch already brought every tree.
		return errors.New("git: the server did not send a tree")
	}
	if !r.noTreeWant {
		if err := r.fetchInto(ctx, wants, "filter tree:0"); err != nil && fetch.IsContext(err) {
			return err
		}
		if wants = r.missing(wants); len(wants) == 0 {
			return nil
		}
		// go.googlesource.com filters with tree:0 but leaves a wanted
		// tree out.
		r.noTreeWant = true
	}
	return r.fetchInto(ctx, wants, "filter blob:none")
}

// lookPaths finds paths (slash-separated) in commits: the hash of each
// file found, by commit and path. A path a commit does not have, or has as
// a directory, is left out. Wants at each level go in one request.
func (r *gitRepo) lookPaths(ctx context.Context, commits []string, paths []string) (map[string]map[string]string, error) {
	if err := r.fetchCommits(ctx, commits); err != nil {
		return nil, err
	}
	type walk struct {
		commit, path string
		parts        []string
		tree         string
	}
	var walks []*walk
	for _, c := range commits {
		o, ok := r.objects[c]
		if !ok || o.kind != "commit" {
			return nil, errors.New("git: the server did not send the commit")
		}
		root, _ := commitInfo(o.data)
		for _, p := range paths {
			walks = append(walks, &walk{commit: c, path: p, parts: strings.Split(p, "/"), tree: root})
		}
	}
	out := map[string]map[string]string{}
	for len(walks) > 0 {
		var trees []string
		for _, w := range walks {
			trees = append(trees, w.tree)
		}
		if err := r.fetchTrees(ctx, trees); err != nil {
			return nil, err
		}
		var next []*walk
		for _, w := range walks {
			tree, ok := r.objects[w.tree]
			if !ok || tree.kind != "tree" {
				return nil, errors.New("git: the server did not send a tree")
			}
			h, dir, found := treeEntry(tree.data, w.parts[0])
			last := len(w.parts) == 1
			if !found || dir == last {
				continue
			}
			if last {
				if out[w.commit] == nil {
					out[w.commit] = map[string]string{}
				}
				out[w.commit][w.path] = h
				continue
			}
			w.parts, w.tree = w.parts[1:], h
			next = append(next, w)
		}
		walks = next
	}
	return out, nil
}

// readFiles reads the files at paths (slash-separated) in commit, by path;
// a file the commit does not have is left out.
func (r *gitRepo) readFiles(ctx context.Context, commit string, paths ...string) (map[string][]byte, error) {
	found, err := r.lookPaths(ctx, []string{commit}, paths)
	if err != nil {
		return nil, err
	}
	var blobs []string
	for _, h := range found[commit] {
		blobs = append(blobs, h)
	}
	if wants := r.missing(blobs); len(wants) > 0 {
		if err := r.fetchInto(ctx, wants); err != nil {
			if fetch.IsContext(err) {
				return nil, err
			}
			// A server that will not send an object by its hash: fetch
			// the commit whole.
			if err := r.fetchInto(ctx, []string{commit}, "deepen 1"); err != nil {
				return nil, err
			}
		}
	}
	out := map[string][]byte{}
	for p, h := range found[commit] {
		o, ok := r.objects[h]
		if !ok || o.kind != "blob" {
			return nil, errors.New("git: the server did not send a file")
		}
		out[p] = o.data
	}
	return out, nil
}

// commitTime is the committer time of commit.
func (r *gitRepo) commitTime(ctx context.Context, commit string) (time.Time, error) {
	if err := r.fetchCommits(ctx, []string{commit}); err != nil {
		return time.Time{}, err
	}
	c, ok := r.objects[commit]
	if !ok || c.kind != "commit" {
		return time.Time{}, errors.New("git: the server did not send the commit")
	}
	_, when := commitInfo(c.data)
	return when, nil
}
