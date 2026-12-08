package config

import "testing"

func TestDefaultJobs(t *testing.T) {
	jobs := DefaultJobs()
	if len(jobs) != 4 {
		t.Fatalf("DefaultJobs() returned %d jobs, want 4", len(jobs))
	}

	want := []struct {
		name     string
		platform string
		target   string
		layout   string
	}{
		{
			name:     "pull-ci-openshift-hypershift-main-e2e-v2-aws",
			platform: "aws",
			target:   "e2e-v2-aws",
			layout:   LayoutV2,
		},
		{
			name:     "pull-ci-openshift-hypershift-main-e2e-v2-azure-self-managed",
			platform: "azure",
			target:   "e2e-v2-azure-self-managed",
			layout:   LayoutV2,
		},
		{
			name:     "pull-ci-openshift-hypershift-main-e2e-v2-gke",
			platform: "gcp",
			target:   "e2e-v2-gke",
			layout:   LayoutV2,
		},
		{
			name:     "pull-ci-openshift-hypershift-main-e2e-kubevirt-aws-ovn-reduced",
			platform: "kubevirt",
			target:   "e2e-kubevirt-aws-ovn-reduced",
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
		if job.JobType != "presubmit" {
			t.Errorf("job[%d].JobType = %q, want presubmit", i, job.JobType)
		}
		if job.Branch != "main" {
			t.Errorf("job[%d].Branch = %q, want main", i, job.Branch)
		}
		if job.Layout != w.layout {
			t.Errorf("job[%d].Layout = %q, want %q", i, job.Layout, w.layout)
		}
		if got := job.EffectiveLayout(); got != w.layout {
			t.Errorf("job[%d].EffectiveLayout() = %q, want %q", i, got, w.layout)
		}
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
