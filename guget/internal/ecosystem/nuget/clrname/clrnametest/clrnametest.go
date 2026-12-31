// Package clrnametest builds the smallest .NET assemblies clrname reads, so
// tests need no compiled ones.
package clrnametest

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/clrname"
)

const (
	headerSize = 0x200
	sectionRVA = 0x2000
	cliSize    = 72
)

// Assembly is a PE image with a manifest for n, which refers to references, and
// no code.
func Assembly(n clrname.Name, references ...clrname.Reference) []byte {
	le := binary.LittleEndian
	text := []byte{0}
	str := func(s string) uint16 {
		if s == "" {
			return 0
		}
		at := len(text)
		text = append(append(text, s...), 0)
		return uint16(at)
	}
	blob, key := []byte{0}, uint16(0)
	if size := len(n.PublicKey); size > 0 {
		key = 1
		if size < 0x80 {
			blob = append(blob, byte(size))
		} else {
			blob = append(blob, byte(size>>8)|0x80, byte(size))
		}
		blob = append(blob, n.PublicKey...)
	}
	var tables []byte
	tables = append(tables, 0, 0, 0, 0, 2, 0, 0, 1)
	valid := uint64(1<<0 | 1<<0x20) // Module and Assembly
	if len(references) > 0 {
		valid |= 1 << 0x23 // AssemblyRef
	}
	tables = le.AppendUint64(tables, valid)
	tables = le.AppendUint64(tables, 0)
	tables = le.AppendUint32(le.AppendUint32(tables, 1), 1)
	if len(references) > 0 {
		tables = le.AppendUint32(tables, uint32(len(references)))
	}
	for _, v := range []uint16{0, str(n.Name + ".dll"), 1, 0, 0} {
		tables = le.AppendUint16(tables, v)
	}
	tables = le.AppendUint32(tables, 0x8004)
	for _, v := range n.Version {
		tables = le.AppendUint16(tables, v)
	}
	flags := uint32(0)
	if key != 0 {
		flags |= 1
	}
	if n.Retargetable {
		flags |= 0x100
	}
	tables = le.AppendUint32(tables, flags)
	for _, v := range []uint16{key, str(n.Name), str(n.Culture)} {
		tables = le.AppendUint16(tables, v)
	}
	for _, r := range references {
		for part := range strings.SplitSeq(r.Version, ".") {
			v, _ := strconv.ParseUint(part, 10, 16)
			tables = le.AppendUint16(tables, uint16(v))
		}
		tables = le.AppendUint32(tables, 0)
		at := uint16(0)
		if token, _ := hex.DecodeString(r.Token); len(token) > 0 {
			at = uint16(len(blob))
			blob = append(append(blob, byte(len(token))), token...)
		}
		for _, v := range []uint16{at, str(r.Name), 0, 0} {
			tables = le.AppendUint16(tables, v)
		}
	}

	streams := []struct {
		name string
		data []byte
	}{{"#~\x00\x00", tables}, {"#Strings\x00\x00\x00\x00", text}, {"#GUID\x00\x00\x00", make([]byte, 16)}, {"#Blob\x00\x00\x00", blob}}
	root := le.AppendUint32(nil, 0x424A5342)
	root = le.AppendUint16(le.AppendUint16(root, 1), 1)
	root = le.AppendUint32(le.AppendUint32(root, 0), 12)
	root = append(root, "v4.0.30319\x00\x00"...)
	root = le.AppendUint16(le.AppendUint16(root, 0), uint16(len(streams)))
	offset := len(root)
	for _, s := range streams {
		offset += 8 + len(s.name)
	}
	var body []byte
	for _, s := range streams {
		data := append(bytes.Clone(s.data), make([]byte, (4-len(s.data)%4)%4)...)
		root = le.AppendUint32(le.AppendUint32(root, uint32(offset+len(body))), uint32(len(data)))
		root = append(root, s.name...)
		body = append(body, data...)
	}
	root = append(root, body...)

	section := le.AppendUint32(nil, cliSize)
	section = le.AppendUint16(le.AppendUint16(section, 2), 5)
	section = le.AppendUint32(le.AppendUint32(section, sectionRVA+cliSize), uint32(len(root)))
	cliFlags := uint32(1)
	if !n.AnyCPU {
		cliFlags |= 2
	}
	section = le.AppendUint32(section, cliFlags)
	section = append(append(section, make([]byte, cliSize-len(section))...), root...)
	section = append(section, make([]byte, (0x200-len(section)%0x200)%0x200)...)

	image := make([]byte, 0x80)
	copy(image, "MZ")
	le.PutUint32(image[0x3c:], 0x80)
	image = append(image, "PE\x00\x00"...)
	for _, v := range []any{uint16(0x14c), uint16(1), uint32(0), uint32(0), uint32(0), uint16(0xe0), uint16(0x2102)} {
		image, _ = binary.Append(image, le, v)
	}
	optional := make([]byte, 0xe0)
	le.PutUint16(optional, 0x10b)
	le.PutUint32(optional[28:], 0x400000)
	le.PutUint32(optional[32:], 0x2000)
	le.PutUint32(optional[36:], 0x200)
	le.PutUint32(optional[56:], 0x4000)
	le.PutUint32(optional[60:], headerSize)
	le.PutUint16(optional[68:], 3)
	le.PutUint32(optional[92:], 16)
	le.PutUint32(optional[96+14*8:], sectionRVA)
	le.PutUint32(optional[96+14*8+4:], cliSize)
	image = append(image, optional...)
	header := make([]byte, 40)
	copy(header, ".text")
	le.PutUint32(header[8:], uint32(len(section)))
	le.PutUint32(header[12:], sectionRVA)
	le.PutUint32(header[16:], uint32(len(section)))
	le.PutUint32(header[20:], headerSize)
	le.PutUint32(header[36:], 0x60000020)
	image = append(image, header...)
	image = append(image, make([]byte, headerSize-len(image))...)
	return append(image, section...)
}
