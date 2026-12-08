package config

import (
	"reflect"
	"testing"
)

func TestDefaultJobs(t *testing.T) {
	jobs := DefaultJobs()
	if len(jobs) != 12 {
		t.Fatalf("DefaultJobs() returned %d jobs, want 12", len(jobs))
	}

	want := []struct {
		name     string
		platform string
		target   string
		jobType  string
		branch   string
		layout   string
	}{
		{
			name:     "pull-ci-openshift-hypershift-main-e2e-v2-aws",
			platform: "aws",
			target:   "e2e-v2-aws",
			jobType:  "presubmit",
			branch:   "main",
			layout:   LayoutV2,
		},
		{
			name:     "pull-ci-openshift-hypershift-main-e2e-v2-azure-self-managed",
			platform: "azure",
			target:   "e2e-v2-azure-self-managed",
			jobType:  "presubmit",
			branch:   "main",
			layout:   LayoutV2,
		},
		{
			name:     "pull-ci-openshift-hypershift-main-e2e-v2-gke",
			platform: "gcp",
			target:   "e2e-v2-gke",
			jobType:  "presubmit",
			branch:   "main",
			layout:   LayoutV2,
		},
		{
			name:     "pull-ci-openshift-hypershift-main-e2e-kubevirt-aws-ovn-reduced",
			platform: "kubevirt",
			target:   "e2e-kubevirt-aws-ovn-reduced",
			jobType:  "presubmit",
			branch:   "main",
			layout:   LayoutV1Dump,
		},
		{
			name:     "periodic-ci-openshift-hypershift-release-5.2-periodics-e2e-v2-aws",
			platform: "aws",
			target:   "e2e-v2-aws",
			jobType:  "periodic",
			branch:   "release-5.2",
			layout:   LayoutV2,
		},
		{
			name:     "periodic-ci-openshift-hypershift-release-5.2-periodics-e2e-v2-azure-self-managed",
			platform: "azure",
			target:   "e2e-v2-azure-self-managed",
			jobType:  "periodic",
			branch:   "release-5.2",
			layout:   LayoutV2,
		},
		{
			name:     "periodic-ci-openshift-hypershift-release-5.2-periodics-e2e-v2-gke",
			platform: "gcp",
			target:   "e2e-v2-gke",
			jobType:  "periodic",
			branch:   "release-5.2",
			layout:   LayoutV2,
		},
		{
			name:     "periodic-ci-openshift-hypershift-release-5.2-periodics-e2e-kubevirt-aws-ovn-csi",
			platform: "kubevirt",
			target:   "e2e-kubevirt-aws-ovn-csi",
			jobType:  "periodic",
			branch:   "release-5.2",
			layout:   LayoutV1Dump,
		},
		{
			name:     "periodic-ci-openshift-hypershift-release-5.1-periodics-e2e-v2-aws",
			platform: "aws",
			target:   "e2e-v2-aws",
			jobType:  "periodic",
			branch:   "release-5.1",
			layout:   LayoutV2,
		},
		{
			name:     "periodic-ci-openshift-hypershift-release-5.1-periodics-e2e-v2-azure-self-managed",
			platform: "azure",
			target:   "e2e-v2-azure-self-managed",
			jobType:  "periodic",
			branch:   "release-5.1",
			layout:   LayoutV2,
		},
		{
			name:     "periodic-ci-openshift-hypershift-release-5.1-periodics-e2e-v2-gke",
			platform: "gcp",
			target:   "e2e-v2-gke",
			jobType:  "periodic",
			branch:   "release-5.1",
			layout:   LayoutV2,
		},
		{
			name:     "periodic-ci-openshift-hypershift-release-5.1-periodics-e2e-kubevirt-aws-ovn-csi",
			platform: "kubevirt",
			target:   "e2e-kubevirt-aws-ovn-csi",
			jobType:  "periodic",
			branch:   "release-5.1",
			layout:   LayoutV1Dump,
		},
	}

	for i, w := range want {
		job := jobs[i]
		if job.Name != w.name {
			t.Errorf("job[%d].Name = %q, want %q", i, job.Name, w.name)
		}
		if job.Platform != w.platform {
			t.Errorf("job[%d].Platform = %q, want %q", i, job.Platform, w.platform)
		}
		if job.Target != w.target {
			t.Errorf("job[%d].Target = %q, want %q", i, job.Target, w.target)
		}
		if job.JobType != w.jobType {
			t.Errorf("job[%d].JobType = %q, want %q", i, job.JobType, w.jobType)
		}
		if job.Branch != w.branch {
			t.Errorf("job[%d].Branch = %q, want %q", i, job.Branch, w.branch)
		}
		if job.Layout != w.layout {
			t.Errorf("job[%d].Layout = %q, want %q", i, job.Layout, w.layout)
		}
		if got := job.EffectiveLayout(); got != w.layout {
			t.Errorf("job[%d].EffectiveLayout() = %q, want %q", i, got, w.layout)
		}
	}
}

