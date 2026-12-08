package parser

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// ConditionMilestone represents one lifecycle milestone extracted from a
// HostedCluster or NodePool YAML dump.
type ConditionMilestone struct {
	ResourceKind    string    `json:"resource_kind"` // "HostedCluster" or "NodePool"
	ResourceName    string    `json:"resource_name"`
	Milestone       string    `json:"milestone"`        // Condition type or synthetic milestone (e.g. InitialVersionRollout, ControlPlaneRollout)
	PromMetricName  string    `json:"prom_metric_name"` // Aligned Prometheus metric name for OpenMetrics export
	Status          string    `json:"status"`
	TransitionTime  time.Time `json:"transition_time"`
	DurationSeconds float64   `json:"duration_seconds"`
	FlappedLikely   bool      `json:"flapped_likely"` // True if transition occurred significantly after initial rollout completion
}

// ClusterTiming holds parsed metadata and milestones for one HostedCluster + its NodePools.
type ClusterTiming struct {
	Variant                string               `json:"variant"`
	ClusterName            string               `json:"cluster_name"`
	Platform               string               `json:"platform"`
	Topology               string               `json:"topology"`
	ReleaseVersion         string               `json:"release_version"`
	CreationTime           time.Time            `json:"creation_time"`
	ControlPlaneReadySec   *float64             `json:"control_plane_ready_sec"`
	InitialVersionReadySec *float64             `json:"initial_version_ready_sec"`
	NodePoolReadySec       *float64             `json:"nodepool_ready_sec"`
	Milestones             []ConditionMilestone `json:"milestones"`
}

// Tracked HostedCluster conditions (CNTRLPLANE-4310 & CNTRLPLANE-4851).
var trackedHCConditions = map[string]bool{
	"InfrastructureReady":                   true,
	"IgnitionEndpointAvailable":             true,
	"EtcdAvailable":                         true,
	"KubeAPIServerAvailable":                true,
	"Available":                             true,
	"ExternalDNSReachable":                  true,
	"DataPlaneConnectionAvailable":          true,
	"ControlPlaneConnectionAvailable":       true,
	"ClusterVersionReleaseAccepted":         true,
	"ClusterVersionAvailable":               true,
	"ClusterVersionSucceeding":              true,
	"AWSEndpointServiceAvailable":           true,
	"AWSEndpointAvailable":                  true,
	"AzureInternalLoadBalancerAvailable":    true,
	"AzurePLSCreated":                       true,
	"AzurePrivateLinkServiceAvailable":      true,
	"AzurePrivateEndpointAvailable":         true,
	"AzurePrivateDNSAvailable":              true,
	"GCPEndpointAvailable":                  true,
	"GCPServiceAttachmentAvailable":         true,
	"GCPFirewallRulesReady":                 true,
	"ValidGCPWorkloadIdentity":              true,
	"ValidGCPCredentials":                   true,
	"ValidKubeVirtInfraNetworkMTU":          true,
	"ValidAWSIdentityProvider":              true,
	"ConfigOperatorReconciliationSucceeded": true,
}

// Tracked NodePool conditions.
var trackedNPConditions = map[string]bool{
	"ValidGeneratedPayload":   true,
	"ReachedIgnitionEndpoint": true,
	"AllMachinesReady":        true,
	"AllNodesHealthy":         true,
	"Ready":                   true,
}

// fallbackFlapMaxDuration bounds how long after cluster creation a condition
// may transition when the initial version rollout completion time is unknown
// (typically a run that failed before version.history completed). Later
// transitions are post-test noise and must not masquerade as startup timings.
const fallbackFlapMaxDuration = 45 * time.Minute

type hostedClusterDoc struct {
	Metadata struct {
		Name              string `yaml:"name"`
		Namespace         string `yaml:"namespace"`
		CreationTimestamp string `yaml:"creationTimestamp"`
	} `yaml:"metadata"`
	Spec struct {
		ControllerAvailabilityPolicy string `yaml:"controllerAvailabilityPolicy"`
		Platform                     struct {
			Type string `yaml:"type"`
		} `yaml:"platform"`
	} `yaml:"spec"`
	Status struct {
		Conditions []conditionDoc `yaml:"conditions"`
		Version    struct {
			History []versionHistoryEntry `yaml:"history"`
		} `yaml:"version"`
		ControlPlaneVersion struct {
			History []versionHistoryEntry `yaml:"history"`
		} `yaml:"controlPlaneVersion"`
	} `yaml:"status"`
}

