package gitrepo

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	ceExtended     = 0x4000
	ceNameMask     = 0x0fff
	ceExtendedMask = 0x6000 // skip-worktree and intent-to-add
	modeTypeMask   = 0o170000
	modeDir        = 0o040000
)

// TrackedPaths lists the paths in the index, as "git ls-files --cached"
// does. A path with conflict stages appears once per stage. A sparse index,
// which lists whole directories, is left to git. Like git, it doesn't verify
// the trailing checksum, which would cost more than the parse.
func (r *Repo) TrackedPaths() ([]string, error) {
	path := filepath.Join(r.GitDir, "index")
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, uncertain("%s: %v", path, err)
	}
	idx, err := parseIndex(data, r.hashSize)
	if err != nil {
		return nil, uncertain("%s: %v", path, err)
	}
	if idx.base == nil {
		return idx.names, nil
	}
	sharedPath := filepath.Join(r.GitDir, "sharedindex."+hex.EncodeToString(idx.base))
	shared, err := os.ReadFile(sharedPath)
	if err != nil {
		return nil, uncertain("%s: %v", sharedPath, err)
	}
	if !bytes.Equal(shared[max(0, len(shared)-r.hashSize):], idx.base) {
		return nil, uncertain("%s doesn't match its name", sharedPath)
	}
	base, err := parseIndex(shared, r.hashSize)
	if err != nil {
		return nil, uncertain("%s: %v", sharedPath, err)
	}
	if base.base != nil {
		return nil, uncertain("%s is itself split", sharedPath)
	}
	return idx.merge(base)
}

type index struct {
	names []string
	// base is the shared index's hash when the "link" extension names one.
	base              []byte
	deleted, replaced []int
}

type indexError string

func (e indexError) Error() string { return string(e) }

// parseIndex reads entry names and the split-index link from an index file
// of version 2, 3, or 4.
func parseIndex(data []byte, hashSize int) (*index, error) {
	if len(data) < 12+hashSize || string(data[:4]) != "DIRC" {
		return nil, indexError("not an index file")
	}
	version := binary.BigEndian.Uint32(data[4:])
	if version < 2 || version > 4 {
		return nil, indexError("unknown index version")
	}
	count := binary.BigEndian.Uint32(data[8:])
	end := len(data) - hashSize
	fixed := 40 + hashSize + 2
	if uint64(count) > uint64(end-12)/uint64(fixed) {
		return nil, indexError("entry count past the end of the file")
	}
	idx := &index{names: make([]string, 0, count)}
	pos := 12
	var previous []byte
	for range count {
		if pos+fixed > end {
			return nil, indexError("truncated entry")
		}
		mode := binary.BigEndian.Uint32(data[pos+24:])
		if mode&modeTypeMask == modeDir {
			return nil, indexError("sparse directory entry")
		}
		flags := binary.BigEndian.Uint16(data[pos+40+hashSize:])
		nameStart := pos + fixed
		if flags&ceExtended != 0 {
			if version < 3 {
				return nil, indexError("extended flags in a version 2 index")
			}
			if nameStart+2 > end {
				return nil, indexError("truncated entry")
			}
			if extended := binary.BigEndian.Uint16(data[nameStart:]); extended&^ceExtendedMask != 0 {
				return nil, indexError("unknown extended flags")
			}
			nameStart += 2
		}
		length := int(flags & ceNameMask)
		var name []byte
		if version == 4 {
			strip, n := decodeVarint(data[nameStart:end])
			if n == 0 || strip > uint64(len(previous)) {
				return nil, indexError("bad prefix-compressed name")
			}
			suffixStart := nameStart + n
			keep := len(previous) - int(strip)
			suffix := 0
			if length == ceNameMask {
				nul := bytes.IndexByte(data[suffixStart:end], 0)
				if nul < 0 {
					return nil, indexError("unterminated name")
				}
				suffix = nul
			} else {
				suffix = length - keep
			}
			if suffix < 0 || suffixStart+suffix >= end || data[suffixStart+suffix] != 0 {
				return nil, indexError("bad prefix-compressed name")
			}
			name = append(append(make([]byte, 0, keep+suffix), previous[:keep]...), data[suffixStart:suffixStart+suffix]...)
			pos = suffixStart + suffix + 1
		} else {
			if length == ceNameMask {
				nul := bytes.IndexByte(data[nameStart:end], 0)
				if nul < 0 {
					return nil, indexError("unterminated name")
				}
				length = nul
			}
			if nameStart+length >= end || data[nameStart+length] != 0 {
				return nil, indexError("bad name")
			}
			name = data[nameStart : nameStart+length]
			// Entries pad with 1 to 8 NULs to a multiple of 8 bytes.
			pos += (nameStart - pos + length + 8) &^ 7
			if pos > end {
				return nil, indexError("truncated entry")
			}
		}
		previous = name
		idx.names = append(idx.names, string(name))
	}
	for pos+8 <= end {
		signature := string(data[pos : pos+4])
		size := int(binary.BigEndian.Uint32(data[pos+4:]))
		body := pos + 8
		if size < 0 || size > end-body {
			return nil, indexError("truncated extension")
		}
		switch {
		case signature == "link":
			if err := idx.readLink(data[body:body+size], hashSize); err != nil {
				return nil, err
			}
		case signature == "sdir":
			return nil, indexError("sparse index")
		case signature[0] < 'A' || signature[0] > 'Z':
			return nil, indexError("required extension " + signature)
		}
		pos = body + size
	}
	return idx, nil
}