func TestDefaultStreams(t *testing.T) {
	streams := DefaultStreams()
	want := []Stream{
		{
			Slug:    "main-presubmits",
			Path:    "/",
			Label:   "Main Presubmits",
			Title:   "Main Presubmits (main)",
			JobType: "presubmit",
			Branch:  "main",
			Platforms: map[string]string{
				"aws":      "e2e-v2-aws",
				"azure":    "e2e-v2-azure-self-managed",
				"gcp":      "e2e-v2-gke",
				"kubevirt": "e2e-kubevirt-aws-ovn-reduced",
			},
			Jobs: []StreamJob{
				{
					Name:       "pull-ci-openshift-hypershift-main-e2e-v2-aws",
					Platform:   "aws",
					Target:     "e2e-v2-aws",
					Layout:     LayoutV2,
					HistoryURL: "https://prow.ci.openshift.org/job-history/gs/test-platform-results/pr-logs/directory/pull-ci-openshift-hypershift-main-e2e-v2-aws",
				},
				{
					Name:       "pull-ci-openshift-hypershift-main-e2e-v2-azure-self-managed",
					Platform:   "azure",
					Target:     "e2e-v2-azure-self-managed",
					Layout:     LayoutV2,
					HistoryURL: "https://prow.ci.openshift.org/job-history/gs/test-platform-results/pr-logs/directory/pull-ci-openshift-hypershift-main-e2e-v2-azure-self-managed",
				},
				{
					Name:       "pull-ci-openshift-hypershift-main-e2e-v2-gke",
					Platform:   "gcp",
					Target:     "e2e-v2-gke",
					Layout:     LayoutV2,
					HistoryURL: "https://prow.ci.openshift.org/job-history/gs/test-platform-results/pr-logs/directory/pull-ci-openshift-hypershift-main-e2e-v2-gke",
				},
				{
					Name:       "pull-ci-openshift-hypershift-main-e2e-kubevirt-aws-ovn-reduced",
					Platform:   "kubevirt",
					Target:     "e2e-kubevirt-aws-ovn-reduced",
					Layout:     LayoutV1Dump,
					HistoryURL: "https://prow.ci.openshift.org/job-history/gs/test-platform-results/pr-logs/directory/pull-ci-openshift-hypershift-main-e2e-kubevirt-aws-ovn-reduced",
				},
			},
		},
		{
			Slug:    "periodic-5.2",
			Path:    "/periodics/5.2",
			Label:   "OCP 5.2 Periodics",
			Title:   "OCP 5.2 Periodics (release-5.2)",
			JobType: "periodic",
			Branch:  "release-5.2",
			Version: "5.2",
			Platforms: map[string]string{
				"aws":      "e2e-v2-aws",
				"azure":    "e2e-v2-azure-self-managed",
				"gcp":      "e2e-v2-gke",
				"kubevirt": "e2e-kubevirt-aws-ovn-csi",
			},
			Jobs: []StreamJob{
				{
					Name:       "periodic-ci-openshift-hypershift-release-5.2-periodics-e2e-v2-aws",
					Platform:   "aws",
					Target:     "e2e-v2-aws",
					Layout:     LayoutV2,
					HistoryURL: "https://prow.ci.openshift.org/job-history/gs/test-platform-results/logs/periodic-ci-openshift-hypershift-release-5.2-periodics-e2e-v2-aws",
				},
				{
					Name:       "periodic-ci-openshift-hypershift-release-5.2-periodics-e2e-v2-azure-self-managed",
					Platform:   "azure",
					Target:     "e2e-v2-azure-self-managed",
					Layout:     LayoutV2,
					HistoryURL: "https://prow.ci.openshift.org/job-history/gs/test-platform-results/logs/periodic-ci-openshift-hypershift-release-5.2-periodics-e2e-v2-azure-self-managed",
				},
				{
					Name:       "periodic-ci-openshift-hypershift-release-5.2-periodics-e2e-v2-gke",
					Platform:   "gcp",
					Target:     "e2e-v2-gke",
					Layout:     LayoutV2,
					HistoryURL: "https://prow.ci.openshift.org/job-history/gs/test-platform-results/logs/periodic-ci-openshift-hypershift-release-5.2-periodics-e2e-v2-gke",
				},
				{
					Name:       "periodic-ci-openshift-hypershift-release-5.2-periodics-e2e-kubevirt-aws-ovn-csi",
					Platform:   "kubevirt",
					Target:     "e2e-kubevirt-aws-ovn-csi",
					Layout:     LayoutV1Dump,
					HistoryURL: "https://prow.ci.openshift.org/job-history/gs/test-platform-results/logs/periodic-ci-openshift-hypershift-release-5.2-periodics-e2e-kubevirt-aws-ovn-csi",
				},
			},
		},
		{
			Slug:    "periodic-5.1",
			Path:    "/periodics/5.1",
			Label:   "OCP 5.1 Periodics",
			Title:   "OCP 5.1 Periodics (release-5.1)",
			JobType: "periodic",
			Branch:  "release-5.1",
			Version: "5.1",
			Platforms: map[string]string{
				"aws":      "e2e-v2-aws",
				"azure":    "e2e-v2-azure-self-managed",
				"gcp":      "e2e-v2-gke",
				"kubevirt": "e2e-kubevirt-aws-ovn-csi",
			},
			Jobs: []StreamJob{
				{
					Name:       "periodic-ci-openshift-hypershift-release-5.1-periodics-e2e-v2-aws",
					Platform:   "aws",
					Target:     "e2e-v2-aws",
					Layout:     LayoutV2,
					HistoryURL: "https://prow.ci.openshift.org/job-history/gs/test-platform-results/logs/periodic-ci-openshift-hypershift-release-5.1-periodics-e2e-v2-aws",
				},
				{
					Name:       "periodic-ci-openshift-hypershift-release-5.1-periodics-e2e-v2-azure-self-managed",
					Platform:   "azure",
					Target:     "e2e-v2-azure-self-managed",
					Layout:     LayoutV2,
					HistoryURL: "https://prow.ci.openshift.org/job-history/gs/test-platform-results/logs/periodic-ci-openshift-hypershift-release-5.1-periodics-e2e-v2-azure-self-managed",
				},
				{
					Name:       "periodic-ci-openshift-hypershift-release-5.1-periodics-e2e-v2-gke",
					Platform:   "gcp",
					Target:     "e2e-v2-gke",
					Layout:     LayoutV2,
					HistoryURL: "https://prow.ci.openshift.org/job-history/gs/test-platform-results/logs/periodic-ci-openshift-hypershift-release-5.1-periodics-e2e-v2-gke",
				},
				{
					Name:       "periodic-ci-openshift-hypershift-release-5.1-periodics-e2e-kubevirt-aws-ovn-csi",
					Platform:   "kubevirt",
					Target:     "e2e-kubevirt-aws-ovn-csi",
					Layout:     LayoutV1Dump,
					HistoryURL: "https://prow.ci.openshift.org/job-history/gs/test-platform-results/logs/periodic-ci-openshift-hypershift-release-5.1-periodics-e2e-kubevirt-aws-ovn-csi",
				},
			},
		},
	}
	if !reflect.DeepEqual(streams, want) {
		t.Fatalf("DefaultStreams() = %+v, want %+v", streams, want)
	}
}

