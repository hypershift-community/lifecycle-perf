package parser

import (
	"fmt"
	"reflect"
	"testing"
	"time"
)

func TestIsTrackedControlPlanePod(t *testing.T) {
	cases := []struct {
		name string
		path string
		want bool
	}{
		{
			name: "etcd member exact name",
			path: "dump/artifacts/public-114c483186/namespaces/clusters-public/core/pods/etcd-0.yaml",
			want: true,
		},
		{
			name: "kube-apiserver generated name",
			path: "dump/artifacts/public-114c483186/namespaces/clusters-public/core/pods/kube-apiserver-57d8449696-5xx94.yaml",
			want: true,
		},
		{
			name: "ignition-server-proxy longest prefix",
			path: "dump/artifacts/public-114c483186/namespaces/clusters-public/core/pods/ignition-server-proxy-abc.yaml",
			want: true,
		},
		{
			name: "ignition-server generated name",
			path: "dump/artifacts/public-114c483186/namespaces/clusters-public/core/pods/ignition-server-6d8f7c9b5d-x2knp.yaml",
			want: true,
		},
		{
			name: "control-plane-operator deployment",
			path: "control-plane-operator-6b7d9c8f4d-9lmn2.yaml",
			want: true,
		},
		{
			name: "untracked catalog pod",
			path: "dump/artifacts/public-114c483186/namespaces/clusters-public/core/pods/certified-operators-catalog-xyz.yaml",
			want: false,
		},
		{
			name: "untracked name sharing no component prefix",
			path: "certified-operators-catalog-xyz.yaml",
			want: false,
		},
		{
			name: "tracked component only as substring",
			path: "my-etcd-backup-job-123.yaml",
			want: false,
		},
		{
			name: "tracked component container log under pods/logs is skipped",
			path: "hypershift-dump/artifacts/namespaces/clusters-936867c5e1a429184fd5/core/pods/logs/kube-apiserver-654bbc5775-mhbcm-audit-logs.log",
			want: false,
		},
		{
			name: "tracked component previous container log is skipped",
			path: "dump/artifacts/public-114c483186/namespaces/clusters-public/core/pods/logs/etcd-0-etcd-previous.log",
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsTrackedControlPlanePod(tc.path); got != tc.want {
				t.Errorf("IsTrackedControlPlanePod(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}

func TestParsePodTiming(t *testing.T) {
	clusterCreated := time.Date(2026, 12, 2, 15, 24, 28, 0, time.UTC)

	validPod := []byte(`
metadata:
  name: kube-apiserver-57d8449696-5xx94
  namespace: clusters-public
  creationTimestamp: "2026-12-02T15:30:00Z"
  labels:
    app: kube-apiserver
status:
  conditions:
  - type: PodScheduled
    status: "True"
    lastTransitionTime: "2026-12-02T15:30:10Z"
  - type: Initialized
    status: "True"
    lastTransitionTime: "2026-12-02T15:30:25Z"
  - type: Ready
    status: "True"
    lastTransitionTime: "2026-12-02T15:31:00Z"
  containerStatuses:
  - restartCount: 2
  - restartCount: 1
  initContainerStatuses:
  - restartCount: 3
`)

	notReadyPod := []byte(`
metadata:
  name: etcd-0
  creationTimestamp: "2026-12-02T15:30:00Z"
  labels:
    app: etcd
status:
  conditions:
  - type: PodScheduled
    status: "True"
    lastTransitionTime: "2026-12-02T15:29:50Z"
  - type: Initialized
    status: "False"
    lastTransitionTime: "2026-12-02T15:30:20Z"
  - type: Ready
    status: "False"
    lastTransitionTime: "2026-12-02T15:30:40Z"
`)

	cases := []struct {
		name                string
		clusterCreationTime time.Time
		raw                 []byte
		want                *PodTiming
	}{
		{
			name:                "ready pod with restarts and cluster-relative timing",
			clusterCreationTime: clusterCreated,
			raw:                 validPod,
			want: &PodTiming{
				Component:               "kube-apiserver",
				PodName:                 "kube-apiserver-57d8449696-5xx94",
				CreationTime:            time.Date(2026, 12, 2, 15, 30, 0, 0, time.UTC),
				ScheduledSec:            floatPtr(10),
				InitializedSec:          floatPtr(25),
				ReadySec:                floatPtr(60),
				SinceClusterCreationSec: floatPtr(392),
				RestartCount:            6,
			},
		},
		{
			name:                "not ready pod ignores false and negative durations",
			clusterCreationTime: clusterCreated,
			raw:                 notReadyPod,
			want: &PodTiming{
				Component:    "etcd",
				PodName:      "etcd-0",
				CreationTime: time.Date(2026, 12, 2, 15, 30, 0, 0, time.UTC),
			},
		},
		{
			name:                "zero cluster creation time skips cluster-relative timing",
			clusterCreationTime: time.Time{},
			raw:                 validPod,
			want: &PodTiming{
				Component:      "kube-apiserver",
				PodName:        "kube-apiserver-57d8449696-5xx94",
				CreationTime:   time.Date(2026, 12, 2, 15, 30, 0, 0, time.UTC),
				ScheduledSec:   floatPtr(10),
				InitializedSec: floatPtr(25),
				ReadySec:       floatPtr(60),
				RestartCount:   6,
			},
		},
		{
			name:                "ready before cluster creation yields no relative timing",
			clusterCreationTime: time.Date(2026, 12, 2, 16, 0, 0, 0, time.UTC),
			raw:                 validPod,
			want: &PodTiming{
				Component:      "kube-apiserver",
				PodName:        "kube-apiserver-57d8449696-5xx94",
				CreationTime:   time.Date(2026, 12, 2, 15, 30, 0, 0, time.UTC),
				ScheduledSec:   floatPtr(10),
				InitializedSec: floatPtr(25),
				ReadySec:       floatPtr(60),
				RestartCount:   6,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParsePodTiming(tc.clusterCreationTime, tc.raw)
			if err != nil {
				t.Fatalf("ParsePodTiming failed: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ParsePodTiming() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParsePodTimingComponentDerivation(t *testing.T) {
	const created = "2026-12-02T15:30:00Z"

	cases := []struct {
		name   string
		pod    string
		labels map[string]string
		want   string
	}{
		{
			name: "app label matches tracked component",
			pod:  "custom-pod-abc123",
			labels: map[string]string{
				"app": "control-plane-operator",
			},
			want: "control-plane-operator",
		},
		{
			name:   "longest tracked prefix wins on pod name",
			pod:    "ignition-server-proxy-abc123",
			labels: nil,
			want:   "ignition-server-proxy",
		},
		{
			name:   "tracked prefix ignores untracked app label",
			pod:    "kube-apiserver-57d8449696-5xx94",
			labels: map[string]string{"app": "some-other-app"},
			want:   "kube-apiserver",
		},
		{
			name:   "fallback to untracked app label",
			pod:    "certified-operators-catalog-xyz",
			labels: map[string]string{"app": "certified-operators-catalog"},
			want:   "certified-operators-catalog",
		},
		{
			name:   "fallback to pod name",
			pod:    "bare-pod-123",
			labels: nil,
			want:   "bare-pod-123",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParsePodTiming(time.Time{}, []byte(minimalPodYAML(tc.pod, tc.labels, created)))
			if err != nil {
				t.Fatalf("ParsePodTiming failed: %v", err)
			}
			if got.Component != tc.want {
				t.Errorf("Component = %q, want %q", got.Component, tc.want)
			}
		})
	}
}

func TestParsePodTimingErrors(t *testing.T) {
	cases := []struct {
		name string
		raw  []byte
	}{
		{
			name: "invalid YAML",
			raw:  []byte("metadata: [unterminated"),
		},
		{
			name: "missing metadata.name",
			raw:  []byte("metadata:\n  creationTimestamp: \"2026-12-02T15:30:00Z\"\n"),
		},
		{
			name: "missing creationTimestamp",
			raw:  []byte("metadata:\n  name: etcd-0\n"),
		},
		{
			name: "unparseable creationTimestamp",
			raw:  []byte("metadata:\n  name: etcd-0\n  creationTimestamp: \"not-a-timestamp\"\n"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParsePodTiming(time.Time{}, tc.raw)
			if err == nil {
				t.Fatalf("ParsePodTiming() = %+v, want error", got)
			}
			if got != nil {
				t.Errorf("ParsePodTiming() returned %+v alongside error, want nil", got)
			}
		})
	}
}

func TestParsePodTimingRestartReason(t *testing.T) {
	t.Parallel()

	const podHeader = `
metadata:
  name: kube-apiserver-57d8449696-5xx94
  creationTimestamp: "2026-12-02T15:30:00Z"
status:
`

	cases := []struct {
		name       string
		statusYAML string
		want       string
	}{
		{
			name: "terminated lastState reason is reported",
			statusYAML: `  containerStatuses:
  - restartCount: 3
    lastState:
      terminated:
        exitCode: 137
        reason: OOMKilled
`,
			want: "OOMKilled",
		},
		{
			name: "OOMKilled outranks a generic Error in another container",
			statusYAML: `  containerStatuses:
  - state:
      terminated:
        reason: Error
  - lastState:
      terminated:
        reason: OOMKilled
`,
			want: "OOMKilled",
		},
		{
			name: "ImagePullBackOff outranks a generic terminated Error",
			statusYAML: `  containerStatuses:
  - lastState:
      terminated:
        reason: Error
  - state:
      waiting:
        reason: ImagePullBackOff
`,
			want: "ImagePullBackOff",
		},
		{
			name: "init container CrashLoopBackOff outranks ContainerCreating",
			statusYAML: `  containerStatuses:
  - state:
      waiting:
        reason: ContainerCreating
  initContainerStatuses:
  - state:
      waiting:
        reason: CrashLoopBackOff
`,
			want: "CrashLoopBackOff",
		},
		{
			name: "init container lastState Error is reported",
			statusYAML: `  initContainerStatuses:
  - restartCount: 1
    lastState:
      terminated:
        reason: Error
`,
			want: "Error",
		},
		{
			name: "current terminated reason without lastState is reported",
			statusYAML: `  containerStatuses:
  - state:
      terminated:
        reason: CreateContainerConfigError
`,
			want: "CreateContainerConfigError",
		},
		{
			name: "unknown non-benign waiting reason is surfaced",
			statusYAML: `  containerStatuses:
  - state:
      waiting:
        reason: SomeNewWaitingReason
`,
			want: "SomeNewWaitingReason",
		},
		{
			name: "benign lifecycle reasons are ignored",
			statusYAML: `  containerStatuses:
  - restartCount: 1
    lastState:
      terminated:
        reason: Completed
    state:
      waiting:
        reason: ContainerCreating
  initContainerStatuses:
  - state:
      waiting:
        reason: PodInitializing
  - state:
      terminated:
        reason: Completed
`,
			want: "",
		},
		{
			name:       "no container statuses yields empty reason",
			statusYAML: "  conditions: []\n",
			want:       "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParsePodTiming(time.Time{}, []byte(podHeader+tc.statusYAML))
			if err != nil {
				t.Fatalf("ParsePodTiming failed: %v", err)
			}
			if got.RestartReason != tc.want {
				t.Errorf("RestartReason = %q, want %q", got.RestartReason, tc.want)
			}
		})
	}
}

func TestMarkPostRolloutPods(t *testing.T) {
	t.Parallel()

	rolloutEnd := time.Date(2026, 12, 2, 15, 40, 0, 0, time.UTC)
	pods := []PodTiming{
		{PodName: "before-rollout", CreationTime: rolloutEnd.Add(-10 * time.Minute)},
		{PodName: "at-grace-boundary", CreationTime: rolloutEnd.Add(PodFlapGracePeriod)},
		{PodName: "after-grace", CreationTime: rolloutEnd.Add(PodFlapGracePeriod + time.Second)},
		{PodName: "missing-creation-time"},
	}

	MarkPostRolloutPods(pods, &rolloutEnd)

	want := map[string]bool{
		"before-rollout":        false,
		"at-grace-boundary":     false,
		"after-grace":           true,
		"missing-creation-time": false,
	}
	for _, pod := range pods {
		if pod.Flapped != want[pod.PodName] {
			t.Errorf("pod %q Flapped = %v, want %v", pod.PodName, pod.Flapped, want[pod.PodName])
		}
	}
}

func TestMarkPostRolloutPodsWithoutRollout(t *testing.T) {
	t.Parallel()

	pods := []PodTiming{
		{PodName: "early", SinceClusterCreationSec: floatPtr(40 * 60)},
		{PodName: "at-threshold", SinceClusterCreationSec: floatPtr(45 * 60)},
		{PodName: "late", SinceClusterCreationSec: floatPtr(46 * 60)},
		{PodName: "no-ready-timing"},
	}

	MarkPostRolloutPods(pods, nil)

	want := map[string]bool{
		"early":           false,
		"at-threshold":    false,
		"late":            true,
		"no-ready-timing": false,
	}
	for _, pod := range pods {
		if pod.Flapped != want[pod.PodName] {
			t.Errorf("pod %q Flapped = %v, want %v", pod.PodName, pod.Flapped, want[pod.PodName])
		}
	}
}

func minimalPodYAML(name string, labels map[string]string, creationTimestamp string) string {
	labelBlock := ""
	if len(labels) > 0 {
		labelBlock = "  labels:\n"
		for k, v := range labels {
			labelBlock += fmt.Sprintf("    %s: %s\n", k, v)
		}
	}
	return fmt.Sprintf(
		"metadata:\n  name: %s\n  creationTimestamp: %q\n%sstatus: {}\n",
		name, creationTimestamp, labelBlock,
	)
}

func floatPtr(v float64) *float64 {
	return &v
}
