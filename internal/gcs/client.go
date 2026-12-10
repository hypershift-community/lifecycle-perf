package gcs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// BuildSummary represents one build entry from Prow's job-history page.
type BuildSummary struct {
	ID           string    `json:"ID"`
	SpyglassLink string    `json:"SpyglassLink"`
	Started      time.Time `json:"Started"`
	Duration     int64     `json:"Duration"` // nanoseconds in Prow JSON
	Result       string    `json:"Result"`
	Refs         *ProwRefs `json:"Refs"`
}

type ProwRefs struct {
	Org     string     `json:"org"`
	Repo    string     `json:"repo"`
	BaseRef string     `json:"base_ref"`
	BaseSHA string     `json:"base_sha"`
	Pulls   []ProwPull `json:"pulls"`
}

type ProwPull struct {
	Number int    `json:"number"`
	Author string `json:"author"`
	SHA    string `json:"sha"`
	Title  string `json:"title"`
	Link   string `json:"link"`
}

// GCSPrefix returns the object prefix inside the bucket (e.g.
// "pr-logs/pull/openshift_hypershift/10395/pull-ci-openshift-hypershift-main-e2e-v2-aws/2128070689054265344").
func (b BuildSummary) GCSPrefix() string {
	link := strings.TrimSpace(b.SpyglassLink)
	for _, marker := range []string{
		"/view/gs/test-platform-results-public/",
		"/view/gs/test-platform-results/",
	} {
		if idx := strings.Index(link, marker); idx >= 0 {
			return strings.Trim(link[idx+len(marker):], "/")
		}
	}
	return ""
}

// FinishedMeta represents finished.json at the build root.
type FinishedMeta struct {
	Timestamp int64  `json:"timestamp"`
	Passed    bool   `json:"passed"`
	Result    string `json:"result"`
	Revision  string `json:"revision"`
}

type Client struct {
	httpClient  *http.Client
	bucket      string
	prowBaseURL string
}

func NewClient(bucket, prowBaseURL string) *Client {
	return &Client{
		httpClient: &http.Client{
			Timeout: 45 * time.Second,
		},
		bucket:      bucket,
		prowBaseURL: strings.TrimRight(prowBaseURL, "/"),
	}
}

var (
	allBuildsRe = regexp.MustCompile(`(?s)var allBuilds = (\[.*?\]);`)
	olderLinkRe = regexp.MustCompile(`href="(/job-history/[^"]*buildId=[0-9]+)"[^>]*>[^<]*Older`)
)

// ListRecentBuilds fetches up to maxBuilds builds from Prow job-history across up to maxPages pages.
func (c *Client) ListRecentBuilds(ctx context.Context, jobName, jobType string, maxPages, maxBuilds int) ([]BuildSummary, error) {
	if maxPages <= 0 {
		maxPages = 1
	}
	if maxBuilds <= 0 {
		maxBuilds = 20
	}

	var path string
	if jobType == "periodic" {
		path = fmt.Sprintf("/job-history/gs/test-platform-results/logs/%s", jobName)
	} else {
		path = fmt.Sprintf("/job-history/gs/test-platform-results/pr-logs/directory/%s", jobName)
	}

	seen := make(map[string]struct{})
	var results []BuildSummary

	nextURL := c.prowBaseURL + path
	for page := 0; page < maxPages && nextURL != "" && len(results) < maxBuilds; page++ {
		body, err := c.getBytes(ctx, nextURL)
		if err != nil {
			return results, fmt.Errorf("fetch job-history page %d (%s): %w", page+1, nextURL, err)
		}

		m := allBuildsRe.FindSubmatch(body)
		if m == nil {
			return results, fmt.Errorf("allBuilds JSON not found in %s", nextURL)
		}

		var pageBuilds []BuildSummary
		if err := json.Unmarshal(m[1], &pageBuilds); err != nil {
			return results, fmt.Errorf("unmarshal allBuilds from %s: %w", nextURL, err)
		}

		added := 0
		for _, b := range pageBuilds {
			if _, ok := seen[b.ID]; ok {
				continue
			}
			seen[b.ID] = struct{}{}
			results = append(results, b)
			added++
			if len(results) >= maxBuilds {
				break
			}
		}

		if added == 0 {
			break
		}

		// Follow the "Older Runs" pagination link.
		if link := olderLinkRe.FindSubmatch(body); link != nil {
			nextURL = c.prowBaseURL + string(link[1])
		} else {
			nextURL = ""
		}
	}

	return results, nil
}

