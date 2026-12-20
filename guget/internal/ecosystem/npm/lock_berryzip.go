package npm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"io"
	"path"
	"strings"
)

// berryZip is the archive yarn 2+ keeps a package in, in its cache, made
// from the package's tarball: every file under node_modules/<name>/, in
// the tarball's order, after the directories that hold it; stored, not
// compressed (compressionLevel 0, yarn 4's default, the "c0" of cacheKey
// 10c0); every entry dated 1984-06-22 21:50 and made by Unix, files 0644
// or 0755, directories 0755. The lockfile's checksum is the archive's
// SHA-512. A tarball with links, or one that needs zip64, is refused.
func berryZip(tgz []byte, name string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	type entry struct {
		name string
		dir  bool
		exec bool
		data []byte
	}
	var entries []*entry
	index := map[string]*entry{}
	mkdirp := func(dir string) error {
		parts := strings.Split(strings.TrimSuffix(dir, "/"), "/")
		for i := range parts {
			d := strings.Join(parts[:i+1], "/") + "/"
			if e, ok := index[d]; ok {
				if !e.dir {
					return refuse("%s's tarball has a file where a directory goes", name)
				}
				continue
			}
			if _, ok := index[strings.TrimSuffix(d, "/")]; ok {
				return refuse("%s's tarball has a file where a directory goes", name)
			}
			e := &entry{name: d, dir: true}
			index[d] = e
			entries = append(entries, e)
		}
		return nil
	}
	prefix := "node_modules/" + name + "/"
	if err := mkdirp(prefix); err != nil {
		return nil, err
	}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		p := h.Name
		if strings.HasPrefix(p, "/") || strings.Contains(p, "\\") {
			return nil, refuse("%s's tarball has a path yarn would change", name)
		}
		p = path.Clean(p)
		if p == ".." || strings.HasPrefix(p, "../") {
			return nil, refuse("%s's tarball has a path outside the package", name)
		}
		for i := 0; i < len(p); i++ {
			if p[i] >= 0x80 {
				return nil, refuse("%s's tarball has a file name that is not ASCII", name)
			}
		}
		_, rest, ok := strings.Cut(p, "/")
		if !ok || rest == "" {
			continue
		}
		full := prefix + rest
		switch h.Typeflag {
		case tar.TypeDir:
			if err := mkdirp(full); err != nil {
				return nil, err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := mkdirp(path.Dir(full)); err != nil {
				return nil, err
			}
			data, err := io.ReadAll(tr)
			if err != nil {
				return nil, err
			}
			if _, isDir := index[full+"/"]; isDir {
				return nil, refuse("%s's tarball has a file where a directory goes", name)
			}
			exec := h.Mode&0o111 != 0
			if e, ok := index[full]; ok {
				e.data, e.exec = data, exec
				continue
			}
			e := &entry{name: full, exec: exec, data: data}
			index[full] = e
			entries = append(entries, e)
		default:
			return nil, refuse("%s's tarball has links or special files", name)
		}
	}
	if len(entries) >= 0xffff {
		return nil, refuse("%s has too many files for a plain zip", name)
	}
	var out, dir bytes.Buffer
	le := binary.LittleEndian
	// 1984-06-22 21:50:00 in MS-DOS form.
	const dosTime, dosDate = 0xae40, 0x08d6
	for _, e := range entries {
		if len(e.data) >= 0xffffffff || out.Len() >= 0xffffffff-len(e.data)-30-len(e.name) {
			return nil, refuse("%s is too big for a plain zip", name)
		}
		offset := uint32(out.Len())
		crc := crc32.ChecksumIEEE(e.data)
		need, mode := uint16(10), uint32(0o100644)
		if e.dir {
			need, mode = 20, 0o40755
		} else if e.exec {
			mode = 0o100755
		}
		var local [30]byte
		le.PutUint32(local[0:], 0x04034b50)
		le.PutUint16(local[4:], need)
		le.PutUint16(local[10:], dosTime)
		le.PutUint16(local[12:], dosDate)
		le.PutUint32(local[14:], crc)
		le.PutUint32(local[18:], uint32(len(e.data)))
		le.PutUint32(local[22:], uint32(len(e.data)))
		le.PutUint16(local[26:], uint16(len(e.name)))
		out.Write(local[:])
		out.WriteString(e.name)
		out.Write(e.data)
		var central [46]byte
		le.PutUint32(central[0:], 0x02014b50)
		le.PutUint16(central[4:], 3<<8|63)
		le.PutUint16(central[6:], need)
		le.PutUint16(central[12:], dosTime)
		le.PutUint16(central[14:], dosDate)
		le.PutUint32(central[16:], crc)
		le.PutUint32(central[20:], uint32(len(e.data)))
		le.PutUint32(central[24:], uint32(len(e.data)))
		le.PutUint16(central[28:], uint16(len(e.name)))
		le.PutUint32(central[38:], mode<<16)
		le.PutUint32(central[42:], offset)
		dir.Write(central[:])
		dir.WriteString(e.name)
	}
	if out.Len()+dir.Len() >= 0xffffffff {
		return nil, refuse("%s is too big for a plain zip", name)
	}
	start := uint32(out.Len())
	out.Write(dir.Bytes())
	var end [22]byte
	le.PutUint32(end[0:], 0x06054b50)
	le.PutUint16(end[8:], uint16(len(entries)))
	le.PutUint16(end[10:], uint16(len(entries)))
	le.PutUint32(end[12:], uint32(dir.Len()))
	le.PutUint32(end[16:], start)
	out.Write(end[:])
	return out.Bytes(), nil
}

// berryChecksum is the lockfile checksum of a package's tarball, under
// cacheKey.
func berryChecksum(tgz []byte, name, cacheKey string) (string, error) {
	zip, err := berryZip(tgz, name)
	if err != nil {
		return "", err
	}
	sum := sha512.Sum512(zip)
	return cacheKey + "/" + hex.EncodeToString(sum[:]), nil
}
