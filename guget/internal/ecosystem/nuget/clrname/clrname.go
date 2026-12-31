// Package clrname reads the identity of a .NET assembly from its bytes, as
// AssemblyName.GetAssemblyName does. It loads and runs nothing.
package clrname

import (
	"bytes"
	"crypto/sha1"
	"debug/pe"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// ErrNotAssembly is a file that is no .NET assembly, such as a native library.
var ErrNotAssembly = errors.New("not a .NET assembly")

var errMalformed = errors.New("its .NET metadata is not valid")

// Name is an assembly's identity.
type Name struct {
	Name         string
	Version      [4]uint16
	Culture      string // "" is neutral
	PublicKey    []byte // empty when the assembly is not signed
	Retargetable bool
	// AnyCPU is set when the assembly runs on every processor.
	AnyCPU bool
}

// Token is the public key token in hex, or "null" without a key.
func (n Name) Token() string {
	if len(n.PublicKey) == 0 {
		return "null"
	}
	sum := sha1.Sum(n.PublicKey)
	token := sum[len(sum)-8:]
	slices.Reverse(token)
	return hex.EncodeToString(token)
}

// VersionText is the version, "1.0.0.0".
func (n Name) VersionText() string { return versionText(n.Version) }

func versionText(v [4]uint16) string { return fmt.Sprintf("%d.%d.%d.%d", v[0], v[1], v[2], v[3]) }

// String is AssemblyName.FullName.
func (n Name) String() string {
	culture := n.Culture
	if culture == "" {
		culture = "neutral"
	}
	s := fmt.Sprintf("%s, Version=%s, Culture=%s, PublicKeyToken=%s", n.Name, n.VersionText(), culture, n.Token())
	if n.Retargetable {
		s += ", Retargetable=Yes"
	}
	return s
}

// Reference is an assembly that another one refers to.
type Reference struct{ Name, Version, Token string } // Token is "" without a key

const (
	assemblyTable    = 0x20
	referenceTable   = 0x23
	flagPublicKey    = 0x1
	flagRetargetable = 0x100
	corILOnly        = 0x1
	cor32BitRequired = 0x2
	cor32BitPrefer   = 0x20000
)

// Read is the identity of the assembly in data. A file that is no PE image, or
// has no assembly manifest, is ErrNotAssembly.
func Read(data []byte) (Name, error) {
	name, _, err := ReadReferences(data)
	if name.Name != "" {
		return name, nil
	}
	return name, err
}

// ReadReferences is Read with the assemblies the one in data refers to, in the
// order it has them. When only those cannot be read, it returns the name with
// the error.
func ReadReferences(data []byte) (Name, []Reference, error) {
	file, err := pe.NewFile(bytes.NewReader(data))
	if err != nil {
		return Name{}, nil, ErrNotAssembly
	}
	defer file.Close()
	var dir pe.DataDirectory
	switch header := file.OptionalHeader.(type) {
	case *pe.OptionalHeader32:
		dir = header.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_COM_DESCRIPTOR]
	case *pe.OptionalHeader64:
		dir = header.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_COM_DESCRIPTOR]
	}
	if dir.VirtualAddress == 0 {
		return Name{}, nil, ErrNotAssembly
	}
	// at is size bytes of the image at the relative virtual address rva.
	at := func(rva, size uint32) (reader, bool) {
		for _, s := range file.Sections {
			if rva < s.VirtualAddress || uint64(rva)+uint64(size) > uint64(s.VirtualAddress)+uint64(s.Size) {
				continue
			}
			from := uint64(s.Offset) + uint64(rva-s.VirtualAddress)
			if from+uint64(size) <= uint64(len(data)) {
				return reader{data: data[from : from+uint64(size)]}, true
			}
		}
		return reader{}, false
	}
	cli, ok := at(dir.VirtualAddress, 72)
	if !ok {
		return Name{}, nil, errMalformed
	}
	cli.skip(8)
	rva, size := cli.u32(), cli.u32()
	flags := cli.u32()
	metadata, ok := at(rva, size)
	if !ok {
		return Name{}, nil, errMalformed
	}
	name, references, err := readMetadata(metadata.data)
	name.AnyCPU = file.Machine == pe.IMAGE_FILE_MACHINE_I386 && flags&corILOnly != 0 && (flags&cor32BitRequired == 0 || flags&cor32BitPrefer != 0)
	return name, references, err
}

// reader reads little-endian values. Past the end it gives zeros and sets
// failed.
type reader struct {
	data   []byte
	pos    int
	failed bool
}

func (r *reader) take(n int) []byte {
	if n < 0 || n > len(r.data)-r.pos {
		r.failed = true
		return make([]byte, max(0, min(n, 8)))
	}
	out := r.data[r.pos : r.pos+n]
	r.pos += n
	return out
}