type gcsListResponse struct {
	Prefixes      []string `json:"prefixes"`
	Items         []gcsObj `json:"items"`
	NextPageToken string   `json:"nextPageToken"`
}

type gcsObj struct {
	Name string `json:"name"`
	Size string `json:"size"`
}

// ListPrefixes lists immediate child "directories" under prefix using delimiter="/".
func (c *Client) ListPrefixes(ctx context.Context, prefix string) ([]string, error) {
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	var prefixes []string
	pageToken := ""
	for {
		u := fmt.Sprintf("https://storage.googleapis.com/storage/v1/b/%s/o?prefix=%s&delimiter=/&maxResults=500",
			url.PathEscape(c.bucket), url.QueryEscape(prefix))
		if pageToken != "" {
			u += "&pageToken=" + url.QueryEscape(pageToken)
		}
		body, err := c.getBytes(ctx, u)
		if err != nil {
			return nil, err
		}
		var resp gcsListResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, fmt.Errorf("decode GCS list response: %w", err)
		}
		prefixes = append(prefixes, resp.Prefixes...)
		if resp.NextPageToken == "" {
			break
		}
		pageToken = resp.NextPageToken
	}
	return prefixes, nil
}

// ListObjects lists object names under prefix (no delimiter).
func (c *Client) ListObjects(ctx context.Context, prefix string) ([]string, error) {
	var names []string
	pageToken := ""
	for {
		u := fmt.Sprintf("https://storage.googleapis.com/storage/v1/b/%s/o?prefix=%s&fields=items(name),nextPageToken&maxResults=500",
			url.PathEscape(c.bucket), url.QueryEscape(prefix))
		if pageToken != "" {
			u += "&pageToken=" + url.QueryEscape(pageToken)
		}
		body, err := c.getBytes(ctx, u)
		if err != nil {
			return nil, err
		}
		var resp gcsListResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, fmt.Errorf("decode GCS object list: %w", err)
		}
		for _, item := range resp.Items {
			names = append(names, item.Name)
		}
		if resp.NextPageToken == "" {
			break
		}
		pageToken = resp.NextPageToken
	}
	return names, nil
}

// FetchObject downloads a single object from the public GCS bucket.
func (c *Client) FetchObject(ctx context.Context, objectPath string) ([]byte, error) {
	u := fmt.Sprintf("https://storage.googleapis.com/%s/%s", c.bucket, strings.TrimLeft(objectPath, "/"))
	return c.getBytes(ctx, u)
}

// FetchFinished fetches finished.json for a build if available.
func (c *Client) FetchFinished(ctx context.Context, gcsPrefix string) (*FinishedMeta, error) {
	raw, err := c.FetchObject(ctx, gcsPrefix+"/finished.json")
	if err != nil {
		return nil, err
	}
	var fm FinishedMeta
	if err := json.Unmarshal(raw, &fm); err != nil {
		return nil, err
	}
	return &fm, nil
}

// maxObjectBytes caps a single GCS object read. Prow artifacts are small
// (finished.json, pod YAMLs); the bound only exists so a hostile or corrupt
// response cannot exhaust memory.
const maxObjectBytes = 64 << 20 // 64 MiB

var errObjectTooLarge = fmt.Errorf("object exceeds %d byte limit", maxObjectBytes)

// readCapped reads at most limit bytes from r. Reading limit+1 bytes is what
// detects an oversized body, so a truncated object is never accepted as whole.
func readCapped(r io.Reader, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, errObjectTooLarge
	}
	return body, nil
}

func (c *Client) getBytes(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "hypershift-lifecycle-perf/0.1")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("HTTP %d for %s: %s", resp.StatusCode, rawURL, strings.TrimSpace(string(snippet)))
	}

	body, err := readCapped(resp.Body, maxObjectBytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", rawURL, err)
	}
	return body, nil
}

var ErrNotFound = fmt.Errorf("object not found")
