package feed

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/logging"
)

// ErrNoFlatContainer is a source whose service index names no
// PackageBaseAddress, which restore reads versions and packages from.
var ErrNoFlatContainer = errors.New("the source has no PackageBaseAddress")

// FlatVersionsContext lists every version the source's flat container has
// of packageID, listed or not, as restore sees them. A source without the
// package answers none.
func (s *NugetService) FlatVersionsContext(ctx context.Context, packageID string) ([]string, error) {
	ready, err := s.Resolve(ctx)
	if err != nil {
		return nil, err
	}
	if ready.flatBase == "" {
		return nil, ErrNoFlatContainer
	}
	var index struct {
		Versions []string `json:"versions"`
	}
	u := fmt.Sprintf("%s/%s/index.json", strings.TrimSuffix(ready.flatBase, "/"), strings.ToLower(packageID))
	err = ready.getJSONContext(ctx, u, &index)
	if IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return index.Versions, nil
}

// NuspecContext reads version's .nuspec of packageID from the flat
// container; ok is false when the source does not have it.
func (s *NugetService) NuspecContext(ctx context.Context, packageID, version string) (body string, ok bool, err error) {
	ready, err := s.Resolve(ctx)
	if err != nil {
		return "", false, err
	}
	if ready.flatBase == "" {
		return "", false, ErrNoFlatContainer
	}
	body, err = ready.fetchNuspecErrContext(ctx, strings.TrimSuffix(ready.flatBase, "/"), packageID, strings.ToLower(version))
	return body, err == nil && body != "", err
}

// maxPackageSize bounds a .nupkg read into memory.
const maxPackageSize = 1 << 30

// PackageContext downloads version's .nupkg of packageID from the flat
// container and returns the contentHash restore records for it
// (ContentHash) and the paths of its files.
func (s *NugetService) PackageContext(ctx context.Context, packageID, version string) (string, []string, error) {
	data, err := s.PackageFileContext(ctx, packageID, version)
	if err != nil {
		return "", nil, err
	}
	hash, err := ContentHash(data)
	if err != nil {
		return "", nil, err
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", nil, errBadArchive
	}
	files := make([]string, 0, len(reader.File))
	for _, f := range reader.File {
		files = append(files, f.Name)
	}
	return hash, files, nil
}

