package parser

import (
	"slices"
	"strings"
	"testing"
)

func TestNormalizeVariant(t *testing.T) {
	cases := map[string]string{
		"pr-logs/.../dump/artifacts/public-114c483186/": "public",
		"oauth-lb-private-a9258745dd":                   "oauth-lb-private",
		"etcd-sharded-114c483186/":                      "etcd-sharded",
		"karpenter-upgrade-114c483186":                  "karpenter-upgrade",
		"plain-variant":                                 "plain-variant",
	}
	for in, want := range cases {
		if got := NormalizeVariant(in); got != want {
			t.Errorf("NormalizeVariant(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseHostedClusterAndNodePool(t *testing.T) {
	hcYAML := []byte(`
metadata:
  name: public-a9258745dd
  namespace: clusters
  creationTimestamp: "2026-12-02T15:24:28Z"
spec:
  controllerAvailabilityPolicy: SingleReplica
  platform:
    type: Azure
status:
  conditions:
  - type: InfrastructureReady
    status: "True"
    lastTransitionTime: "2026-12-02T15:25:48Z"
  - type: EtcdAvailable
    status: "True"
    lastTransitionTime: "2026-12-02T15:26:21Z"
  - type: Available
    status: "True"
    lastTransitionTime: "2026-12-02T15:32:41Z"
  - type: ExternalDNSReachable
    status: "True"
    lastTransitionTime: "2026-12-02T15:51:49Z"
  - type: ClusterVersionAvailable
    status: "True"
    lastTransitionTime: "2026-12-02T15:37:46Z"
  version:
    history:
    - state: Completed
      startedTime: "2026-12-02T16:00:00Z"
      completionTime: "2026-12-02T16:15:00Z"
      version: "5.2.1"
    - state: Completed
      startedTime: "2026-12-02T15:29:46Z"
      completionTime: "2026-12-02T15:37:46Z"
      version: "5.2.0"
  controlPlaneVersion:
    history:
    - state: Completed
      startedTime: "2026-12-02T15:24:32Z"
      completionTime: "2026-12-02T15:34:02Z"
      version: "5.2.0"
`)

	npYAML := []byte(`
metadata:
  name: public-a9258745dd
  namespace: clusters
  creationTimestamp: "2026-12-02T15:24:28Z"
spec:
  clusterName: public-a9258745dd
  replicas: 2
status:
  conditions:
  - type: ReachedIgnitionEndpoint
    status: "True"
    lastTransitionTime: "2026-12-02T15:29:05Z"
  - type: AllMachinesReady
    status: "True"
    lastTransitionTime: "2026-12-02T15:34:21Z"
  - type: Ready
    status: "True"
    lastTransitionTime: "2026-12-02T15:34:21Z"
`)

	ct, err := ParseHostedCluster("public", hcYAML)
	if err != nil {
		t.Fatalf("ParseHostedCluster failed: %v", err)
	}
	if ct.Platform != "azure" {
		t.Errorf("platform = %q, want azure", ct.Platform)
	}
	if ct.ReleaseVersion != "5.2.0" {
		t.Errorf("releaseVersion = %q, want 5.2.0 (earliest completed)", ct.ReleaseVersion)
	}
	if ct.InitialVersionReadySec == nil || *ct.InitialVersionReadySec != 798 {
		t.Fatalf("initialVersionReadySec = %v, want 798", ct.InitialVersionReadySec)
	}
	if ct.ControlPlaneReadySec == nil || *ct.ControlPlaneReadySec != 574 {
		t.Fatalf("controlPlaneReadySec = %v, want 574", ct.ControlPlaneReadySec)
	}

	if err := ParseNodePool(ct, npYAML); err != nil {
		t.Fatalf("ParseNodePool failed: %v", err)
	}
	if ct.NodePoolReadySec == nil || *ct.NodePoolReadySec != 593 {
		t.Fatalf("nodePoolReadySec = %v, want 593", ct.NodePoolReadySec)
	}

	var foundFlappedDNS bool
	for _, m := range ct.Milestones {
		if m.Milestone == "ExternalDNSReachable" {
			foundFlappedDNS = m.FlappedLikely
		}
	}
	if !foundFlappedDNS {
		t.Errorf("expected ExternalDNSReachable (transitioned 14m after rollout) to be flagged flapped_likely=true")
	}
}

func float64Ptr(v float64) *float64 { return &v }

func durationsFor(milestones []ConditionMilestone, name string) []float64 {
	var durations []float64
	for _, m := range milestones {
		if m.Milestone == name {
			durations = append(durations, m.DurationSeconds)
		}
	}
	return durations
}

func hasMilestone(milestones []ConditionMilestone, name string) bool {
	return len(durationsFor(milestones, name)) > 0
}

func requireSeconds(t *testing.T, label string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %v", label, want)
	}
	if *got != want {
		t.Errorf("%s = %v, want %v", label, *got, want)
	}
}

func requireNilSeconds(t *testing.T, label string, got *float64) {
	t.Helper()
	if got != nil {
		t.Errorf("%s = %v, want nil", label, *got)
	}
}

// TestParseHostedClusterRecordsPlatformMilestones covers platform-specific
// endpoint conditions and the control-plane readiness source of truth.
func TestParseHostedClusterRecordsPlatformMilestones(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                       string
		variant                    string
		raw                        []byte
		wantPlatform               string
		wantTopology               string
		wantReleaseVersion         string
		wantInitialVersionReadySec float64
		wantControlPlaneReadySec   float64
		wantControlPlaneMilestone  bool
		wantMilestoneSeconds       map[string]float64
	}{
		{
			name:    "When an AWS HostedCluster has all AWS endpoint conditions and no controlPlaneVersion history, it should record each condition and fall back to Available for control plane readiness",
			variant: "public",
			raw: []byte(`
metadata:
  name: aws-public
  namespace: clusters
  creationTimestamp: "2026-12-02T10:00:00Z"
spec:
  controllerAvailabilityPolicy: HighlyAvailable
  platform:
    type: AWS
status:
  conditions:
  - type: AWSEndpointServiceAvailable
    status: "True"
    lastTransitionTime: "2026-12-02T10:08:00Z"
  - type: AWSEndpointAvailable
    status: "True"
    lastTransitionTime: "2026-12-02T10:09:00Z"
  - type: ValidAWSIdentityProvider
    status: "True"
    lastTransitionTime: "2026-12-02T10:05:00Z"
  - type: Available
    status: "True"
    lastTransitionTime: "2026-12-02T10:11:00Z"
  version:
    history:
    - state: Completed
      startedTime: "2026-12-02T10:00:00Z"
      completionTime: "2026-12-02T10:10:00Z"
      version: "4.19.0"
`),
			wantPlatform:               "aws",
			wantTopology:               "HighlyAvailable",
			wantReleaseVersion:         "4.19.0",
			wantInitialVersionReadySec: 600,
			wantControlPlaneReadySec:   660,
			wantControlPlaneMilestone:  false,
			wantMilestoneSeconds: map[string]float64{
				"AWSEndpointServiceAvailable": 480,
				"AWSEndpointAvailable":        540,
				"ValidAWSIdentityProvider":    300,
				"Available":                   660,
			},
		},
		{
			name:    "When a private Azure HostedCluster has every Azure endpoint condition, it should record each private-link milestone",
			variant: "oauth-lb-private",
			raw: []byte(`
metadata:
  name: azure-private
  namespace: clusters
  creationTimestamp: "2026-12-02T10:00:00Z"
spec:
  controllerAvailabilityPolicy: SingleReplica
  platform:
    type: Azure
status:
  conditions:
  - type: AzureInternalLoadBalancerAvailable
    status: "True"
    lastTransitionTime: "2026-12-02T10:06:00Z"
  - type: AzurePLSCreated
    status: "True"
    lastTransitionTime: "2026-12-02T10:07:00Z"
  - type: AzurePrivateLinkServiceAvailable
    status: "True"
    lastTransitionTime: "2026-12-02T10:07:30Z"
  - type: AzurePrivateEndpointAvailable
    status: "True"
    lastTransitionTime: "2026-12-02T10:09:00Z"
  - type: AzurePrivateDNSAvailable
    status: "True"
    lastTransitionTime: "2026-12-02T10:13:00Z"
  version:
    history:
    - state: Completed
      startedTime: "2026-12-02T10:00:00Z"
      completionTime: "2026-12-02T10:12:00Z"
      version: "4.20.0"
  controlPlaneVersion:
    history:
    - state: Completed
      startedTime: "2026-12-02T10:00:00Z"
      completionTime: "2026-12-02T10:10:00Z"
      version: "4.20.0"
`),
			wantPlatform:               "azure",
			wantTopology:               "SingleReplica",
			wantReleaseVersion:         "4.20.0",
			wantInitialVersionReadySec: 720,
			wantControlPlaneReadySec:   600,
			wantControlPlaneMilestone:  true,
			wantMilestoneSeconds: map[string]float64{
				"AzureInternalLoadBalancerAvailable": 360,
				"AzurePLSCreated":                    420,
				"AzurePrivateLinkServiceAvailable":   450,
				"AzurePrivateEndpointAvailable":      540,
				"AzurePrivateDNSAvailable":           780,
			},
		},
		{
			name:    "When a GCP HostedCluster has every GCP endpoint, firewall, and credential condition, it should record each GCP milestone",
			variant: "public",
			raw: []byte(`
metadata:
  name: gcp-public-a73961cb7b
  namespace: clusters
  creationTimestamp: "2026-12-02T10:00:00Z"
spec:
  controllerAvailabilityPolicy: HighlyAvailable
  platform:
    type: GCP
status:
  conditions:
  - type: InfrastructureReady
    status: "True"
    lastTransitionTime: "2026-12-02T10:04:00Z"
  - type: GCPEndpointAvailable
    status: "True"
    lastTransitionTime: "2026-12-02T10:05:00Z"
  - type: GCPServiceAttachmentAvailable
    status: "True"
    lastTransitionTime: "2026-12-02T10:06:00Z"
  - type: GCPFirewallRulesReady
    status: "True"
    lastTransitionTime: "2026-12-02T10:07:00Z"
  - type: ValidGCPWorkloadIdentity
    status: "True"
    lastTransitionTime: "2026-12-02T10:03:00Z"
  - type: ValidGCPCredentials
    status: "True"
    lastTransitionTime: "2026-12-02T10:02:30Z"
  - type: Available
    status: "True"
    lastTransitionTime: "2026-12-02T10:09:30Z"
  version:
    history:
    - state: Completed
      startedTime: "2026-12-02T10:00:00Z"
      completionTime: "2026-12-02T10:10:00Z"
      version: "4.21.0"
`),
			wantPlatform:               "gcp",
			wantTopology:               "HighlyAvailable",
			wantReleaseVersion:         "4.21.0",
			wantInitialVersionReadySec: 600,
			wantControlPlaneReadySec:   570,
			wantControlPlaneMilestone:  false,
			wantMilestoneSeconds: map[string]float64{
				"InfrastructureReady":           240,
				"GCPEndpointAvailable":          300,
				"GCPServiceAttachmentAvailable": 360,
				"GCPFirewallRulesReady":         420,
				"ValidGCPWorkloadIdentity":      180,
				"ValidGCPCredentials":           150,
				"Available":                     570,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ct, err := ParseHostedCluster(tt.variant, tt.raw)
			if err != nil {
				t.Fatalf("ParseHostedCluster() error = %v, want nil", err)
			}

			if ct.Platform != tt.wantPlatform {
				t.Errorf("platform = %q, want %q", ct.Platform, tt.wantPlatform)
			}
			if ct.Topology != tt.wantTopology {
				t.Errorf("topology = %q, want %q", ct.Topology, tt.wantTopology)
			}
			if ct.ReleaseVersion != tt.wantReleaseVersion {
				t.Errorf("releaseVersion = %q, want %q", ct.ReleaseVersion, tt.wantReleaseVersion)
			}
			requireSeconds(t, "initialVersionReadySec", ct.InitialVersionReadySec, tt.wantInitialVersionReadySec)
			requireSeconds(t, "controlPlaneReadySec", ct.ControlPlaneReadySec, tt.wantControlPlaneReadySec)

			if got := hasMilestone(ct.Milestones, "ControlPlaneVersionCompleted"); got != tt.wantControlPlaneMilestone {
				t.Errorf("has ControlPlaneVersionCompleted milestone = %v, want %v", got, tt.wantControlPlaneMilestone)
			}

			for name, want := range tt.wantMilestoneSeconds {
				got := durationsFor(ct.Milestones, name)
				if len(got) != 1 {
					t.Fatalf("milestone %q appeared %d times, want 1", name, len(got))
				}
				if got[0] != want {
					t.Errorf("milestone %q duration = %v, want %v", name, got[0], want)
				}
			}

			for _, m := range ct.Milestones {
				if m.FlappedLikely {
					t.Errorf("milestone %q unexpectedly flagged flapped_likely=true", m.Milestone)
				}
			}
		})
	}
}

// TestParseKubeVirtHostedClusterAndNodePool verifies KubeVirt platform
// detection plus the KubeVirt-specific NodePool readiness conditions.
func TestParseKubeVirtHostedClusterAndNodePool(t *testing.T) {
	t.Parallel()

	hcYAML := []byte(`
metadata:
  name: kubevirt-936867c5e1a429184fd5
  namespace: clusters
  creationTimestamp: "2026-12-02T10:00:00Z"
spec:
  controllerAvailabilityPolicy: HighlyAvailable
  platform:
    type: KubeVirt
status:
  conditions:
  - type: ValidKubeVirtInfraNetworkMTU
    status: "True"
    lastTransitionTime: "2026-12-02T10:06:00Z"
  - type: Available
    status: "True"
    lastTransitionTime: "2026-12-02T10:09:00Z"
  version:
    history:
    - state: Completed
      startedTime: "2026-12-02T10:00:00Z"
      completionTime: "2026-12-02T10:10:00Z"
      version: "4.21.0"
`)

	npYAML := []byte(`
metadata:
  name: kubevirt-936867c5e1a429184fd5
  namespace: clusters
  creationTimestamp: "2026-12-02T10:00:00Z"
spec:
  clusterName: kubevirt-936867c5e1a429184fd5
  replicas: 2
status:
  conditions:
  - type: AllMachinesReady
    status: "True"
    lastTransitionTime: "2026-12-02T10:08:00Z"
  - type: AllNodesHealthy
    status: "True"
    lastTransitionTime: "2026-12-02T10:09:30Z"
  - type: Ready
    status: "True"
    lastTransitionTime: "2026-12-02T10:10:00Z"
`)

	ct, err := ParseHostedCluster("public", hcYAML)
	if err != nil {
		t.Fatalf("ParseHostedCluster failed: %v", err)
	}
	if ct.Platform != "kubevirt" {
		t.Errorf("platform = %q, want kubevirt", ct.Platform)
	}
	requireSeconds(t, "initialVersionReadySec", ct.InitialVersionReadySec, 600)
	requireSeconds(t, "controlPlaneReadySec", ct.ControlPlaneReadySec, 540)
	if got := durationsFor(ct.Milestones, "ValidKubeVirtInfraNetworkMTU"); len(got) != 1 || got[0] != 360 {
		t.Errorf("ValidKubeVirtInfraNetworkMTU durations = %v, want [360]", got)
	}

	if err := ParseNodePool(ct, npYAML); err != nil {
		t.Fatalf("ParseNodePool failed: %v", err)
	}
	requireSeconds(t, "nodePoolReadySec", ct.NodePoolReadySec, 600)
	for name, want := range map[string]float64{
		"AllMachinesReady": 480,
		"AllNodesHealthy":  570,
		"Ready":            600,
	} {
		got := durationsFor(ct.Milestones, name)
		if len(got) != 1 || got[0] != want {
			t.Errorf("NodePool milestone %q durations = %v, want [%v]", name, got, want)
		}
	}
}

// TestParseHostedClusterSelectsEarliestCompletedVersion verifies that upgrade
// history does not skew the initial rollout measurement.
func TestParseHostedClusterSelectsEarliestCompletedVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                     string
		raw                      []byte
		wantReleaseVersion       string
		wantInitialVersionSec    float64
		wantControlPlaneReadySec *float64
	}{
		{
			name: "When version history contains multiple Completed entries and a Partial entry, it should select the earliest Completed completion",
			raw: []byte(`
metadata:
  name: upgrade-cluster
  namespace: clusters
  creationTimestamp: "2026-12-02T10:00:00Z"
status:
  version:
    history:
    - state: Completed
      startedTime: "2026-12-02T10:20:00Z"
      completionTime: "2026-12-02T10:25:00Z"
      version: "4.20.0"
    - state: Partial
      startedTime: "2026-12-02T10:16:00Z"
      version: "4.20.1"
    - state: Completed
      startedTime: "2026-12-02T10:05:00Z"
      completionTime: "2026-12-02T10:10:00Z"
      version: "4.19.1"
    - state: Completed
      startedTime: "2026-12-02T10:10:00Z"
      completionTime: "2026-12-02T10:15:00Z"
      version: "4.19.2"
`),
			wantReleaseVersion:       "4.19.1",
			wantInitialVersionSec:    600,
			wantControlPlaneReadySec: nil,
		},
		{
			name: "When controlPlaneVersion history contains only Partial entries, it should leave control plane readiness unset rather than use an incomplete entry",
			raw: []byte(`
metadata:
  name: partial-control-plane
  namespace: clusters
  creationTimestamp: "2026-12-02T10:00:00Z"
status:
  version:
    history:
    - state: Completed
      startedTime: "2026-12-02T10:00:00Z"
      completionTime: "2026-12-02T10:10:00Z"
      version: "4.19.1"
  controlPlaneVersion:
    history:
    - state: Partial
      startedTime: "2026-12-02T10:11:00Z"
      version: "4.19.2"
`),
			wantReleaseVersion:       "4.19.1",
			wantInitialVersionSec:    600,
			wantControlPlaneReadySec: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ct, err := ParseHostedCluster("upgrade", tt.raw)
			if err != nil {
				t.Fatalf("ParseHostedCluster() error = %v, want nil", err)
			}

			if ct.ReleaseVersion != tt.wantReleaseVersion {
				t.Errorf("releaseVersion = %q, want %q", ct.ReleaseVersion, tt.wantReleaseVersion)
			}
			requireSeconds(t, "initialVersionReadySec", ct.InitialVersionReadySec, tt.wantInitialVersionSec)
			if tt.wantControlPlaneReadySec == nil {
				requireNilSeconds(t, "controlPlaneReadySec", ct.ControlPlaneReadySec)
			} else {
				requireSeconds(t, "controlPlaneReadySec", ct.ControlPlaneReadySec, *tt.wantControlPlaneReadySec)
			}

			if want := 1; len(ct.Milestones) != want {
				t.Errorf("milestone count = %d, want %d (only the initial rollout)", len(ct.Milestones), want)
			}
			if !hasMilestone(ct.Milestones, "InitialVersionRollout") {
				t.Errorf("missing InitialVersionRollout milestone")
			}
		})
	}
}

