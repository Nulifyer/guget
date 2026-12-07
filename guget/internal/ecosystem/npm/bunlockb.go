package npm

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/semver"
)

// bun.lockb is bun's binary lockfile, the default before bun 1.2 wrote the
// text bun.lock. guget reads it itself, following bun's serializer
// (src/install/lockfile/bun.lockb.rs, Package.rs's serializer, Buffers.rs)
// and the struct layouts it copies to disk byte for byte:
//
//	header   "#!/usr/bin/env bun\nbun-lockfile-format-v0\n"
//	format   u32: 2 (bun 0.1.7 and later, u32 semver numbers) or 3 (u64)
//	hash     32 bytes
//	size     u64: where the data ends
//	packages u64 count, u64 alignment (8), u64 field count (7 or 8),
//	         u64 begin, u64 end; then one column per field, in order:
//	         name, name_hash, resolution, dependencies, resolutions,
//	         meta, bin, scripts (absent before bun 0.6.8)
//	buffers  six arrays, each a u64 begin and u64 end: trees, hoisted
//	         dependency ids, resolutions (u32 package ids), dependencies
//	         (26 bytes each), external strings, string bytes
//
// Everything is little-endian. A string is 8 bytes: up to 8 bytes inline
// (ended by a zero byte), or, when the top bit of the last byte is set, a
// u32 offset and a u32 length (top bit cleared) into the string bytes.
//
// What guget takes from it is what `bun bun.lockb` prints as a yarn 1
// lockfile (printer/Yarn.rs): each package, the "name@range" requests that
// resolved to it, its version, and its dependencies and optional
// dependencies with their ranges.

const bunLockbHeader = "#!/usr/bin/env bun\nbun-lockfile-format-v0\n"

// Resolution tags (resolution.rs).
const (
	bunResRoot          = 1
	bunResNpm           = 2
	bunResFolder        = 4
	bunResLocalTarball  = 8
	bunResGithub        = 16
	bunResGit           = 32
	bunResSymlink       = 64
	bunResWorkspace     = 72
	bunResRemoteTarball = 80
	bunResModule        = 100
)

// Dependency behavior bits (install_types's Behavior).
const (
	bunDepProd     = 1 << 1
	bunDepOptional = 1 << 2
	bunDepPeer     = 1 << 4
)

// errBunLockbDamaged is returned for a bun.lockb whose offsets do not fit.
var errBunLockbDamaged = errors.New("bun.lockb is damaged or truncated; run bun install to write it again")

type bunLockb struct {
	packages    []bunPackage
	deps        []bunDependency
	resolutions []uint32
}

type bunPackage struct {
	name string
	tag  byte
	// version is the resolution as bun prints it ("1.2.3",
	// "github:owner/repo#commit", "workspace:packages/a").
	version string
	// semver orders npm resolutions; url breaks ties.
	major, minor, patch uint64
	pre, build, other   string
	depOff, depLen      uint32
}

type bunDependency struct {
	name     string
	behavior byte
	tag      byte
	literal  string
}

// bunReader reads the stored values of a bun.lockb.
type bunReader struct {
	data    []byte
	strings []byte
}

func (r *bunReader) u32(at int) uint32 { return binary.LittleEndian.Uint32(r.data[at:]) }
func (r *bunReader) u64(at int) uint64 { return binary.LittleEndian.Uint64(r.data[at:]) }

// str reads the 8-byte string at at.
func (r *bunReader) str(at int) string {
	b := r.data[at : at+8]
	if b[7]&0x80 == 0 {
		if n := bytes.IndexByte(b, 0); n >= 0 {
			return string(b[:n])
		}
		return string(b)
	}
	off := binary.LittleEndian.Uint32(b)
	n := binary.LittleEndian.Uint32(b[4:]) & 0x7fffffff
	if uint64(off)+uint64(n) > uint64(len(r.strings)) {
		return ""
	}
	return string(r.strings[off : off+n])
}

// array reads a buffer array's begin and end at *pos, moves *pos past the
// array, and returns where it is.
func (r *bunReader) array(pos *int, elem int) (start, count int, err error) {
	if *pos+16 > len(r.data) {
		return 0, 0, errBunLockbDamaged
	}
	begin, end := r.u64(*pos), r.u64(*pos+8)
	if begin == 0 || end < begin || end > uint64(len(r.data)) || (end-begin)%uint64(elem) != 0 {
		return 0, 0, errBunLockbDamaged
	}
	*pos = int(end)
	return int(begin), int(end-begin) / elem, nil
}