func (r *reader) skip(n int)  { r.take(n) }
func (r *reader) u16() uint16 { return binary.LittleEndian.Uint16(r.take(2)) }
func (r *reader) u32() uint32 { return binary.LittleEndian.Uint32(r.take(4)) }

func (r *reader) index(wide bool) uint32 {
	if wide {
		return r.u32()
	}
	return uint32(r.u16())
}

// readMetadata reads the Assembly and AssemblyRef rows of a metadata root (ECMA-335 II.24.2).
func readMetadata(data []byte) (Name, []Reference, error) {
	r := &reader{data: data}
	if r.u32() != 0x424A5342 {
		return Name{}, nil, errMalformed
	}
	r.skip(8)
	r.skip(int(min(r.u32(), 1<<20))) // the version string
	r.skip(2)
	streams := map[string][]byte{}
	for range r.u16() {
		offset, size := uint64(r.u32()), uint64(r.u32())
		var name []byte
		for !r.failed {
			part := r.take(4)
			text, _, ended := bytes.Cut(part, []byte{0})
			name = append(name, text...)
			if ended || len(name) > 32 {
				break
			}
		}
		if r.failed || offset+size > uint64(len(data)) {
			return Name{}, nil, errMalformed
		}
		streams[string(name)] = data[offset : offset+size]
	}
	tables, ok := streams["#~"]
	if !ok {
		return Name{}, nil, errMalformed
	}
	t := &reader{data: tables}
	t.skip(6)
	heaps := t.take(1)[0]
	t.skip(1)
	valid := uint64(t.u32()) | uint64(t.u32())<<32
	t.skip(8)
	var rows [64]uint32
	for i := range rows {
		if valid&(1<<i) != 0 {
			rows[i] = t.u32()
		}
	}
	if t.failed {
		return Name{}, nil, errMalformed
	}
	if rows[assemblyTable] == 0 {
		return Name{}, nil, ErrNotAssembly // a module
	}
	if heaps&0x40 != 0 {
		t.skip(4)
	}
	wideString, wideGUID, wideBlob := heaps&1 != 0, heaps&2 != 0, heaps&4 != 0
	// skip passes the tables from one to another.
	skip := func(from, to int) bool {
		for i := from; i < to; i++ {
			if rows[i] == 0 {
				continue
			}
			width := rowWidth(i, &rows, wideString, wideGUID, wideBlob)
			if width == 0 || uint64(width)*uint64(rows[i]) > uint64(len(tables)) {
				return false
			}
			t.skip(width * int(rows[i]))
		}
		return true
	}
	if !skip(0, assemblyTable) {
		return Name{}, nil, errMalformed
	}
	start := t.pos
	var out Name
	t.skip(4) // the hash algorithm
	for i := range out.Version {
		out.Version[i] = t.u16()
	}
	out.Retargetable = t.u32()&flagRetargetable != 0
	key, name, culture := t.index(wideBlob), t.index(wideString), t.index(wideString)
	if t.failed {
		return Name{}, nil, errMalformed
	}
	var okKey, okName, okCulture bool
	out.PublicKey, okKey = blobAt(streams["#Blob"], key)
	out.Name, okName = stringAt(streams["#Strings"], name)
	out.Culture, okCulture = stringAt(streams["#Strings"], culture)
	if !okKey || !okName || !okCulture || out.Name == "" {
		return Name{}, nil, errMalformed
	}
	t.pos = start
	if !skip(assemblyTable, referenceTable) || uint64(rows[referenceTable]) > uint64(len(tables)) {
		return out, nil, errMalformed
	}
	references := make([]Reference, rows[referenceTable])
	for i := range references {
		var version [4]uint16
		for part := range version {
			version[part] = t.u16()
		}
		signed := t.u32()&flagPublicKey != 0
		key, okKey := blobAt(streams["#Blob"], t.index(wideBlob))
		name, okName := stringAt(streams["#Strings"], t.index(wideString))
		t.index(wideString) // the culture
		t.index(wideBlob)   // the hash
		if t.failed || !okKey || !okName {
			return out, nil, errMalformed
		}
		references[i] = Reference{Name: name, Version: versionText(version), Token: hex.EncodeToString(key)}
		if signed && len(key) > 0 {
			references[i].Token = Name{PublicKey: key}.Token()
		}
	}
	return out, references, nil
}

func stringAt(heap []byte, at uint32) (string, bool) {
	if at == 0 {
		return "", true
	}
	if uint64(at) >= uint64(len(heap)) {
		return "", false
	}
	text, _, ended := bytes.Cut(heap[at:], []byte{0})
	return string(text), ended && utf8.Valid(text)
}