// decodeVarint reads git's offset varint, returning the bytes used, or 0
// when it is malformed.
func decodeVarint(buf []byte) (uint64, int) {
	if len(buf) == 0 {
		return 0, 0
	}
	c := buf[0]
	value := uint64(c & 127)
	n := 1
	for c&128 != 0 {
		value++
		if value == 0 || value>>57 != 0 || n >= len(buf) {
			return 0, 0
		}
		c = buf[n]
		n++
		value = value<<7 + uint64(c&127)
	}
	return value, n
}

// readLink reads the split-index link: the shared index's hash, then the
// EWAH bitmaps of shared entries deleted and replaced.
func (idx *index) readLink(data []byte, hashSize int) error {
	if len(data) < hashSize {
		return indexError("truncated link extension")
	}
	if hash := data[:hashSize]; bytes.Count(hash, []byte{0}) != hashSize {
		idx.base = bytes.Clone(hash)
	}
	data = data[hashSize:]
	if len(data) == 0 {
		return nil
	}
	deleted, n, err := readEWAH(data)
	if err != nil {
		return err
	}
	replaced, m, err := readEWAH(data[n:])
	if err != nil {
		return err
	}
	if n+m != len(data) {
		return indexError("bad link extension")
	}
	idx.deleted, idx.replaced = deleted, replaced
	return nil
}

// readEWAH decodes git's EWAH bitmap into the positions of its set bits.
func readEWAH(data []byte) ([]int, int, error) {
	if len(data) < 8 {
		return nil, 0, indexError("truncated bitmap")
	}
	bits := binary.BigEndian.Uint32(data)
	words := int(binary.BigEndian.Uint32(data[4:]))
	size := 8 + 8*words + 4
	if words < 0 || words > (len(data)-12)/8 {
		return nil, 0, indexError("truncated bitmap")
	}
	var set []int
	pos := uint64(0)
	for i := 0; i < words; {
		rlw := binary.BigEndian.Uint64(data[8+8*i:])
		i++
		run := (rlw >> 1) & (1<<32 - 1)
		literals := int(rlw >> 33)
		if run > (uint64(bits)+64)/64 {
			return nil, 0, indexError("bad bitmap")
		}
		if rlw&1 != 0 {
			for k := uint64(0); k < run*64; k++ {
				set = append(set, int(pos))
				pos++
			}
		} else {
			pos += run * 64
		}
		if literals > words-i {
			return nil, 0, indexError("bad bitmap")
		}
		for range literals {
			word := binary.BigEndian.Uint64(data[8+8*i:])
			i++
			for bit := range uint64(64) {
				if word&(1<<bit) != 0 {
					set = append(set, int(pos))
				}
				pos++
			}
		}
		if pos > uint64(bits)+64 {
			return nil, 0, indexError("bad bitmap")
		}
	}
	return set, size, nil
}

// merge applies a split index to its shared base: replaced entries keep
// their names, deleted ones go, and the split index's named entries join.
func (idx *index) merge(base *index) ([]string, error) {
	removed := make([]bool, len(base.names))
	for _, pos := range idx.deleted {
		if pos >= len(base.names) {
			return nil, uncertain("deleted entry past the shared index")
		}
		removed[pos] = true
	}
	for _, pos := range idx.replaced {
		if pos >= len(base.names) || removed[pos] {
			return nil, uncertain("bad replaced entry")
		}
	}
	replacements := len(idx.replaced)
	if replacements > len(idx.names) {
		return nil, uncertain("missing replacement entries")
	}
	for i, name := range idx.names {
		if (name == "") != (i < replacements) {
			return nil, uncertain("bad replacement entry")
		}
	}
	names := make([]string, 0, len(base.names)+len(idx.names)-replacements)
	for i, name := range base.names {
		if !removed[i] {
			names = append(names, name)
		}
	}
	return append(names, idx.names[replacements:]...), nil
}