// parseBunLockb decodes a bun.lockb.
func parseBunLockb(data []byte) (*bunLockb, error) {
	if !bytes.HasPrefix(data, []byte(bunLockbHeader)) {
		return nil, errors.New("bun.lockb does not start with bun's lockfile header")
	}
	r := &bunReader{data: data}
	pos := len(bunLockbHeader)
	if len(data) < pos+4+32+8+40 {
		return nil, errBunLockbDamaged
	}
	format := r.u32(pos)
	var semverInt int
	switch format {
	case 2:
		semverInt = 4
	case 3:
		semverInt = 8
	default:
		return nil, fmt.Errorf("bun.lockb is format version %d, which guget does not read (it reads versions 2 and 3, written by bun 0.1.7 and later); run `bun install --save-text-lockfile` to write bun.lock", format)
	}
	pos += 4 + 32
	if r.u64(pos) > uint64(len(data)) {
		return nil, errBunLockbDamaged
	}
	pos += 8

	count, align, fields := r.u64(pos), r.u64(pos+8), r.u64(pos+16)
	begin, end := r.u64(pos+24), r.u64(pos+32)
	if align != 8 || (fields != 7 && fields != 8) || count >= 1<<32-1 {
		return nil, errBunLockbDamaged
	}
	// A resolution is a tag, 7 bytes of padding, and its value: at most
	// the npm arm, a string and a semver version (three numbers, padding
	// for u32 numbers, a prerelease and a build of 16 bytes each).
	resSize := 8 + 8 + 3*semverInt + (24-3*semverInt)%8 + 32
	columns := 8 + 8 + resSize + 8 + 8
	n := int(count)
	if begin > end || end > uint64(len(data)) || uint64(n)*uint64(columns) > end-begin {
		return nil, errBunLockbDamaged
	}

	// The buffers follow the package columns.
	pos = int(end)
	var arrays [6][2]int
	for i, elem := range []int{1, 4, 4, 26, 16, 1} {
		start, cnt, err := r.array(&pos, elem)
		if err != nil {
			return nil, err
		}
		arrays[i] = [2]int{start, cnt}
	}
	r.strings = data[arrays[5][0] : arrays[5][0]+arrays[5][1]]

	l := &bunLockb{}
	resStart, resCount := arrays[2][0], arrays[2][1]
	l.resolutions = make([]uint32, resCount)
	for i := range l.resolutions {
		l.resolutions[i] = r.u32(resStart + 4*i)
	}
	depStart, depCount := arrays[3][0], arrays[3][1]
	if depCount != resCount {
		return nil, errBunLockbDamaged
	}
	l.deps = make([]bunDependency, depCount)
	for i := range l.deps {
		at := depStart + 26*i
		l.deps[i] = bunDependency{name: r.str(at), behavior: data[at+16], tag: data[at+17], literal: r.str(at + 18)}
	}

	col := int(begin)
	nameCol, resCol := col, col+16*n
	depsCol := resCol + resSize*n
	l.packages = make([]bunPackage, n)
	for i := range l.packages {
		p := &l.packages[i]
		p.name = r.str(nameCol + 8*i)
		p.depOff, p.depLen = r.u32(depsCol+8*i), r.u32(depsCol+8*i+4)
		if uint64(p.depOff)+uint64(p.depLen) > uint64(depCount) {
			return nil, errBunLockbDamaged
		}
		r.resolution(p, resCol+resSize*i, semverInt)
	}
	if n == 0 || l.packages[0].tag != bunResRoot {
		return nil, errBunLockbDamaged
	}
	return l, nil
}