// TestParseHostedClusterSkipsIgnoredConditions verifies the conditions that
// must not produce milestones.
func TestParseHostedClusterSkipsIgnoredConditions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		raw            []byte
		wantMilestones []string
		wantFlapped    []string
		wantReadyCP    *float64
	}{
		{
			name: "When a tracked condition has status False, it should be skipped",
			raw: []byte(`
metadata:
  name: status-false
  creationTimestamp: "2026-12-02T10:00:00Z"
status:
  conditions:
  - type: EtcdAvailable
    status: "False"
    lastTransitionTime: "2026-12-02T10:05:00Z"
`),
		},
		{
			name: "When a condition type is not tracked, it should be skipped",
			raw: []byte(`
metadata:
  name: untracked
  creationTimestamp: "2026-12-02T10:00:00Z"
status:
  conditions:
  - type: SomeUntrackedCondition
    status: "True"
    lastTransitionTime: "2026-12-02T10:05:00Z"
`),
		},
		{
			name: "When a condition transitioned before the HostedCluster was created, it should be skipped as clock skew",
			raw: []byte(`
metadata:
  name: clock-skew
  creationTimestamp: "2026-12-02T10:00:00Z"
status:
  conditions:
  - type: EtcdAvailable
    status: "True"
    lastTransitionTime: "2026-12-02T09:59:00Z"
`),
		},
		{
			name: "When a condition has no lastTransitionTime, it should be skipped",
			raw: []byte(`
metadata:
  name: missing-transition-time
  creationTimestamp: "2026-12-02T10:00:00Z"
status:
  conditions:
  - type: EtcdAvailable
    status: "True"
`),
		},
		{
			name: "When a condition has an unparseable lastTransitionTime, it should be skipped",
			raw: []byte(`
metadata:
  name: bad-transition-time
  creationTimestamp: "2026-12-02T10:00:00Z"
status:
  conditions:
  - type: EtcdAvailable
    status: "True"
    lastTransitionTime: "yesterday"
`),
		},
		{
			name: "When controlPlaneVersion history is empty and Available flapped after rollout, it should not use the flapped Available condition as the control plane fallback",
			raw: []byte(`
metadata:
  name: flapped-available
  creationTimestamp: "2026-12-02T10:00:00Z"
status:
  conditions:
  - type: Available
    status: "True"
    lastTransitionTime: "2026-12-02T10:20:00Z"
  version:
    history:
    - state: Completed
      startedTime: "2026-12-02T10:00:00Z"
      completionTime: "2026-12-02T10:10:00Z"
      version: "4.19.0"
`),
			wantMilestones: []string{"InitialVersionRollout", "Available"},
			wantFlapped:    []string{"Available"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ct, err := ParseHostedCluster("edges", tt.raw)
			if err != nil {
				t.Fatalf("ParseHostedCluster() error = %v, want nil", err)
			}

			if len(ct.Milestones) != len(tt.wantMilestones) {
				t.Fatalf("milestone count = %d (%v), want %d (%v)", len(ct.Milestones), milestoneNames(ct.Milestones), len(tt.wantMilestones), tt.wantMilestones)
			}
			got := map[string]int{}
			for _, m := range ct.Milestones {
				got[m.Milestone]++
			}
			for _, want := range tt.wantMilestones {
				if got[want] != 1 {
					t.Errorf("milestone %q appeared %d times, want 1", want, got[want])
				}
			}

			for _, m := range ct.Milestones {
				wantFlapped := slices.Contains(tt.wantFlapped, m.Milestone)
				if m.FlappedLikely != wantFlapped {
					t.Errorf("milestone %q flapped_likely = %v, want %v", m.Milestone, m.FlappedLikely, wantFlapped)
				}
			}

			requireNilSeconds(t, "controlPlaneReadySec", ct.ControlPlaneReadySec)
		})
	}
}

