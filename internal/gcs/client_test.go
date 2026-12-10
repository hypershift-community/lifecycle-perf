package gcs

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBuildSummaryGCSPrefix(t *testing.T) {
	b := BuildSummary{
		SpyglassLink: "/view/gs/test-platform-results/pr-logs/pull/openshift_hypershift/10395/pull-ci-openshift-hypershift-main-e2e-v2-aws/2128070689054265344",
	}
	want := "pr-logs/pull/openshift_hypershift/10395/pull-ci-openshift-hypershift-main-e2e-v2-aws/2128070689054265344"
	if got := b.GCSPrefix(); got != want {
		t.Fatalf("GCSPrefix() = %q, want %q", got, want)
	}
}

func TestOlderLinkExtraction(t *testing.T) {
	html := []byte(`
<a href="/job-history/gs/test-platform-results/pr-logs/directory/pull-ci-openshift-hypershift-main-e2e-v2-aws?buildId=2127381581038358528">&lt;- Older Runs</a>
<a href="/job-history/gs/test-platform-results/pr-logs/directory/pull-ci-openshift-hypershift-main-e2e-v2-aws?buildId=2128195623218843649">Newer Runs -&gt;</a>
`)
	m := olderLinkRe.FindSubmatch(html)
	if m == nil {
		t.Fatal("expected Older Runs link match")
	}
	want := "/job-history/gs/test-platform-results/pr-logs/directory/pull-ci-openshift-hypershift-main-e2e-v2-aws?buildId=2127381581038358528"
	if string(m[1]) != want {
		t.Fatalf("got %q, want %q", string(m[1]), want)
	}
}

func TestReadCapped(t *testing.T) {
	for _, tc := range []struct {
		name    string
		limit   int64
		body    string
		wantErr bool
	}{
		{name: "under limit", limit: 8, body: "abc"},
		{name: "exactly at limit", limit: 3, body: "abc"},
		{name: "over limit", limit: 3, body: "abcd", wantErr: true},
		{name: "empty body", limit: 3, body: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readCapped(strings.NewReader(tc.body), tc.limit)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("readCapped() = %q, want error", got)
				}
				if !errors.Is(err, errObjectTooLarge) {
					t.Errorf("err = %v, want errObjectTooLarge", err)
				}
				if got != nil {
					t.Errorf("readCapped() returned %q alongside error, want nil", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("readCapped() error = %v", err)
			}
			if string(got) != tc.body {
				t.Errorf("readCapped() = %q, want %q", got, tc.body)
			}
		})
	}
}

func TestFetchObjectReturnsNon2xxError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := &Client{httpClient: srv.Client(), bucket: "test-bucket"}
	if _, err := c.getBytes(context.Background(), srv.URL); err == nil {
		t.Fatal("getBytes() error = nil, want non-2xx error")
	} else if !strings.Contains(err.Error(), "HTTP 500") {
		t.Errorf("err = %v, want HTTP 500 mention", err)
	}
}

func TestFetchObjectReturnsBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"passed":true}`)
	}))
	defer srv.Close()

	c := &Client{httpClient: srv.Client(), bucket: "test-bucket"}
	got, err := c.getBytes(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("getBytes() error = %v", err)
	}
	if string(got) != `{"passed":true}` {
		t.Errorf("getBytes() = %q, want the response body", got)
	}
}
