//go:build profile

package timing

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func readLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		out = append(out, m)
	}
	return out
}

func startRecording(t *testing.T) (dir string, stop func()) {
	t.Helper()
	dir = t.TempDir()
	t.Setenv("GUGET_PROFILE_DIR", dir)
	t.Setenv("GUGET_TIMING_NET", "")
	return dir, Setup()
}

func byName(lines []map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, l := range lines {
		if l["type"] == "span" {
			out[l["name"].(string)] = l
		}
	}
	return out
}

func TestSpansNestThroughContext(t *testing.T) {
	dir, stop := startRecording(t)
	ctx, cmd := Start(context.Background(), Command, "list", "")
	_, phase := Start(ctx, Phase, "walk", "/w")
	phase.Int("files", 3)
	time.Sleep(time.Millisecond)
	phase.End()
	phase.End()
	flat := Begin(Disk, "write", "a.json")
	flat.End()
	Mark(UI, "first-frame", "")
	open := Begin(Process, "npm", "")
	_ = open
	cmd.End()
	stop()

	lines := readLines(t, filepath.Join(dir, "spans.jsonl"))
	if lines[0]["type"] != "meta" {
		t.Fatalf("first line %v, want meta", lines[0])
	}
	spans := byName(lines)
	if spans["walk"]["parent"] != spans["list"]["id"] {
		t.Errorf("walk's parent = %v, want list's id %v", spans["walk"]["parent"], spans["list"]["id"])
	}
	if _, ok := spans["write"]["parent"]; ok {
		t.Errorf("a span without a context has a parent: %v", spans["write"])
	}
	if spans["walk"]["detail"] != "/w" || spans["walk"]["attrs"].(map[string]any)["files"] != 3.0 {
		t.Errorf("walk = %v", spans["walk"])
	}
	if spans["walk"]["dur_us"].(float64) < 1000 {
		t.Errorf("walk took %v µs, want at least 1000", spans["walk"]["dur_us"])
	}
	if spans["npm"]["open"] != true {
		t.Errorf("a span never ended is not open: %v", spans["npm"])
	}
	if spans["first-frame"]["attrs"].(map[string]any)["mark"] != 1.0 {
		t.Errorf("mark = %v", spans["first-frame"])
	}
}

func TestNothingRecordsWithoutDir(t *testing.T) {
	t.Setenv("GUGET_PROFILE_DIR", "")
	t.Setenv("GUGET_TIMING_NET", "")
	stop := Setup()
	defer stop()
	if _, sp := Start(context.Background(), Phase, "x", ""); sp.s != nil {
		t.Fatal("a span recorded without GUGET_PROFILE_DIR")
	}
	c := &http.Client{}
	if Doer(c).(doer).next != HTTPDoer(c) {
		t.Fatal("Doer lost its client")
	}
}

const secret = "s3cr3t-token-value"

func registry(t *testing.T) (*httptest.Server, *int) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/moved" {
			w.Header().Set("Link", "<"+r.Host+"/left-pad?sig="+secret+">; rel=alternate")
			http.Redirect(w, r, "/left-pad?sig="+secret, http.StatusFound)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Set-Cookie", "session="+secret)
		time.Sleep(20 * time.Millisecond)
		io.WriteString(w, `{"name":"left-pad","versions":["1.0.0","1.3.0"]}`)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func get(t *testing.T, d HTTPDoer, url string, header http.Header) (int, string, error) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := d.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), nil
}

func resetNet() {
	netState.mode.Store(netLive)
	netState.hits.Store(0)
	netState.misses.Store(0)
	netState.stored.Store(0)
	netState.refused.Store(0)
	netState.blocked.Store(0)
}

func TestRecordThenReplay(t *testing.T) {
	defer resetNet()
	srv, hits := registry(t)
	store := t.TempDir()
	url := srv.URL + "/left-pad"

	t.Setenv("GUGET_PROFILE_DIR", "")
	t.Setenv("GUGET_TIMING_NET", "record:"+store)
	stop := Setup()
	d := Doer(srv.Client())
	status, body, err := get(t, d, url, nil)
	if err != nil || status != 200 || !strings.Contains(body, "left-pad") {
		t.Fatalf("recording: %d %q %v", status, body, err)
	}
	if status, _, _ := get(t, d, srv.URL+"/missing", nil); status != 404 {
		t.Fatalf("missing: %d", status)
	}
	stop()
	resetNet()
	if *hits != 2 {
		t.Fatalf("server saw %d requests, want 2", *hits)
	}
	entries, _ := os.ReadDir(store)
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(store, e.Name()))
		if strings.Contains(string(data), secret) {
			t.Errorf("%s keeps the credential:\n%s", e.Name(), data)
		}
	}

	dir := t.TempDir()
	t.Setenv("GUGET_PROFILE_DIR", dir)
	t.Setenv("GUGET_TIMING_NET", "replay:"+store)
	t.Setenv("GUGET_TIMING_LATENCY", "recorded")
	stop = Setup()
	started := time.Now()
	status, body, err = get(t, d, url, nil)
	if err != nil || status != 200 || !strings.Contains(body, "left-pad") {
		t.Fatalf("replay: %d %q %v", status, body, err)
	}
	if took := time.Since(started); took < 15*time.Millisecond {
		t.Errorf("replay with recorded latency took %v, want about 20ms", took)
	}
	if status, _, _ := get(t, d, url, http.Header{"If-None-Match": {`"v1"`}}); status != http.StatusNotModified {
		t.Errorf("conditional replay = %d, want 304", status)
	}
	if status, _, _ := get(t, d, srv.URL+"/missing", nil); status != 404 {
		t.Errorf("replayed 404 = %d", status)
	}
	if _, _, err := get(t, d, srv.URL+"/never", nil); err == nil {
		t.Error("a request with no recording succeeded")
	}
	// A client that goes around the wrappers is stopped.
	if _, _, err := get(t, http.DefaultClient, srv.URL+"/left-pad", nil); err == nil {
		t.Error("an unwrapped request reached the network")
	}
	stop()
	if *hits != 2 {
		t.Errorf("replay reached the server: %d requests", *hits)
	}
	lines := readLines(t, filepath.Join(dir, "spans.jsonl"))
	stats := lines[0]["stats"].(map[string]any)
	if stats["net.replay.miss"] != 1.0 || stats["net.replay.hit"] != 3.0 || stats["net.replay.blocked"] != 1.0 {
		t.Errorf("stats = %v", stats)
	}
	var httpSpans int
	for _, l := range lines[1:] {
		if l["kind"] == "http" {
			httpSpans++
			if strings.Contains(l["detail"].(string), "?") {
				t.Errorf("an http span keeps the query: %v", l)
			}
		}
	}
	if httpSpans != 4 {
		t.Errorf("%d http spans, want 4", httpSpans)
	}
}

