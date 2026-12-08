package config

import (
	"reflect"
	"testing"
)

func TestDefaultJobs(t *testing.T) {
	jobs := DefaultJobs()
	if len(jobs) != 25 {
		t.Fatalf("DefaultJobs() returned %d jobs, want 25", len(jobs))
	}

	type wantJob struct {
		name     string
		platform string
		target   string
		jobType  string
		branch   string
		layout   string
		e2eStep  string
	}
	want := []wantJob{
		{"pull-ci-openshift-hypershift-main-e2e-v2-aws", "aws", "e2e-v2-aws", "presubmit", "main", LayoutV2, ""},
		{"pull-ci-openshift-hypershift-main-e2e-v2-azure-self-managed", "azure", "e2e-v2-azure-self-managed", "presubmit", "main", LayoutV2, ""},
		{"pull-ci-openshift-hypershift-main-e2e-v2-gke", "gcp", "e2e-v2-gke", "presubmit", "main", LayoutV2, ""},
		{"pull-ci-openshift-hypershift-main-e2e-kubevirt-aws-ovn-reduced", "kubevirt", "e2e-kubevirt-aws-ovn-reduced", "presubmit", "main", LayoutV1Dump, ""},

		{"periodic-ci-openshift-hypershift-release-5.2-periodics-e2e-v2-aws", "aws", "e2e-v2-aws", "periodic", "release-5.2", LayoutV2, ""},
		{"periodic-ci-openshift-hypershift-release-5.2-periodics-e2e-v2-azure-self-managed", "azure", "e2e-v2-azure-self-managed", "periodic", "release-5.2", LayoutV2, ""},
		{"periodic-ci-openshift-hypershift-release-5.2-periodics-e2e-v2-gke", "gcp", "e2e-v2-gke", "periodic", "release-5.2", LayoutV2, ""},
		{"periodic-ci-openshift-hypershift-release-5.2-periodics-e2e-kubevirt-aws-ovn-csi", "kubevirt", "e2e-kubevirt-aws-ovn-csi", "periodic", "release-5.2", LayoutV1Dump, ""},

		{"periodic-ci-openshift-hypershift-release-5.1-periodics-e2e-v2-aws", "aws", "e2e-v2-aws", "periodic", "release-5.1", LayoutV2, ""},
		{"periodic-ci-openshift-hypershift-release-5.1-periodics-e2e-v2-azure-self-managed", "azure", "e2e-v2-azure-self-managed", "periodic", "release-5.1", LayoutV2, ""},
		{"periodic-ci-openshift-hypershift-release-5.1-periodics-e2e-v2-gke", "gcp", "e2e-v2-gke", "periodic", "release-5.1", LayoutV2, ""},
		{"periodic-ci-openshift-hypershift-release-5.1-periodics-e2e-kubevirt-aws-ovn-csi", "kubevirt", "e2e-kubevirt-aws-ovn-csi", "periodic", "release-5.1", LayoutV1Dump, ""},

		{"periodic-ci-openshift-hypershift-release-5.0-periodics-e2e-v2-aws", "aws", "e2e-v2-aws", "periodic", "release-5.0", LayoutV2, ""},
		{"periodic-ci-openshift-hypershift-release-5.0-periodics-e2e-v2-azure-self-managed", "azure", "e2e-v2-azure-self-managed", "periodic", "release-5.0", LayoutV2, ""},
		{"periodic-ci-openshift-hypershift-release-5.0-periodics-e2e-v2-gke", "gcp", "e2e-v2-gke", "periodic", "release-5.0", LayoutV2, ""},
		{"periodic-ci-openshift-hypershift-release-5.0-periodics-e2e-kubevirt-aws-ovn-csi", "kubevirt", "e2e-kubevirt-aws-ovn-csi", "periodic", "release-5.0", LayoutV1Dump, ""},

		{"periodic-ci-openshift-hypershift-release-4.22-periodics-e2e-v2-aws", "aws", "e2e-v2-aws", "periodic", "release-4.22", LayoutV2, ""},
		{"periodic-ci-openshift-hypershift-release-4.22-periodics-e2e-aks", "azure", "e2e-aks", "periodic", "release-4.22", LayoutV1E2E, "hypershift-azure-run-e2e"},
		{"periodic-ci-openshift-hypershift-release-4.22-periodics-e2e-kubevirt-aws-ovn-csi", "kubevirt", "e2e-kubevirt-aws-ovn-csi", "periodic", "release-4.22", LayoutV1Dump, ""},

		{"periodic-ci-openshift-hypershift-release-4.21-periodics-e2e-aws-ovn", "aws", "e2e-aws-ovn", "periodic", "release-4.21", LayoutV1E2E, "hypershift-aws-run-e2e-external"},
		{"periodic-ci-openshift-hypershift-release-4.21-periodics-e2e-aks", "azure", "e2e-aks", "periodic", "release-4.21", LayoutV1E2E, "hypershift-azure-run-e2e"},
		{"periodic-ci-openshift-hypershift-release-4.21-periodics-e2e-kubevirt-aws-ovn-csi", "kubevirt", "e2e-kubevirt-aws-ovn-csi", "periodic", "release-4.21", LayoutV1Dump, ""},

		{"periodic-ci-openshift-hypershift-release-4.20-periodics-e2e-aws-ovn", "aws", "e2e-aws-ovn", "periodic", "release-4.20", LayoutV1E2E, "hypershift-aws-run-e2e-nested"},
		{"periodic-ci-openshift-hypershift-release-4.20-periodics-e2e-aks", "azure", "e2e-aks", "periodic", "release-4.20", LayoutV1E2E, "hypershift-azure-run-e2e"},
		{"periodic-ci-openshift-hypershift-release-4.20-periodics-e2e-kubevirt-aws-ovn-csi", "kubevirt", "e2e-kubevirt-aws-ovn-csi", "periodic", "release-4.20", LayoutV1Dump, ""},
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
		if job.E2EStep != w.e2eStep {
			t.Errorf("job[%d].E2EStep = %q, want %q", i, job.E2EStep, w.e2eStep)
		}
		if got := job.EffectiveLayout(); got != w.layout {
			t.Errorf("job[%d].EffectiveLayout() = %q, want %q", i, got, w.layout)
		}
	}
}