type nodePoolDoc struct {
	Metadata struct {
		Name              string `yaml:"name"`
		Namespace         string `yaml:"namespace"`
		CreationTimestamp string `yaml:"creationTimestamp"`
	} `yaml:"metadata"`
	Spec struct {
		ClusterName string `yaml:"clusterName"`
		Replicas    *int   `yaml:"replicas"`
	} `yaml:"spec"`
	Status struct {
		Conditions []conditionDoc `yaml:"conditions"`
	} `yaml:"status"`
}

type conditionDoc struct {
	Type               string `yaml:"type"`
	Status             string `yaml:"status"`
	Reason             string `yaml:"reason"`
	LastTransitionTime string `yaml:"lastTransitionTime"`
}

type versionHistoryEntry struct {
	State          string `yaml:"state"`
	StartedTime    string `yaml:"startedTime"`
	CompletionTime string `yaml:"completionTime"`
	Version        string `yaml:"version"`
}

var trailingHexSuffixRe = regexp.MustCompile(`-[0-9a-f]{6,12}$`)

// NormalizeVariant strips the random per-run hash suffix from a dump directory name,
// e.g. "public-114c483186" -> "public", "oauth-lb-private-a9258745dd" -> "oauth-lb-private".
func NormalizeVariant(dirName string) string {
	dirName = strings.Trim(dirName, "/")
	if idx := strings.LastIndex(dirName, "/"); idx >= 0 {
		dirName = dirName[idx+1:]
	}
	return trailingHexSuffixRe.ReplaceAllString(dirName, "")
}

// ParseHostedCluster parses a HostedCluster YAML into a ClusterTiming.
func ParseHostedCluster(variant string, raw []byte) (*ClusterTiming, error) {
	var doc hostedClusterDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("unmarshal HostedCluster YAML: %w", err)
	}
	if doc.Metadata.Name == "" || doc.Metadata.CreationTimestamp == "" {
		return nil, fmt.Errorf("HostedCluster missing metadata.name or creationTimestamp")
	}

	created, err := time.Parse(time.RFC3339, doc.Metadata.CreationTimestamp)
	if err != nil {
		return nil, fmt.Errorf("parse creationTimestamp %q: %w", doc.Metadata.CreationTimestamp, err)
	}

	ct := &ClusterTiming{
		Variant:      variant,
		ClusterName:  doc.Metadata.Name,
		Platform:     strings.ToLower(doc.Spec.Platform.Type),
		Topology:     doc.Spec.ControllerAvailabilityPolicy,
		CreationTime: created,
	}

	// Extract initial version rollout from version.history.
	// CVO prepends newer entries to history, so the last Completed entry is the initial installation.
	var initialRolloutEnd *time.Time
	if entry := earliestCompleted(doc.Status.Version.History); entry != nil {
		ct.ReleaseVersion = entry.Version
		if t, err := time.Parse(time.RFC3339, entry.CompletionTime); err == nil && !t.Before(created) {
			sec := t.Sub(created).Seconds()
			ct.InitialVersionReadySec = &sec
			initialRolloutEnd = &t
			ct.Milestones = append(ct.Milestones, ConditionMilestone{
				ResourceKind:    "HostedCluster",
				ResourceName:    doc.Metadata.Name,
				Milestone:       "InitialVersionRollout",
				PromMetricName:  "hypershift_hosted_cluster_transition_seconds",
				Status:          "True",
				TransitionTime:  t,
				DurationSeconds: sec,
			})
		}
	}

	// Extract controlPlaneVersion.history initial completion.
	if entry := earliestCompleted(doc.Status.ControlPlaneVersion.History); entry != nil {
		if ct.ReleaseVersion == "" {
			ct.ReleaseVersion = entry.Version
		}
		if t, err := time.Parse(time.RFC3339, entry.CompletionTime); err == nil && !t.Before(created) {
			sec := t.Sub(created).Seconds()
			ct.ControlPlaneReadySec = &sec
			ct.Milestones = append(ct.Milestones, ConditionMilestone{
				ResourceKind:    "HostedCluster",
				ResourceName:    doc.Metadata.Name,
				Milestone:       "ControlPlaneVersionCompleted",
				PromMetricName:  "hypershift_hosted_cluster_transition_seconds",
				Status:          "True",
				TransitionTime:  t,
				DurationSeconds: sec,
			})
		}
	}

	// Extract tracked status.conditions with Status == "True".
	for _, c := range doc.Status.Conditions {
		if !trackedHCConditions[c.Type] || c.Status != "True" || c.LastTransitionTime == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, c.LastTransitionTime)
		if err != nil {
			continue
		}
		dur := t.Sub(created).Seconds()
		if dur < 0 {
			continue
		}

		// Flag conditions whose lastTransitionTime is > 2 minutes after initial version rollout
		// completed — these likely flapped later during e2e tests (e.g. ExternalDNSReachable or
		// InfrastructureReady after a test mutation). Without a rollout completion time, fall
		// back to a wall-clock bound from creation so late transitions on failed runs are still
		// excluded, except for conditions that describe the rollout baseline itself.
		flapped := false
		switch {
		case initialRolloutEnd != nil:
			flapped = t.After(initialRolloutEnd.Add(2 * time.Minute))
		case !isRolloutBaselineCondition(c.Type):
			flapped = t.After(created.Add(fallbackFlapMaxDuration))
		}

		ct.Milestones = append(ct.Milestones, ConditionMilestone{
			ResourceKind:    "HostedCluster",
			ResourceName:    doc.Metadata.Name,
			Milestone:       c.Type,
			PromMetricName:  "hypershift_hosted_cluster_transition_seconds",
			Status:          c.Status,
			TransitionTime:  t,
			DurationSeconds: dur,
			FlappedLikely:   flapped,
		})
	}

	// Fall back to Available condition if controlPlaneVersion.history was absent.
	if ct.ControlPlaneReadySec == nil {
		for _, m := range ct.Milestones {
			if m.Milestone == "Available" && !m.FlappedLikely {
				v := m.DurationSeconds
				ct.ControlPlaneReadySec = &v
				break
			}
		}
	}

	return ct, nil
}