// A request with a credential is sent, not saved, and counted; a saved
// redirect keeps its Location redacted.
func TestRecordRefusesCredentials(t *testing.T) {
	defer resetNet()
	srv, hits := registry(t)
	store := t.TempDir()
	dir := t.TempDir()
	t.Setenv("GUGET_PROFILE_DIR", dir)
	t.Setenv("GUGET_TIMING_NET", "record:"+store)
	stop := Setup()
	d := Doer(srv.Client())
	withUser := strings.Replace(srv.URL, "http://", "http://user:"+secret+"@", 1) + "/left-pad"
	for _, c := range []struct {
		url    string
		header http.Header
	}{
		{srv.URL + "/left-pad", http.Header{"Authorization": {"Bearer " + secret}}},
		{srv.URL + "/left-pad", http.Header{"Private-Token": {secret}}},
		{srv.URL + "/left-pad", http.Header{"Cookie": {"s=" + secret}}},
		{withUser, nil},
		{srv.URL + "/left-pad?token=" + secret, nil},
	} {
		if status, _, err := get(t, d, c.url, c.header); err != nil || status != 200 {
			t.Fatalf("%v: %d %v", c.header, status, err)
		}
	}
	// The redirect is saved; the hop to the signed URL is not.
	follow := &http.Client{Transport: Transport(srv.Client().Transport)}
	if status, _, err := get(t, follow, srv.URL+"/moved", nil); err != nil || status != 200 {
		t.Fatalf("redirect: %d %v", status, err)
	}
	stop()
	if *hits != 7 {
		t.Fatalf("server saw %d requests, want 7", *hits)
	}
	entries, _ := os.ReadDir(store)
	var metas []string
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(store, e.Name()))
		if strings.Contains(string(data), secret) {
			t.Errorf("%s keeps the credential:\n%s", e.Name(), data)
		}
		if strings.HasSuffix(e.Name(), ".json") {
			metas = append(metas, string(data))
		}
	}
	if len(metas) != 1 || !strings.Contains(metas[0], `"/left-pad?sig=***"`) {
		t.Fatalf("saved %v, want the redirect alone, its Location redacted", metas)
	}
	stats := readLines(t, filepath.Join(dir, "spans.jsonl"))[0]["stats"].(map[string]any)
	if stats["net.record.refused"] != 6.0 || stats["net.record.stored"] != 1.0 {
		t.Errorf("stats = %v", stats)
	}
}

func TestReplayWithoutLatency(t *testing.T) {
	defer resetNet()
	srv, _ := registry(t)
	store := t.TempDir()
	t.Setenv("GUGET_PROFILE_DIR", "")
	t.Setenv("GUGET_TIMING_NET", "record:"+store)
	stop := Setup()
	d := Doer(srv.Client())
	get(t, d, srv.URL+"/left-pad", nil)
	stop()
	resetNet()
	t.Setenv("GUGET_TIMING_NET", "replay:"+store)
	t.Setenv("GUGET_TIMING_LATENCY", "none")
	stop = Setup()
	defer stop()
	// The bubble's clock moves only while something sleeps.
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		if status, _, err := get(t, d, srv.URL+"/left-pad", nil); err != nil || status != 200 {
			t.Fatalf("replay: %d %v", status, err)
		}
		if took := time.Since(started); took != 0 {
			t.Errorf("replay without latency took %v", took)
		}
	})
}

func TestHTTPSpanRecordsMemoAndBytes(t *testing.T) {
	srv, _ := registry(t)
	dir, stop := startRecording(t)
	ctx, cmd := Start(context.Background(), Command, "outdated", "")
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/left-pad?x=1", nil)
	resp, err := Transport(srv.Client().Transport).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if n := InFlight(); n != 0 {
		t.Errorf("%d requests in flight after the body was read", n)
	}
	MemoHit(ctx, http.MethodGet, srv.URL+"/left-pad?x=1", Now())
	cmd.End()
	stop()
	var network, memo map[string]any
	for _, l := range readLines(t, filepath.Join(dir, "spans.jsonl")) {
		if l["kind"] != "http" {
			continue
		}
		if l["attrs"].(map[string]any)["memo"] != nil {
			memo = l
		} else {
			network = l
		}
	}
	if network == nil || memo == nil {
		t.Fatalf("network %v, memo %v", network, memo)
	}
	a := network["attrs"].(map[string]any)
	if a["status"] != 200.0 || a["bytes"].(float64) < 10 || a["ttfb_us"] == nil {
		t.Errorf("network span attrs = %v", a)
	}
	if network["parent"] == nil || memo["parent"] != network["parent"] {
		t.Errorf("http spans are not under the command: %v %v", network, memo)
	}
}
