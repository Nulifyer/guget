package selfupdate

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type failingTransport struct{ err error }

func (t failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, t.err }

// A release check that cannot reach GitHub says so plainly: no URL, no Go
// error chain.
func TestLatestReportsUnreachableGitHubPlainly(t *testing.T) {
	u := New("v1.0.0", &http.Client{Transport: failingTransport{errors.New("Bad Gateway")}})
	_, err := u.Latest(context.Background())
	if err == nil || err.Error() != "cannot reach github.com: Bad Gateway" {
		t.Fatalf("err = %v", err)
	}

	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block }))
	defer srv.Close()
	defer close(block) // before Close, which waits for the handler
	u = New("v1.0.0", &http.Client{Timeout: 50 * time.Millisecond})
	u.releaseURL = srv.URL
	_, err = u.Latest(context.Background())
	if err == nil || err.Error() != "no answer from github.com within 50ms" || strings.Contains(err.Error(), srv.URL) {
		t.Fatalf("err = %v", err)
	}
}