func TestDefaultStreams(t *testing.T) {
	streams := DefaultStreams()
	if len(streams) != 7 {
		t.Fatalf("DefaultStreams() returned %d streams, want 7", len(streams))
	}

	const historyBase = "https://prow.ci.openshift.org/job-history/gs/test-platform-results"
	type wantJob struct {
		platform string
		target   string
		layout   string
	}
	type wantStream struct {
		slug, path, label, title, jobType, branch, version string
		platforms                                          map[string]string
		jobs                                               []wantJob
	}
	v2 := []wantJob{
		{"aws", "e2e-v2-aws", LayoutV2},
		{"azure", "e2e-v2-azure-self-managed", LayoutV2},
		{"gcp", "e2e-v2-gke", LayoutV2},
		{"kubevirt", "e2e-kubevirt-aws-ovn-csi", LayoutV1Dump},
	}
	v2Platforms := map[string]string{
		"aws":      "e2e-v2-aws",
		"azure":    "e2e-v2-azure-self-managed",
		"gcp":      "e2e-v2-gke",
		"kubevirt": "e2e-kubevirt-aws-ovn-csi",
	}
	legacyPlatforms := map[string]string{
		"aws":      "e2e-aws-ovn",
		"azure":    "e2e-aks",
		"kubevirt": "e2e-kubevirt-aws-ovn-csi",
	}
	legacy422Platforms := map[string]string{
		"aws":      "e2e-v2-aws",
		"azure":    "e2e-aks",
		"kubevirt": "e2e-kubevirt-aws-ovn-csi",
	}
	legacyJobs := func(awsTarget, awsLayout string) []wantJob {
		return []wantJob{
			{"aws", awsTarget, awsLayout},
			{"azure", "e2e-aks", LayoutV1E2E},
			{"kubevirt", "e2e-kubevirt-aws-ovn-csi", LayoutV1Dump},
		}
	}

	want := []wantStream{
		{
			slug: "main-presubmits", path: "/", label: "Main Presubmits",
			title: "Main Presubmits (main)", jobType: "presubmit", branch: "main",
			platforms: map[string]string{
				"aws":      "e2e-v2-aws",
				"azure":    "e2e-v2-azure-self-managed",
				"gcp":      "e2e-v2-gke",
				"kubevirt": "e2e-kubevirt-aws-ovn-reduced",
			},
			jobs: []wantJob{
				{"aws", "e2e-v2-aws", LayoutV2},
				{"azure", "e2e-v2-azure-self-managed", LayoutV2},
				{"gcp", "e2e-v2-gke", LayoutV2},
				{"kubevirt", "e2e-kubevirt-aws-ovn-reduced", LayoutV1Dump},
			},
		},
		{
			slug: "periodic-5.2", path: "/periodics/5.2", label: "OCP 5.2 Periodics",
			title: "OCP 5.2 Periodics (release-5.2)", jobType: "periodic", branch: "release-5.2", version: "5.2",
			platforms: v2Platforms, jobs: v2,
		},
		{
			slug: "periodic-5.1", path: "/periodics/5.1", label: "OCP 5.1 Periodics",
			title: "OCP 5.1 Periodics (release-5.1)", jobType: "periodic", branch: "release-5.1", version: "5.1",
			platforms: v2Platforms, jobs: v2,
		},
		{
			slug: "periodic-5.0", path: "/periodics/5.0", label: "OCP 5.0 Periodics",
			title: "OCP 5.0 Periodics (release-5.0)", jobType: "periodic", branch: "release-5.0", version: "5.0",
			platforms: v2Platforms, jobs: v2,
		},
		{
			slug: "periodic-4.22", path: "/periodics/4.22", label: "OCP 4.22 Periodics",
			title: "OCP 4.22 Periodics (release-4.22)", jobType: "periodic", branch: "release-4.22", version: "4.22",
			platforms: legacy422Platforms, jobs: legacyJobs("e2e-v2-aws", LayoutV2),
		},
		{
			slug: "periodic-4.21", path: "/periodics/4.21", label: "OCP 4.21 Periodics",
			title: "OCP 4.21 Periodics (release-4.21)", jobType: "periodic", branch: "release-4.21", version: "4.21",
			platforms: legacyPlatforms, jobs: legacyJobs("e2e-aws-ovn", LayoutV1E2E),
		},
		{
			slug: "periodic-4.20", path: "/periodics/4.20", label: "OCP 4.20 Periodics",
			title: "OCP 4.20 Periodics (release-4.20)", jobType: "periodic", branch: "release-4.20", version: "4.20",
			platforms: legacyPlatforms, jobs: legacyJobs("e2e-aws-ovn", LayoutV1E2E),
		},
	}

	for i, w := range want {
		stream := streams[i]
		if stream.Slug != w.slug || stream.Path != w.path || stream.Label != w.label ||
			stream.Title != w.title || stream.JobType != w.jobType || stream.Branch != w.branch ||
			stream.Version != w.version {
			t.Errorf("stream[%d] = %+v, want slug %q path %q title %q", i, stream, w.slug, w.path, w.title)
		}
		if !reflect.DeepEqual(stream.Platforms, w.platforms) {
			t.Errorf("%s Platforms = %v, want %v", w.slug, stream.Platforms, w.platforms)
		}
		if len(stream.Jobs) != len(w.jobs) {
			t.Fatalf("%s jobs = %+v, want %d entries", w.slug, stream.Jobs, len(w.jobs))
		}
		prefix, dir := "pull-ci-openshift-hypershift-"+w.branch+"-", "pr-logs/directory"
		if w.jobType == "periodic" {
			prefix, dir = "periodic-ci-openshift-hypershift-"+w.branch+"-periodics-", "logs"
		}
		for j, wj := range w.jobs {
			job := stream.Jobs[j]
			name := prefix + wj.target
			wantJob := StreamJob{
				Name:       name,
				Platform:   wj.platform,
				Target:     wj.target,
				Layout:     wj.layout,
				HistoryURL: historyBase + "/" + dir + "/" + name,
			}
			if job != wantJob {
				t.Errorf("%s job[%d] = %+v, want %+v", w.slug, j, job, wantJob)
			}
		}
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