// TestParseHostedClusterFallbackFlapGuard verifies that runs without a
// completed initial rollout still exclude late post-test transitions, while
// leaving baseline rollout conditions untouched.
func TestParseHostedClusterFallbackFlapGuard(t *testing.T) {
	t.Parallel()

	const hdr = `
metadata:
  name: fallback-flap
  creationTimestamp: "2026-12-02T10:00:00Z"
status:
`

	tests := []struct {
		name        string
		raw         string
		wantFlapped map[string]bool
		wantCPReady *float64
	}{
		{
			name: "no version history flags transitions later than 45 minutes except rollout baseline conditions",
			raw: hdr + `  conditions:
  - type: InfrastructureReady
    status: "True"
    lastTransitionTime: "2026-12-02T10:20:00Z"
  - type: KubeAPIServerAvailable
    status: "True"
    lastTransitionTime: "2026-12-02T10:45:00Z"
  - type: EtcdAvailable
    status: "True"
    lastTransitionTime: "2026-12-02T10:50:00Z"
  - type: ExternalDNSReachable
    status: "True"
    lastTransitionTime: "2026-12-02T10:46:00Z"
  - type: ClusterVersionAvailable
    status: "True"
    lastTransitionTime: "2026-12-02T10:50:00Z"
  - type: Available
    status: "True"
    lastTransitionTime: "2026-12-02T10:50:00Z"
`,
			wantFlapped: map[string]bool{
				"InfrastructureReady":     false,
				"KubeAPIServerAvailable":  false,
				"EtcdAvailable":           true,
				"ExternalDNSReachable":    true,
				"ClusterVersionAvailable": false,
				"Available":               false,
			},
			wantCPReady: float64Ptr(3000),
		},
		{
			name: "incomplete version history still applies the fallback",
			raw: hdr + `  conditions:
  - type: EtcdAvailable
    status: "True"
    lastTransitionTime: "2026-12-02T10:50:00Z"
  version:
    history:
    - state: Partial
      startedTime: "2026-12-02T10:00:00Z"
      completionTime: "2026-12-02T10:10:00Z"
      version: "4.19.0"
`,
			wantFlapped: map[string]bool{
				"EtcdAvailable": true,
			},
			wantCPReady: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ct, err := ParseHostedCluster("fallback", []byte(tt.raw))
			if err != nil {
				t.Fatalf("ParseHostedCluster() error = %v, want nil", err)
			}
			if ct.InitialVersionReadySec != nil {
				t.Errorf("initialVersionReadySec = %v, want nil", *ct.InitialVersionReadySec)
			}

			seen := map[string]bool{}
			for _, m := range ct.Milestones {
				seen[m.Milestone] = true
				wantFlapped, ok := tt.wantFlapped[m.Milestone]
				if !ok {
					t.Errorf("unexpected milestone %q", m.Milestone)
					continue
				}
				if m.FlappedLikely != wantFlapped {
					t.Errorf("milestone %q flapped_likely = %v, want %v", m.Milestone, m.FlappedLikely, wantFlapped)
				}
			}
			for name := range tt.wantFlapped {
				if !seen[name] {
					t.Errorf("milestone %q missing", name)
				}
			}

			requireOptionalSeconds(t, "controlPlaneReadySec", ct.ControlPlaneReadySec, tt.wantCPReady)
		})
	}
}

