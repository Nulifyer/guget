// Package selfupdate discovers Guget releases and installs verified
// binaries. A stable build follows stable releases unless asked for
// pre-releases; a pre-release build follows pre-releases until it reaches a
// stable release.
package selfupdate

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nulifyer/guget/internal/timing"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const maxArchive = 64 << 20

var ErrDevelopment = errors.New("self-update requires a release build; install a release using the instructions at https://github.com/nulifyer/guget#installation")
var releasePattern = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z]+(?:[.-][0-9A-Za-z]+)*)?(\+[0-9A-Za-z]+(?:[.-][0-9A-Za-z]+)*)?$`)

// Release is a validated release: a stable one, or with LatestPrerelease
// possibly a pre-release. Download locations stay private to this module.
type Release struct {
	Version   string
	Available bool
	// Prerelease is a release GitHub marks as a pre-release, or whose
	// version has a pre-release part (2.0.0-rc.1).
	Prerelease bool
	tag        string
	assets     map[string]bool
}

type Updater struct {
	current      string
	client       *http.Client
	releaseURL   string // the latest stable release
	releasesURL  string // the newest releases, pre-releases included
	downloadBase string
	skillBase    string // the repository's raw files, by tag
	goos, goarch string
}

// errNotFound is a download that does not exist (HTTP 404).
var errNotFound = errors.New("not found")

// New accepts an optional HTTP client so callers can control network transport.
func New(current string, client *http.Client) *Updater {
	if client == nil {
		client = &http.Client{Transport: timing.Transport(nil), Timeout: 30 * time.Second}
	}
	return &Updater{current: current, client: client,
		releaseURL:   "https://api.github.com/repos/nulifyer/guget/releases/latest",
		releasesURL:  "https://api.github.com/repos/nulifyer/guget/releases?per_page=30",
		downloadBase: "https://github.com/nulifyer/guget/releases/download/",
		skillBase:    "https://raw.githubusercontent.com/nulifyer/guget/",
		goos:         runtime.GOOS, goarch: runtime.GOARCH}
}

func parseVersion(raw string) ([3]uint64, bool, bool) {
	var result [3]uint64
	match := releasePattern.FindStringSubmatch(raw)
	if match == nil {
		return result, false, false
	}
	for i := range result {
		n, err := strconv.ParseUint(match[i+1], 10, 64)
		if err != nil {
			return result, false, false
		}
		result[i] = n
	}
	return result, match[4] != "", true
}

// newer reports whether the stable version candidate is newer than current.
func newer(candidate, current string) bool {
	_, pre, ok := parseVersion(candidate)
	return ok && !pre && newerAny(candidate, current)
}

// newerAny reports whether candidate, stable or a pre-release, is newer
// than current, by semantic version precedence.
func newerAny(candidate, current string) bool {
	c, ok := compareVersions(candidate, current)
	return ok && c > 0
}

// compareVersions orders two versions by semantic version precedence:
// 1.3.0-rc.2 < 1.3.0-rc.10 < 1.3.0 < 1.3.1. Build metadata is ignored.
func compareVersions(a, b string) (int, bool) {
	na, _, okA := parseVersion(a)
	nb, _, okB := parseVersion(b)
	if !okA || !okB {
		return 0, false
	}
	for i := range na {
		if na[i] != nb[i] {
			if na[i] > nb[i] {
				return 1, true
			}
			return -1, true
		}
	}
	pa, pb := prereleasePart(a), prereleasePart(b)
	switch {
	case pa == pb:
		return 0, true
	case pa == "":
		return 1, true
	case pb == "":
		return -1, true
	}
	ia, ib := strings.Split(pa, "."), strings.Split(pb, ".")
	for i := 0; i < len(ia) && i < len(ib); i++ {
		if c := compareIdentifier(ia[i], ib[i]); c != 0 {
			return c, true
		}
	}
	switch {
	case len(ia) > len(ib):
		return 1, true
	case len(ia) < len(ib):
		return -1, true
	}
	return 0, true
}

func prereleasePart(version string) string {
	match := releasePattern.FindStringSubmatch(version)
	if match == nil {
		return ""
	}
	return strings.TrimPrefix(match[4], "-")
}

// compareIdentifier orders one dot-separated pre-release identifier:
// numeric ones by value and below alphanumeric ones, which order by text.
func compareIdentifier(a, b string) int {
	na, errA := strconv.ParseUint(a, 10, 64)
	nb, errB := strconv.ParseUint(b, 10, 64)
	switch {
	case errA == nil && errB == nil:
		return cmpUint(na, nb)
	case errA == nil:
		return -1
	case errB == nil:
		return 1
	}
	return strings.Compare(a, b)
}

func cmpUint(a, b uint64) int {
	switch {
	case a > b:
		return 1
	case a < b:
		return -1
	}
	return 0
}

func (u *Updater) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "guget-self-update")
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, u.unreachable(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%s answered HTTP %d: %w", githubHost, resp.StatusCode, errNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered HTTP %d", githubHost, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, u.unreachable(err)
	}
	if int64(len(data)) > limit {
		return nil, errors.New("download exceeds size limit")
	}
	return data, nil
}

// githubHost is where releases come from, as messages name it.
const githubHost = "github.com"

// unreachable words a failed request plainly: "no answer from github.com
// within 30s" for a timeout, else "cannot reach github.com: REASON" with the
// reason alone, not the URL.
func (u *Updater) unreachable(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() || errors.Is(err, context.DeadlineExceeded) {
		if u.client.Timeout > 0 {
			return plainError{fmt.Sprintf("no answer from %s within %s", githubHost, u.client.Timeout), err}
		}
		return plainError{"no answer from " + githubHost + " in time", err}
	}
	reason := err
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		reason = urlErr.Err
	}
	return plainError{"cannot reach " + githubHost + ": " + reason.Error(), err}
}

// plainError is err told in plain words; errors.Is still finds err.
type plainError struct {
	text string
	err  error
}

func (e plainError) Error() string { return e.text }
func (e plainError) Unwrap() error { return e.err }

// Latest always checks GitHub, independently of the TUI notification cache.
func (u *Updater) Latest(ctx context.Context) (Release, error) {
	if _, _, ok := parseVersion(u.current); !ok {
		return Release{}, ErrDevelopment
	}
	data, err := u.get(ctx, u.releaseURL, 1<<20)
	if err != nil {
		return Release{}, err
	}
	var doc releaseDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return Release{}, fmt.Errorf("cannot read the latest release from %s: %w", githubHost, err)
	}
	_, pre, ok := parseVersion(doc.Tag)
	if !ok || pre || doc.Draft || doc.Prerelease {
		return Release{}, errors.New("latest release is not a valid stable version")
	}
	return u.release(doc), nil
}

// releaseDoc is the part of a GitHub release guget reads.
type releaseDoc struct {
	Tag        string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name string `json:"name"`
	} `json:"assets"`
}

func (u *Updater) release(doc releaseDoc) Release {
	_, pre, _ := parseVersion(doc.Tag)
	r := Release{Version: strings.TrimPrefix(doc.Tag, "v"), Prerelease: pre || doc.Prerelease, tag: doc.Tag, assets: map[string]bool{}}
	r.Available = newerAny(doc.Tag, u.current)
	for _, a := range doc.Assets {
		r.assets[a.Name] = true
	}
	return r
}

// Newest is the release this build moves to: the highest version,
// pre-releases included, when prerelease is set or this build is itself a
// pre-release (it stays on that track until it reaches a stable release),
// and otherwise the latest stable release.
func (u *Updater) Newest(ctx context.Context, prerelease bool) (Release, error) {
	if prerelease || u.OnPrereleaseTrack() {
		return u.LatestPrerelease(ctx)
	}
	return u.Latest(ctx)
}

// OnPrereleaseTrack reports whether this build is a pre-release, which
// follows pre-releases without being asked.
func (u *Updater) OnPrereleaseTrack() bool {
	_, pre, ok := parseVersion(u.current)
	return ok && pre
}

// LatestPrerelease is the highest version among the newest releases,
// pre-releases included. Like Latest, it always checks GitHub.
func (u *Updater) LatestPrerelease(ctx context.Context) (Release, error) {
	if _, _, ok := parseVersion(u.current); !ok {
		return Release{}, ErrDevelopment
	}
	data, err := u.get(ctx, u.releasesURL, 4<<20)
	if err != nil {
		return Release{}, err
	}
	var docs []releaseDoc
	if err := json.Unmarshal(data, &docs); err != nil {
		return Release{}, fmt.Errorf("cannot read the releases from %s: %w", githubHost, err)
	}
	best := -1
	for i, doc := range docs {
		if _, _, ok := parseVersion(doc.Tag); !ok || doc.Draft {
			continue
		}
		if best < 0 {
			best = i
		} else if c, _ := compareVersions(doc.Tag, docs[best].Tag); c > 0 {
			best = i
		}
	}
	if best < 0 {
		return Release{}, errors.New("no release has a valid version")
	}
	return u.release(docs[best]), nil
}

// Install updates the executable actually being run, resolving any symlink first.
// A staged file is flushed before replacement. Failed replacement leaves the old binary usable.
func (u *Updater) Install(ctx context.Context, release Release, executable string) error {
	if !release.Available || !newerAny(release.Version, u.current) {
		return errors.New("release is not newer than the installed version")
	}
	if (u.goos != "linux" && u.goos != "darwin" && u.goos != "windows") || (u.goarch != "amd64" && u.goarch != "arm64") {
		return fmt.Errorf("unsupported platform %s/%s", u.goos, u.goarch)
	}
	ext := ".tar.gz"
	binary := "guget"
	if u.goos == "windows" {
		ext = ".zip"
		binary += ".exe"
	}
	name := fmt.Sprintf("guget_%s_%s_%s%s", release.Version, u.goos, u.goarch, ext)
	if !release.assets[name] || !release.assets["checksums.txt"] {
		return fmt.Errorf("release is missing %s or checksums.txt", name)
	}
	target, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return fmt.Errorf("locate installed executable: %w", err)
	}
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("installed executable is not a regular file")
	}
	lock := target + ".update-lock"
	if err := os.Mkdir(lock, 0o700); err != nil {
		return fmt.Errorf("cannot lock %s for update; check directory permissions or an existing update lock: %w", target, err)
	}
	defer os.Remove(lock)
	base := u.downloadBase + release.tag + "/"
	checksums, err := u.get(ctx, base+"checksums.txt", 1<<20)
	if err != nil {
		return fmt.Errorf("download checksums: %w", err)
	}
	expected, err := checksumFor(checksums, name)
	if err != nil {
		return err
	}
	archive, err := u.get(ctx, base+name, maxArchive)
	if err != nil {
		return fmt.Errorf("download archive: %w", err)
	}
	actual := sha256.Sum256(archive)
	if !bytes.Equal(actual[:], expected) {
		return errors.New("archive checksum mismatch; installed binary was not changed")
	}
	data, err := extractBinary(archive, binary, ext == ".zip")
	if err != nil {
		return fmt.Errorf("extract binary: %w", err)
	}
	stage, err := os.CreateTemp(filepath.Dir(target), ".guget-update-*")
	if err != nil {
		return fmt.Errorf("stage update; check installation directory permissions: %w", err)
	}
	defer os.Remove(stage.Name())
	if _, err = stage.Write(data); err == nil {
		err = stage.Chmod(info.Mode().Perm())
	}
	if err == nil {
		err = stage.Sync()
	}
	closeErr := stage.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := replaceExecutable(stage.Name(), target); err != nil {
		return fmt.Errorf("replace executable: %w", err)
	}
	return nil
}

func checksumFor(data []byte, name string) ([]byte, error) {
	var found []byte
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[1] != name {
			continue
		}
		sum, err := hex.DecodeString(fields[0])
		if err != nil || len(sum) != sha256.Size || found != nil {
			return nil, errors.New("invalid or duplicate archive checksum")
		}
		found = sum
	}
	if found == nil {
		return nil, fmt.Errorf("checksum not found for %s", name)
	}
	return found, nil
}

func extractBinary(data []byte, name string, zipped bool) ([]byte, error) {
	var result []byte
	read := func(r io.Reader) error {
		if result != nil {
			return errors.New("archive contains duplicate binaries")
		}
		b, err := io.ReadAll(io.LimitReader(r, maxArchive+1))
		if err != nil {
			return err
		}
		if len(b) == 0 || len(b) > maxArchive {
			return errors.New("invalid binary size")
		}
		result = b
		return nil
	}
	if zipped {
		z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, err
		}
		for _, f := range z.File {
			if f.Name != name {
				continue
			}
			if !f.Mode().IsRegular() {
				return nil, errors.New("archive binary is not a regular file")
			}
			r, err := f.Open()
			if err != nil {
				return nil, err
			}
			err = read(r)
			closeErr := r.Close()
			if err != nil {
				return nil, err
			}
			if closeErr != nil {
				return nil, closeErr
			}
		}
	} else {
		g, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		defer g.Close()
		// Bound the entire expanded archive, including unrelated entries.
		tr := tar.NewReader(io.LimitReader(g, maxArchive+1))
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, err
			}
			if h.Name != name {
				continue
			}
			if h.Typeflag != tar.TypeReg {
				return nil, errors.New("archive binary is not a regular file")
			}
			if err := read(tr); err != nil {
				return nil, err
			}
		}
	}
	if result == nil {
		return nil, errors.New("archive does not contain the executable")
	}
	return result, nil
}