// PackageFileContext downloads version's .nupkg of packageID from the flat
// container.
func (s *NugetService) PackageFileContext(ctx context.Context, packageID, version string) ([]byte, error) {
	ready, err := s.Resolve(ctx)
	if err != nil {
		return nil, err
	}
	if ready.flatBase == "" {
		return nil, ErrNoFlatContainer
	}
	id, v := strings.ToLower(packageID), strings.ToLower(version)
	u := fmt.Sprintf("%s/%s/%s/%s.%s.nupkg", strings.TrimSuffix(ready.flatBase, "/"), id, v, id, v)
	logging.Trace("[%s] GET %s", ready.sourceName, u)
	release, err := ready.slot(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := ready.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &httpStatusError{Code: resp.StatusCode, URL: u, Credentials: ready.sentCredentials(resp.StatusCode)}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPackageSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxPackageSize {
		return nil, fmt.Errorf("%s %s from %s is larger than %d bytes", packageID, version, ready.sourceName, maxPackageSize)
	}
	return data, nil
}

// IsNotFound reports whether err is a source's answer that it does not have
// what was asked for.
func IsNotFound(err error) bool {
	var status *httpStatusError
	return errors.As(err, &status) && status.Code == http.StatusNotFound
}

// signaturePath is the package signature's entry in a signed .nupkg.
const signaturePath = ".signature.p7s"

// ContentHash is the base64 SHA-512 restore records for a .nupkg: of the
// whole file, or for a signed package of the file as it would be without
// its signature entry, so a repository signature does not change it.
func ContentHash(data []byte) (string, error) {
	h := sha512.New()
	signed, err := hashUnsigned(h, data)
	if err != nil {
		return "", err
	}
	if !signed {
		h.Reset()
		h.Write(data)
	}
	return base64.StdEncoding.EncodeToString(h.Sum(nil)), nil
}

// zipRecord is a central directory header of a .nupkg.
type zipRecord struct {
	position, offset, size, total, change int64
	signature                             bool
}

var errBadArchive = errors.New("the package is not a valid zip archive")

// hashUnsigned writes data to h as it would be without its signature entry,
// and reports whether it has one; without one it writes nothing.
func hashUnsigned(h io.Writer, data []byte) (bool, error) {
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return false, errBadArchive
	}
	if !slices.ContainsFunc(reader.File, func(f *zip.File) bool { return f.Name == signaturePath }) {
		return false, nil
	}
	le := binary.LittleEndian
	eocd := bytes.LastIndex(data, []byte{0x50, 0x4b, 0x05, 0x06})
	if eocd < 0 || eocd+22 > len(data) {
		return false, errBadArchive
	}
	var records []*zipRecord
	start := int64(len(data))
	at := int64(le.Uint32(data[eocd+16:]))
	sig := -1
	for at+46 <= int64(len(data)) && le.Uint32(data[at:]) == 0x02014b50 {
		name := int64(le.Uint16(data[at+28:]))
		size := 46 + name + int64(le.Uint16(data[at+30:])) + int64(le.Uint16(data[at+32:]))
		if at+size > int64(len(data)) {
			return false, errBadArchive
		}
		r := &zipRecord{position: at, offset: int64(le.Uint32(data[at+42:])), size: size}
		r.signature = string(data[at+46:at+46+name]) == signaturePath
		if r.signature {
			if sig >= 0 {
				return false, errBadArchive
			}
			sig = len(records)
		}
		start = min(start, r.offset)
		records = append(records, r)
		at += size
	}
	if len(records) == 0 || sig < 0 {
		return false, errBadArchive
	}
	last := records[len(records)-1]
	end := last.position + last.size
	byOffset := slices.Clone(records)
	slices.SortFunc(byOffset, func(a, b *zipRecord) int { return cmp.Compare(a.offset, b.offset) })
	headers := records[0].position
	for _, r := range records {
		headers = min(headers, r.position)
	}
	for i, r := range byOffset {
		next := headers
		if i+1 < len(byOffset) {
			next = byOffset[i+1].offset
		}
		r.total = next - r.offset
		if r.offset < 0 || r.total < 0 || next > int64(len(data)) {
			return false, errBadArchive
		}
	}
	signature := records[sig]
	h.Write(data[:start])
	var previous int64
	var kept []*zipRecord
	for _, r := range byOffset {
		if r.signature {
			continue
		}
		r.change = previous - r.offset
		previous = r.offset + r.total + r.change
		h.Write(data[r.offset : r.offset+r.total])
		kept = append(kept, r)
	}
	slices.SortFunc(kept, func(a, b *zipRecord) int { return cmp.Compare(a.position, b.position) })
	var word [4]byte
	for _, r := range kept {
		h.Write(data[r.position : r.position+42])
		le.PutUint32(word[:], uint32(int64(le.Uint32(data[r.position+42:]))+r.change))
		h.Write(word[:])
		h.Write(data[r.position+46 : r.position+r.size])
	}
	if end+22 > int64(len(data)) || le.Uint32(data[end:]) != 0x06054b50 {
		return false, errBadArchive
	}
	h.Write(data[end : end+8])
	le.PutUint16(word[:2], le.Uint16(data[end+8:])-1)
	h.Write(word[:2])
	le.PutUint16(word[:2], le.Uint16(data[end+10:])-1)
	h.Write(word[:2])
	le.PutUint32(word[:], le.Uint32(data[end+12:])-uint32(signature.size))
	h.Write(word[:])
	le.PutUint32(word[:], le.Uint32(data[end+16:])-uint32(signature.total))
	h.Write(word[:])
	h.Write(data[end+20:])
	return true, nil
}