func milestoneNames(milestones []ConditionMilestone) []string {
	names := make([]string, 0, len(milestones))
	for _, m := range milestones {
		names = append(names, m.Milestone)
	}
	return names
}

func TestParseHostedClusterErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     []byte
		wantErr string
	}{
		{
			name:    "When the YAML is malformed, it should return an unmarshal error",
			raw:     []byte("metadata: [unterminated\n"),
			wantErr: "unmarshal HostedCluster YAML",
		},
		{
			name: "When metadata.name is missing, it should return an error",
			raw: []byte(`
metadata:
  creationTimestamp: "2026-12-02T10:00:00Z"
`),
			wantErr: "missing metadata.name or creationTimestamp",
		},
		{
			name: "When metadata.creationTimestamp is missing, it should return an error",
			raw: []byte(`
metadata:
  name: no-creation-time
`),
			wantErr: "missing metadata.name or creationTimestamp",
		},
		{
			name: "When metadata.creationTimestamp is not RFC3339, it should return an error",
			raw: []byte(`
metadata:
  name: bad-creation-time
  creationTimestamp: "2026-12-02 10:00:00"
`),
			wantErr: "parse creationTimestamp",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ct, err := ParseHostedCluster("invalid", tt.raw)
			if err == nil {
				t.Fatalf("ParseHostedCluster() = %+v, want error containing %q", ct, tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tt.wantErr)
			}
			if ct != nil {
				t.Errorf("ParseHostedCluster() = %+v, want nil on error", ct)
			}
		})
	}
}

