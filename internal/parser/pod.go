package parser

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// trackedControlPlaneComponents is the single source of truth for the
// HyperShift control-plane components whose pod-level timings are collected.
// Pods are matched either exactly or by a "<component>-" name prefix.
var trackedControlPlaneComponents = []string{
	"control-plane-operator",
	"etcd",
	"kube-apiserver",
	"kube-controller-manager",
	"kube-scheduler",
	"openshift-apiserver",
	"openshift-oauth-apiserver",
	"oauth-openshift",
	"ignition-server",
	"ignition-server-proxy",
	"konnectivity-server",
	"cluster-api",
	"capi-provider",
	"hosted-cluster-config-operator",
	"cluster-version-operator",
	"router",
}

// PodTiming holds the startup timings and restart count for one control-plane pod.
type PodTiming struct {
	Component               string    `json:"component"`
	PodName                 string    `json:"pod_name"`
	CreationTime            time.Time `json:"creation_time"`
	ScheduledSec            *float64  `json:"scheduled_sec"`
	InitializedSec          *float64  `json:"initialized_sec"`
	ReadySec                *float64  `json:"ready_sec"`
	SinceClusterCreationSec *float64  `json:"since_cluster_creation_sec"`
	RestartCount            int       `json:"restart_count"`
	Flapped                 bool      `json:"flapped"`
	RestartReason           string    `json:"restart_reason,omitempty"`
}

type podDoc struct {
	Metadata struct {
		Name              string            `yaml:"name"`
		CreationTimestamp string            `yaml:"creationTimestamp"`
		Labels            map[string]string `yaml:"labels"`
	} `yaml:"metadata"`
	Status struct {
		Conditions            []conditionDoc       `yaml:"conditions"`
		ContainerStatuses     []containerStatusDoc `yaml:"containerStatuses"`
		InitContainerStatuses []containerStatusDoc `yaml:"initContainerStatuses"`
	} `yaml:"status"`
}

type containerStatusDoc struct {
	RestartCount int               `yaml:"restartCount"`
	State        containerStateDoc `yaml:"state"`
	LastState    containerStateDoc `yaml:"lastState"`
}

// containerStateDoc mirrors the subset of core/v1 ContainerState whose reasons
// distinguish a healthy container lifecycle from a restart or startup failure.
type containerStateDoc struct {
	Waiting    *containerStateStatusDoc `yaml:"waiting"`
	Terminated *containerStateStatusDoc `yaml:"terminated"`
}

type containerStateStatusDoc struct {
	Reason string `yaml:"reason"`
}

// containerReasonRank scores container state reasons by diagnostic value so
// that the most informative one wins when several containers report different
// reasons. Higher ranks are preferred.
var containerReasonRank = map[string]int{
	"OOMKilled":                  100,
	"CrashLoopBackOff":           90,
	"ImagePullBackOff":           80,
	"ErrImagePull":               75,
	"CreateContainerConfigError": 70,
	"CreateContainerError":       65,
	"RunContainerError":          60,
	"ContainerCannotRun":         55,
	"PreStartHookError":          50,
	"PostStartHookError":         50,
	"StartError":                 45,
	"Error":                      40,
	"ContainerStatusUnknown":     30,
	"TerminationByKubelet":       20,
}

// benignContainerReasons are normal lifecycle states that must never be
// reported as a restart reason.
var benignContainerReasons = map[string]bool{
	"":                  true,
	"Completed":         true,
	"ContainerCreating": true,
	"PodInitializing":   true,
}

// IsTrackedControlPlanePod reports whether the pod YAML at objectPath belongs to
// a curated HyperShift control-plane component. It requires a ".yaml" suffix and
// inspects the basename only, letting the scraper skip container logs under
// core/pods/logs/*.log as well as non-critical pods in a dump.
func IsTrackedControlPlanePod(objectPath string) bool {
	if !strings.HasSuffix(objectPath, ".yaml") {
		return false
	}
	name := strings.TrimSuffix(filepath.Base(objectPath), ".yaml")
	for _, component := range trackedControlPlaneComponents {
		if name == component || strings.HasPrefix(name, component+"-") {
			return true
		}
	}
	return false
}