// ParseNodePool parses a NodePool YAML and appends its milestones to ct.
func ParseNodePool(ct *ClusterTiming, raw []byte) error {
	var doc nodePoolDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("unmarshal NodePool YAML: %w", err)
	}
	if doc.Metadata.Name == "" || doc.Metadata.CreationTimestamp == "" {
		return fmt.Errorf("NodePool missing metadata.name or creationTimestamp")
	}

	created, err := time.Parse(time.RFC3339, doc.Metadata.CreationTimestamp)
	if err != nil {
		return fmt.Errorf("parse NodePool creationTimestamp %q: %w", doc.Metadata.CreationTimestamp, err)
	}

	var initialRolloutEnd *time.Time
	if ct.InitialVersionReadySec != nil {
		t := ct.CreationTime.Add(time.Duration(*ct.InitialVersionReadySec * float64(time.Second)))
		initialRolloutEnd = &t
	}

	for _, c := range doc.Status.Conditions {
		if !trackedNPConditions[c.Type] || c.Status != "True" || c.LastTransitionTime == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, c.LastTransitionTime)
		if err != nil {
			continue
		}
		dur := t.Sub(created).Seconds()
		if dur < 0 {
			continue
		}
		flapped := false
		if initialRolloutEnd != nil && t.After(initialRolloutEnd.Add(5*time.Minute)) {
			flapped = true
		}

		ct.Milestones = append(ct.Milestones, ConditionMilestone{
			ResourceKind:    "NodePool",
			ResourceName:    doc.Metadata.Name,
			Milestone:       c.Type,
			PromMetricName:  "hypershift_nodepools_transition_seconds",
			Status:          c.Status,
			TransitionTime:  t,
			DurationSeconds: dur,
			FlappedLikely:   flapped,
		})

		if c.Type == "Ready" && !flapped {
			if ct.NodePoolReadySec == nil || dur > *ct.NodePoolReadySec {
				v := dur
				ct.NodePoolReadySec = &v
			}
		}
	}

	return nil
}

func earliestCompleted(entries []versionHistoryEntry) *versionHistoryEntry {
	var best *versionHistoryEntry
	var bestTime time.Time
	for i := range entries {
		e := &entries[i]
		if e.State != "Completed" || e.CompletionTime == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, e.CompletionTime)
		if err != nil {
			continue
		}
		if best == nil || t.Before(bestTime) {
			best = e
			bestTime = t
		}
	}
	return best
}

// isRolloutBaselineCondition reports whether a condition describes the initial
// rollout baseline. The missing-rollout fallback never flap-flags these, since
// they are expected to be the last of the startup signals to become True.
func isRolloutBaselineCondition(condType string) bool {
	switch condType {
	case "InitialVersionRollout", "ClusterVersionAvailable", "Available":
		return true
	}
	return false
}