// nodePoolTestHostedCluster provides the rollout timing that NodePool flap
// detection is measured against: created at 10:00, initial rollout at 10:10,
// so the NodePool flap window closes at 10:15.
func nodePoolTestHostedCluster(t *testing.T) *ClusterTiming {
	t.Helper()

	ct, err := ParseHostedCluster("nodepool-test", []byte(`
metadata:
  name: cluster
  namespace: clusters
  creationTimestamp: "2026-12-02T10:00:00Z"
spec:
  platform:
    type: AWS
status:
  version:
    history:
    - state: Completed
      startedTime: "2026-12-02T10:00:00Z"
      completionTime: "2026-12-02T10:10:00Z"
      version: "4.19.0"
`))
	if err != nil {
		t.Fatalf("ParseHostedCluster() error = %v, want nil", err)
	}
	requireSeconds(t, "initialVersionReadySec", ct.InitialVersionReadySec, 600)
	return ct
}

func TestParseNodePoolReadyDurations(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                string
		raw                 []byte
		wantReadySec        *float64
		wantCleanReadySec   []float64
		wantFlappedReadySec []float64
	}{
		{
			name: "When a NodePool becomes Ready within the rollout window, it should record the Ready duration",
			raw: []byte(`
metadata:
  name: np-in-window
  namespace: clusters
  creationTimestamp: "2026-12-02T10:00:00Z"
status:
  conditions:
  - type: Ready
    status: "True"
    lastTransitionTime: "2026-12-02T10:12:00Z"
`),
			wantReadySec:        float64Ptr(720),
			wantCleanReadySec:   []float64{720},
			wantFlappedReadySec: nil,
		},
		{
			name: "When a NodePool Ready transition is exactly five minutes after rollout completion, it should not be flagged as flapped",
			raw: []byte(`
metadata:
  name: np-boundary
  namespace: clusters
  creationTimestamp: "2026-12-02T10:00:00Z"
status:
  conditions:
  - type: Ready
    status: "True"
    lastTransitionTime: "2026-12-02T10:15:00Z"
`),
			wantReadySec:        float64Ptr(900),
			wantCleanReadySec:   []float64{900},
			wantFlappedReadySec: nil,
		},
		{
			name: "When the only NodePool Ready transition is more than five minutes after rollout, it should flag it flapped and leave readiness unset",
			raw: []byte(`
metadata:
  name: np-flapped
  namespace: clusters
  creationTimestamp: "2026-12-02T10:00:00Z"
status:
  conditions:
  - type: Ready
    status: "True"
    lastTransitionTime: "2026-12-02T10:20:00Z"
`),
			wantReadySec:        nil,
			wantCleanReadySec:   nil,
			wantFlappedReadySec: []float64{1200},
		},
		{
			name: "When a NodePool flaps after already becoming Ready, it should keep the clean Ready duration and exclude the flapped transition",
			raw: []byte(`
metadata:
  name: np-late-flap
  namespace: clusters
  creationTimestamp: "2026-12-02T10:00:00Z"
status:
  conditions:
  - type: Ready
    status: "True"
    lastTransitionTime: "2026-12-02T10:12:00Z"
  - type: Ready
    status: "True"
    lastTransitionTime: "2026-12-02T10:25:00Z"
`),
			wantReadySec:        float64Ptr(720),
			wantCleanReadySec:   []float64{720},
			wantFlappedReadySec: []float64{1500},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ct := nodePoolTestHostedCluster(t)
			if err := ParseNodePool(ct, tt.raw); err != nil {
				t.Fatalf("ParseNodePool() error = %v, want nil", err)
			}

			if tt.wantReadySec == nil {
				requireNilSeconds(t, "nodePoolReadySec", ct.NodePoolReadySec)
			} else {
				requireSeconds(t, "nodePoolReadySec", ct.NodePoolReadySec, *tt.wantReadySec)
			}

			var clean, flapped []float64
			for _, m := range ct.Milestones {
				if m.Milestone != "Ready" {
					continue
				}
				if m.FlappedLikely {
					flapped = append(flapped, m.DurationSeconds)
				} else {
					clean = append(clean, m.DurationSeconds)
				}
			}
			if len(clean) != len(tt.wantCleanReadySec) || len(flapped) != len(tt.wantFlappedReadySec) {
				t.Fatalf("Ready milestones: clean %v, flapped %v; want clean %v, flapped %v",
					clean, flapped, tt.wantCleanReadySec, tt.wantFlappedReadySec)
			}
			for _, want := range tt.wantCleanReadySec {
				if !slices.Contains(clean, want) {
					t.Errorf("clean Ready durations = %v, want to contain %v", clean, want)
				}
			}
			for _, want := range tt.wantFlappedReadySec {
				if !slices.Contains(flapped, want) {
					t.Errorf("flapped Ready durations = %v, want to contain %v", flapped, want)
				}
			}
		})
	}
}