func blobAt(heap []byte, at uint32) ([]byte, bool) {
	if at == 0 {
		return nil, true
	}
	if uint64(at) >= uint64(len(heap)) {
		return nil, false
	}
	r := &reader{data: heap[at:]}
	size := int(r.take(1)[0])
	switch {
	case size&0xC0 == 0x80:
		size = size&0x3F<<8 | int(r.take(1)[0])
	case size&0xE0 == 0xC0:
		b := r.take(3)
		size = size&0x1F<<24 | int(b[0])<<16 | int(b[1])<<8 | int(b[2])
	case size&0x80 != 0:
		return nil, false
	}
	blob := bytes.Clone(r.take(size))
	return blob, !r.failed
}

// columns are the columns of the tables up to AssemblyRef (ECMA-335 II.22): "2"
// and "4" are bytes, "s", "g" and "b" heap indexes, "t" and a hex number a row
// of that table, and "c" and a name a coded index.
var columns = [referenceTable + 1]string{
	0x00: "2 s g g g",
	0x01: "cResolutionScope s s",
	0x02: "4 s s cTypeDefOrRef t04 t06",
	0x03: "t04",
	0x04: "2 s b",
	0x05: "t06",
	0x06: "4 2 2 s b t08",
	0x07: "t08",
	0x08: "2 2 s",
	0x09: "t02 cTypeDefOrRef",
	0x0A: "cMemberRefParent s b",
	0x0B: "2 cHasConstant b",
	0x0C: "cHasCustomAttribute cCustomAttributeType b",
	0x0D: "cHasFieldMarshal b",
	0x0E: "2 cHasDeclSecurity b",
	0x0F: "2 4 t02",
	0x10: "4 t04",
	0x11: "b",
	0x12: "t02 t14",
	0x13: "t14",
	0x14: "2 s cTypeDefOrRef",
	0x15: "t02 t17",
	0x16: "t17",
	0x17: "2 s b",
	0x18: "2 t06 cHasSemantics",
	0x19: "t02 cMethodDefOrRef cMethodDefOrRef",
	0x1A: "s",
	0x1B: "b",
	0x1C: "2 cMemberForwarded s t1A",
	0x1D: "4 t06",
	0x1E: "4 4",
	0x1F: "4",
	0x20: "4 2 2 2 2 4 b s s",
	0x21: "4",
	0x22: "4 4 4",
	0x23: "2 2 2 2 4 b s s b",
}

// coded are the tables each coded index may name, and the bits its tag takes
// (ECMA-335 II.24.2.6).
var coded = map[string]struct {
	bits   int
	tables []int
}{
	"TypeDefOrRef":        {2, []int{0x02, 0x01, 0x1B}},
	"HasConstant":         {2, []int{0x04, 0x08, 0x17}},
	"HasCustomAttribute":  {5, []int{0x06, 0x04, 0x01, 0x02, 0x08, 0x09, 0x0A, 0x00, 0x0E, 0x17, 0x14, 0x11, 0x1A, 0x1B, 0x20, 0x23, 0x26, 0x27, 0x28, 0x2A, 0x2C, 0x2B}},
	"HasFieldMarshal":     {1, []int{0x04, 0x08}},
	"HasDeclSecurity":     {2, []int{0x02, 0x06, 0x20}},
	"MemberRefParent":     {3, []int{0x02, 0x01, 0x1A, 0x06, 0x1B}},
	"HasSemantics":        {1, []int{0x14, 0x17}},
	"MethodDefOrRef":      {1, []int{0x06, 0x0A}},
	"MemberForwarded":     {1, []int{0x04, 0x06}},
	"CustomAttributeType": {3, []int{0x06, 0x0A}},
	"ResolutionScope":     {2, []int{0x00, 0x1A, 0x23, 0x01}},
}

func rowWidth(table int, rows *[64]uint32, wideString, wideGUID, wideBlob bool) int {
	width := 0
	add := func(wide bool) {
		width += 2
		if wide {
			width += 2
		}
	}
	for _, column := range strings.Fields(columns[table]) {
		switch column[0] {
		case '2':
			width += 2
		case '4':
			width += 4
		case 's':
			add(wideString)
		case 'g':
			add(wideGUID)
		case 'b':
			add(wideBlob)
		case 't':
			var of int
			fmt.Sscanf(column[1:], "%x", &of)
			add(rows[of] > 0xFFFF)
		case 'c':
			index, wide := coded[column[1:]], false
			for _, of := range index.tables {
				wide = wide || rows[of] >= 1<<(16-index.bits)
			}
			add(wide)
		}
	}
	return width
}
