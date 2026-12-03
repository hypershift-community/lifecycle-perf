package gcs

import "testing"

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