func TestParseNodePoolReportsSlowestReadyAcrossNodePools(t *testing.T) {
	t.Parallel()

	npFast := []byte(`
metadata:
  name: np-fast
  namespace: clusters
  creationTimestamp: "2026-12-02T10:00:00Z"
status:
  conditions:
  - type: Ready
    status: "True"
    lastTransitionTime: "2026-12-02T10:12:00Z"
`)
	npSlow := []byte(`
metadata:
  name: np-slow
  namespace: clusters
  creationTimestamp: "2026-12-02T10:01:00Z"
status:
  conditions:
  - type: Ready
    status: "True"
    lastTransitionTime: "2026-12-02T10:14:00Z"
`)

	tests := []struct {
		name string
		raws [][]byte
	}{
		{
			name: "When the slowest NodePool is parsed last, it should report the slowest non-flapped Ready duration",
			raws: [][]byte{npFast, npSlow},
		},
		{
			name: "When the slowest NodePool is parsed first, it should report the slowest non-flapped Ready duration",
			raws: [][]byte{npSlow, npFast},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ct := nodePoolTestHostedCluster(t)
			for _, raw := range tt.raws {
				if err := ParseNodePool(ct, raw); err != nil {
					t.Fatalf("ParseNodePool() error = %v, want nil", err)
				}
			}

			requireSeconds(t, "nodePoolReadySec", ct.NodePoolReadySec, 780)

			ready := durationsFor(ct.Milestones, "Ready")
			if len(ready) != 2 {
				t.Fatalf("Ready milestones = %v, want 2 entries", ready)
			}
			for _, want := range []float64{720, 780} {
				if !slices.Contains(ready, want) {
					t.Errorf("Ready durations = %v, want to contain %v", ready, want)
				}
			}
			for _, m := range ct.Milestones {
				if m.FlappedLikely {
					t.Errorf("milestone %q for %q unexpectedly flagged flapped_likely=true", m.Milestone, m.ResourceName)
				}
			}
		})
	}
}

func TestParseNodePoolErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     []byte
		wantErr string
	}{
		{
			name:    "When the YAML is malformed, it should return an unmarshal error",
			raw:     []byte("metadata: [unterminated\n"),
			wantErr: "unmarshal NodePool YAML",
		},
		{
			name: "When metadata.name is missing, it should return an error",
			raw: []byte(`
metadata:
  creationTimestamp: "2026-12-02T10:00:00Z"
`),
			wantErr: "NodePool missing metadata.name or creationTimestamp",
		},
		{
			name: "When metadata.creationTimestamp is missing, it should return an error",
			raw: []byte(`
metadata:
  name: no-creation-time
`),
			wantErr: "NodePool missing metadata.name or creationTimestamp",
		},
		{
			name: "When metadata.creationTimestamp is not RFC3339, it should return an error",
			raw: []byte(`
metadata:
  name: bad-creation-time
  creationTimestamp: "2026-12-02 10:00:00"
`),
			wantErr: "parse NodePool creationTimestamp",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ct := nodePoolTestHostedCluster(t)
			err := ParseNodePool(ct, tt.raw)
			if err == nil {
				t.Fatalf("ParseNodePool() = nil, want error containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tt.wantErr)
			}
		})
	}
}