// resolution reads the resolution at at into p, and formats it the way
// resolution.rs's Formatter does with POSIX separators.
func (r *bunReader) resolution(p *bunPackage, at, semverInt int) {
	p.tag = r.data[at]
	v := at + 8
	switch p.tag {
	case bunResNpm:
		p.other = r.str(v) // the tarball URL
		num := func(k int) uint64 {
			if semverInt == 4 {
				return uint64(r.u32(v + 8 + 4*k))
			}
			return r.u64(v + 8 + 8*k)
		}
		p.major, p.minor, p.patch = num(0), num(1), num(2)
		tag := v + 8 + 3*semverInt + (24-3*semverInt)%8
		p.pre, p.build = r.str(tag), r.str(tag+16)
		var s strings.Builder
		s.WriteString(strconv.FormatUint(p.major, 10) + "." + strconv.FormatUint(p.minor, 10) + "." + strconv.FormatUint(p.patch, 10))
		if p.pre != "" {
			s.WriteString("-" + p.pre)
		}
		if p.build != "" {
			s.WriteString("+" + p.build)
		}
		p.version = s.String()
	case bunResFolder, bunResLocalTarball:
		p.other = r.str(v)
		p.version = strings.ReplaceAll(p.other, `\`, "/")
	case bunResRemoteTarball:
		p.other = r.str(v)
		p.version = p.other
	case bunResWorkspace:
		p.other = r.str(v)
		p.version = "workspace:" + strings.ReplaceAll(p.other, `\`, "/")
	case bunResSymlink:
		p.other = r.str(v)
		p.version = "link:" + strings.ReplaceAll(p.other, `\`, "/")
	case bunResModule:
		p.other = r.str(v)
		p.version = "module:" + p.other
	case bunResGit, bunResGithub:
		owner, repo, committish, resolved := r.str(v), r.str(v+8), r.str(v+16), r.str(v+24)
		var s strings.Builder
		if p.tag == bunResGit {
			s.WriteString("git+")
		} else {
			s.WriteString("github:")
		}
		switch {
		case owner != "":
			s.WriteString(owner + "/")
		case scpLikePath(repo):
			s.WriteString("ssh://")
		}
		s.WriteString(repo)
		switch {
		case resolved != "":
			if k := strings.LastIndexByte(resolved, '-'); k >= 0 {
				resolved = resolved[k+1:]
			}
			s.WriteString("#" + resolved)
		case committish != "":
			s.WriteString("#" + committish)
		}
		p.version = s.String()
		p.other = owner + "\x00" + repo + "\x00" + committish + "\x00" + resolved
	}
}

// scpLikePath is dependency.rs's is_scp_like_path: "host:path" or
// "user@host:path", not a URL.
func scpLikePath(s string) bool {
	if len(s) < 3 {
		return false
	}
	at := -1
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '@':
			if at < 0 {
				at = i
			}
		case ':':
			if strings.HasPrefix(s[i:], "://") {
				return false
			}
			return i > at+1
		case '/':
			return at >= 0 && i > at+1
		}
	}
	return false
}

// order is the order `bun bun.lockb` prints packages in: by name, then by
// resolution (Package.rs's Alphabetizer and resolution.rs's order).
func (a *bunPackage) order(b *bunPackage) int {
	if c := strings.Compare(a.name, b.name); c != 0 {
		return c
	}
	if a.tag != b.tag {
		return cmp.Compare(a.tag, b.tag)
	}
	if a.tag == bunResNpm {
		if c := semver.Compare("v"+a.version, "v"+b.version); c != 0 {
			return c
		}
	}
	return strings.Compare(a.other, b.other)
}

// yarnEntries are the entries `bun bun.lockb` prints, keyed by each
// "name@range" request that resolved to them, as parseYarnClassicEntries
// reads them from its output. A request printed twice keeps the later
// package, as reading the text does.
func (l *bunLockb) yarnEntries() map[string]*yarnEntry {
	n := len(l.packages)
	requested := make([][]int, n) // package -> dependency ids resolved to it
	for dep, pkg := range l.resolutions {
		if int(pkg) < n {
			requested[pkg] = append(requested[pkg], dep)
		}
	}
	requestedAs := func(dep int) string { return l.deps[dep].literal }
	requestedName := func(dep int) string {
		if strings.HasPrefix(requestedAs(dep), "npm:") {
			return l.deps[dep].name
		}
		return l.packages[l.resolutions[dep]].name
	}
	order := make([]int, 0, n)
	for i := 1; i < n; i++ {
		order = append(order, i)
	}
	slices.SortStableFunc(order, func(a, b int) int { return l.packages[a].order(&l.packages[b]) })

	out := map[string]*yarnEntry{}
	for _, i := range order {
		p := &l.packages[i]
		e := &yarnEntry{version: p.version, deps: map[string]string{}}
		reqs := requested[i]
		slices.SortStableFunc(reqs, func(a, b int) int {
			if c := strings.Compare(requestedName(a), requestedName(b)); c != 0 {
				return c
			}
			if c := cmp.Compare(l.deps[a].tag, l.deps[b].tag); c != 0 {
				return c
			}
			return strings.Compare(requestedAs(a), requestedAs(b))
		})
		for _, dep := range reqs {
			as := requestedAs(dep)
			if as == "" {
				as = "^" + p.version
			}
			desc := requestedName(dep) + "@" + as
			out[desc] = e
			if e.name == "" {
				// The first request printed names the entry, as
				// parseYarnClassicEntries reads it.
				e.name, _ = splitDescriptor(desc)
			}
		}
		for _, d := range l.deps[p.depOff : p.depOff+p.depLen] {
			b := d.behavior
			optional := b&bunDepOptional != 0 && b&bunDepPeer == 0
			if optional || b&bunDepProd != 0 {
				e.deps[d.name] = d.literal
			}
		}
	}
	return out
}