func TestStreamsFromJobsPreservesFirstSeenOrder(t *testing.T) {
	jobs := []JobConfig{
		{Name: "p-52-aws", Platform: "aws", Target: "e2e-v2-aws", JobType: "periodic", Branch: "release-5.2"},
		{Name: "main-gcp", Platform: "gcp", Target: "e2e-v2-gke", JobType: "presubmit", Branch: "main"},
		{Name: "p-52-azure", Platform: "azure", Target: "e2e-v2-azure-self-managed", JobType: "periodic", Branch: "release-5.2"},
		{Name: "main-aws", Platform: "aws", Target: "e2e-v2-aws", JobType: "presubmit", Branch: "main"},
		{Name: "unknown", Platform: "aws", Target: "e2e-v2-aws", JobType: "presubmit", Branch: "release-5.2"},
	}

	streams := StreamsFromJobs(jobs)
	if len(streams) != 2 {
		t.Fatalf("got %d streams, want 2", len(streams))
	}
	if streams[0].Slug != "periodic-5.2" {
		t.Errorf("streams[0].Slug = %q, want periodic-5.2", streams[0].Slug)
	}
	if streams[1].Slug != "main-presubmits" {
		t.Errorf("streams[1].Slug = %q, want main-presubmits", streams[1].Slug)
	}
	wantPlatforms := map[string]string{
		"aws":   "e2e-v2-aws",
		"azure": "e2e-v2-azure-self-managed",
	}
	if !reflect.DeepEqual(streams[0].Platforms, wantPlatforms) {
		t.Errorf("streams[0].Platforms = %v, want %v", streams[0].Platforms, wantPlatforms)
	}
	if got := streams[0].Platforms["gcp"]; got != "" {
		t.Errorf("streams[0] must not absorb a main presubmit, got gcp=%q", got)
	}

	// Source Jobs keep first-seen order and project layout plus Prow history
	// URLs from each job type's own directory.
	wantPeriodicJobs := []StreamJob{
		{
			Name:       "p-52-aws",
			Platform:   "aws",
			Target:     "e2e-v2-aws",
			Layout:     LayoutV2,
			HistoryURL: "https://prow.ci.openshift.org/job-history/gs/test-platform-results/logs/p-52-aws",
		},
		{
			Name:       "p-52-azure",
			Platform:   "azure",
			Target:     "e2e-v2-azure-self-managed",
			Layout:     LayoutV2,
			HistoryURL: "https://prow.ci.openshift.org/job-history/gs/test-platform-results/logs/p-52-azure",
		},
	}
	if !reflect.DeepEqual(streams[0].Jobs, wantPeriodicJobs) {
		t.Errorf("streams[0].Jobs = %+v, want %+v", streams[0].Jobs, wantPeriodicJobs)
	}
	wantPresubmitJobs := []StreamJob{
		{
			Name:       "main-gcp",
			Platform:   "gcp",
			Target:     "e2e-v2-gke",
			Layout:     LayoutV2,
			HistoryURL: "https://prow.ci.openshift.org/job-history/gs/test-platform-results/pr-logs/directory/main-gcp",
		},
		{
			Name:       "main-aws",
			Platform:   "aws",
			Target:     "e2e-v2-aws",
			Layout:     LayoutV2,
			HistoryURL: "https://prow.ci.openshift.org/job-history/gs/test-platform-results/pr-logs/directory/main-aws",
		},
	}
	if !reflect.DeepEqual(streams[1].Jobs, wantPresubmitJobs) {
		t.Errorf("streams[1].Jobs = %+v, want %+v", streams[1].Jobs, wantPresubmitJobs)
	}
}

func TestStreamsFromJobsEmpty(t *testing.T) {
	streams := StreamsFromJobs(nil)
	if streams == nil {
		t.Fatal("StreamsFromJobs(nil) returned nil, want empty non-nil slice")
	}
	if len(streams) != 0 {
		t.Fatalf("StreamsFromJobs(nil) = %+v, want empty", streams)
	}
}

func TestJobConfigEffectiveLayout(t *testing.T) {
	tests := []struct {
		name   string
		layout string
		want   string
	}{
		{name: "empty defaults to v2", layout: "", want: LayoutV2},
		{name: "explicit v2", layout: LayoutV2, want: LayoutV2},
		{name: "explicit v1-dump", layout: LayoutV1Dump, want: LayoutV1Dump},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			job := JobConfig{Layout: tc.layout}
			if got := job.EffectiveLayout(); got != tc.want {
				t.Errorf("EffectiveLayout() = %q, want %q", got, tc.want)
			}
		})
	}
}