// ParsePodTiming parses a core/v1 Pod YAML into a PodTiming. Durations are
// measured from the pod's creationTimestamp; negative (clock-skewed) durations
// are ignored.
func ParsePodTiming(clusterCreationTime time.Time, raw []byte) (*PodTiming, error) {
	var doc podDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("unmarshal Pod YAML: %w", err)
	}
	if doc.Metadata.Name == "" || doc.Metadata.CreationTimestamp == "" {
		return nil, fmt.Errorf("Pod missing metadata.name or creationTimestamp")
	}

	created, err := time.Parse(time.RFC3339, doc.Metadata.CreationTimestamp)
	if err != nil {
		return nil, fmt.Errorf("parse Pod creationTimestamp %q: %w", doc.Metadata.CreationTimestamp, err)
	}

	pt := &PodTiming{
		Component:    derivePodComponent(doc.Metadata.Name, doc.Metadata.Labels),
		PodName:      doc.Metadata.Name,
		CreationTime: created,
	}

	var readyAt *time.Time
	for _, c := range doc.Status.Conditions {
		if c.Status != "True" || c.LastTransitionTime == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, c.LastTransitionTime)
		if err != nil {
			continue
		}
		sec := secondsSince(created, t)
		if sec == nil {
			continue
		}
		switch c.Type {
		case "PodScheduled":
			pt.ScheduledSec = sec
		case "Initialized":
			pt.InitializedSec = sec
		case "Ready":
			pt.ReadySec = sec
			readyAt = &t
		}
	}

	if readyAt != nil && !clusterCreationTime.IsZero() {
		pt.SinceClusterCreationSec = secondsSince(clusterCreationTime, *readyAt)
	}

	for _, cs := range doc.Status.ContainerStatuses {
		pt.RestartCount += cs.RestartCount
	}
	for _, cs := range doc.Status.InitContainerStatuses {
		pt.RestartCount += cs.RestartCount
	}
	pt.RestartReason = mostInformativeContainerReason(doc)

	return pt, nil
}

// mostInformativeContainerReason picks the most diagnostic restart or waiting
// reason across a pod's regular and init containers, ignoring benign lifecycle
// reasons such as Completed or ContainerCreating.
func mostInformativeContainerReason(doc podDoc) string {
	best := ""
	bestRank := 0
	consider := func(reason string, bonus int) {
		if benignContainerReasons[reason] {
			return
		}
		rank, ok := containerReasonRank[reason]
		if !ok {
			// Unknown but non-benign reasons are still worth surfacing.
			rank = 10
		}
		rank += bonus
		if rank > bestRank {
			best = reason
			bestRank = rank
		}
	}

	for _, statuses := range [][]containerStatusDoc{doc.Status.ContainerStatuses, doc.Status.InitContainerStatuses} {
		for _, cs := range statuses {
			// A terminated lastState is the strongest signal: it proves the
			// container actually ran and stopped, so it outranks the current
			// state (which may only show a transient waiting reason).
			if cs.LastState.Terminated != nil {
				consider(cs.LastState.Terminated.Reason, 2)
			}
			if cs.State.Terminated != nil {
				consider(cs.State.Terminated.Reason, 1)
			}
			if cs.State.Waiting != nil {
				consider(cs.State.Waiting.Reason, 0)
			}
		}
	}
	return best
}

// PodFlapGracePeriod is how long after the initial rollout completes a pod may
// still be created without being considered a post-rollout replacement. Pods
// created later are usually rescheduled during upgrades or e2e tests and would
// otherwise distort startup latency percentiles.
const PodFlapGracePeriod = 5 * time.Minute

// MarkPostRolloutPods flags pods created after the initial rollout finished as
// flapped, so upgrade- and test-driven replacements do not pollute startup
// timings. When the rollout completion time is unknown (e.g. the run failed
// before version.history was completed) it falls back to flagging pods that
// became ready long after cluster creation.
func MarkPostRolloutPods(pods []PodTiming, initialRolloutEnd *time.Time) {
	for i := range pods {
		if initialRolloutEnd != nil {
			if pods[i].CreationTime.After(initialRolloutEnd.Add(PodFlapGracePeriod)) {
				pods[i].Flapped = true
			}
			continue
		}
		if pods[i].SinceClusterCreationSec != nil && *pods[i].SinceClusterCreationSec > fallbackFlapMaxDuration.Seconds() {
			pods[i].Flapped = true
		}
	}
}

// derivePodComponent resolves the control-plane component a pod belongs to:
// an exact "app" label match, then the longest tracked component prefix of the
// pod name, then the "app" label or pod name as a fallback.
func derivePodComponent(name string, labels map[string]string) string {
	app := labels["app"]
	if isTrackedComponent(app) {
		return app
	}

	var best string
	for _, component := range trackedControlPlaneComponents {
		if name != component && !strings.HasPrefix(name, component+"-") {
			continue
		}
		if len(component) > len(best) {
			best = component
		}
	}
	if best != "" {
		return best
	}

	if app != "" {
		return app
	}
	return name
}

func isTrackedComponent(name string) bool {
	for _, component := range trackedControlPlaneComponents {
		if name == component {
			return true
		}
	}
	return false
}

// secondsSince returns t.Sub(from) in seconds, or nil when the delta is negative.
func secondsSince(from, t time.Time) *float64 {
	if t.Before(from) {
		return nil
	}
	sec := t.Sub(from).Seconds()
	return &sec
}
