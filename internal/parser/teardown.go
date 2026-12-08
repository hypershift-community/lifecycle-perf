package parser

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// TeardownTiming captures one HostedCluster's deletion timings as observed in a
// teardown job's destroy-guests/build-log.txt.
type TeardownTiming struct {
	Variant         string    `json:"variant"`
	ClusterName     string    `json:"cluster_name"`
	Platform        string    `json:"platform"`
	StartedAt       time.Time `json:"started_at"`
	HCDestroySec    *float64  `json:"hc_destroy_sec"`    // Start -> infrastructure cleanup begins.
	InfraDestroySec *float64  `json:"infra_destroy_sec"` // Infrastructure cleanup begins -> completion.
	TotalDestroySec *float64  `json:"total_destroy_sec"` // Start -> completion.
	Succeeded       bool      `json:"succeeded"`
}

// Messages emitted by `hypershift destroy cluster` that mark teardown phases.
const (
	msgDeletingHostedCluster     = "Deleting hosted cluster"
	msgMarkingCloudCleanup       = "Marking cleanup of cloud resources for hosted cluster"
	msgFoundHostedCluster        = "Found hosted cluster"
	msgDestroyingInfrastructure  = "Destroying infrastructure"
	msgDeletedRoleAssignment     = "Deleted role assignment"
	msgDeletingMainResourceGroup = "Deleting main resource group"
	msgCleanedUpRoleAssignments  = "Successfully cleaned up all role assignments"
	msgDestroyedCluster          = "Successfully destroyed cluster and infrastructure"
	msgFinalizedHostedCluster    = "Finalized hosted cluster"
)

// destroyLogLine is the subset of a structured `hypershift destroy cluster` log
// line needed to reconstruct teardown timings.
type destroyLogLine struct {
	Ts            json.RawMessage `json:"ts"`
	Msg           string          `json:"msg"`
	Namespace     string          `json:"namespace"`
	Name          string          `json:"name"`
	InfraID       string          `json:"infraID"`
	ResourceGroup string          `json:"resource-group"`
	Scope         string          `json:"scope"`
}

// parseDestroyTimestamp decodes a zap timestamp, which is RFC3339 (or
// RFC3339Nano) in v2 logs but a Unix epoch float64 in the legacy v1 e2e logs.
func parseDestroyTimestamp(raw json.RawMessage) (time.Time, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return time.Time{}, errors.New("missing timestamp")
	}
	if raw[0] == '"' {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return time.Time{}, err
		}
		return time.Parse(time.RFC3339Nano, value)
	}
	var seconds float64
	if err := json.Unmarshal(raw, &seconds); err != nil {
		return time.Time{}, err
	}
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 {
		return time.Time{}, errors.New("invalid unix timestamp")
	}
	whole := math.Floor(seconds)
	return time.Unix(int64(whole), int64(math.Round((seconds-whole)*1e9))).UTC(), nil
}

// clusterName returns the cluster the line belongs to, preferring the
// HostedCluster name over its infrastructure ID. Azure resource-group lines do
// not carry either field and are resolved separately. v1 e2e logs name the
// HostedCluster namespace e2e-clusters-<id> instead of clusters.
func (l destroyLogLine) clusterName() string {
	if l.Name != "" && (l.Namespace == "clusters" || strings.HasPrefix(l.Namespace, "e2e-clusters-") ||
		isStartMessage(l.Msg) || isCompleteMessage(l.Msg)) {
		return l.Name
	}
	if l.InfraID != "" {
		return l.InfraID
	}
	return ""
}

// plainDestroyClusterRe extracts the cluster name from the harness's plain-text
// progress lines, e.g. "Destroying cluster public-114c483186 (public, ...)".
var plainDestroyClusterRe = regexp.MustCompile(`Destroying cluster (\S+)`)

// azureInfraEvent is an Azure infrastructure-destroy milestone that can only be
// attributed to a cluster once its name is known (role-assignment deletion and
// resource-group deletion lines identify the cluster only via the resource group).
type azureInfraEvent struct {
	ts time.Time
	rg string
}

type teardownState struct {
	startedAt    time.Time
	infraStartAt time.Time
	completedAt  time.Time
}

func (s *teardownState) recordStart(t time.Time) { s.startedAt = earlierTime(s.startedAt, t) }
func (s *teardownState) recordInfraStart(t time.Time) {
	s.infraStartAt = earlierTime(s.infraStartAt, t)
}
func (s *teardownState) recordComplete(t time.Time) { s.completedAt = earlierTime(s.completedAt, t) }

// ParseDestroyGuestsLog reconstructs per-cluster teardown timings from a
// destroy-guests/build-log.txt. The log mixes plain harness progress lines with
// structured JSON lines from `hypershift destroy cluster`; non-JSON and
// malformed lines are skipped. Results are sorted by variant, then cluster name.
func ParseDestroyGuestsLog(platform string, raw []byte) []TeardownTiming {
	p := strings.ToLower(strings.TrimSpace(platform))

	states := make(map[string]*teardownState)
	knownNames := make(map[string]struct{})
	var azureEvents []azureInfraEvent

	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		// Plain harness lines still name clusters, which lets us attribute Azure
		// resource-group events that appear before their cluster's JSON lines.
		if match := plainDestroyClusterRe.FindStringSubmatch(line); match != nil {
			knownNames[match[1]] = struct{}{}
		}
		if !strings.HasPrefix(line, "{") {
			continue
		}

		var entry destroyLogLine
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}
		ts, err := parseDestroyTimestamp(entry.Ts)
		if err != nil {
			continue
		}

		name := entry.clusterName()
		if name != "" {
			knownNames[name] = struct{}{}
		}

		switch {
		case isStartMessage(entry.Msg):
			if name != "" {
				ensureTeardownState(states, name).recordStart(ts)
			}
		case isCompleteMessage(entry.Msg):
			if name != "" {
				ensureTeardownState(states, name).recordComplete(ts)
			}
		case entry.Msg == msgDestroyingInfrastructure && p != "azure":
			if name != "" {
				ensureTeardownState(states, name).recordInfraStart(ts)
			}
		case isAzureInfraStartMessage(entry.Msg) && (p == "azure" || p == ""):
			// Lines carrying an infraID or HostedCluster name attribute
			// directly; role-assignment and resource-group lines only name the
			// resource group and are resolved once the cluster is known.
			if name != "" {
				ensureTeardownState(states, name).recordInfraStart(ts)
			} else if rg := azureResourceGroup(entry); rg != "" {
				azureEvents = append(azureEvents, azureInfraEvent{ts: ts, rg: rg})
			}
		}
	}

	for _, ev := range azureEvents {
		if name := matchClusterByResourceGroup(ev.rg, knownNames); name != "" {
			ensureTeardownState(states, name).recordInfraStart(ev.ts)
		}
	}

	timings := make([]TeardownTiming, 0, len(states))
	for name, st := range states {
		// A destroy that was initiated but never reported completion is still
		// emitted, with Succeeded false and no total duration, so failed
		// teardowns never look successful by construction.
		timings = append(timings, TeardownTiming{
			Variant:         NormalizeVariant(name),
			ClusterName:     name,
			Platform:        p,
			StartedAt:       st.startedAt,
			HCDestroySec:    secondsBetween(st.startedAt, st.infraStartAt),
			InfraDestroySec: secondsBetween(st.infraStartAt, st.completedAt),
			TotalDestroySec: secondsBetween(st.startedAt, st.completedAt),
			Succeeded:       !st.completedAt.IsZero(),
		})
	}

	sort.Slice(timings, func(i, j int) bool {
		if timings[i].Variant != timings[j].Variant {
			return timings[i].Variant < timings[j].Variant
		}
		return timings[i].ClusterName < timings[j].ClusterName
	})
	return timings
}

// ParseHostedClusterTeardown extracts the time from metadata.deletionTimestamp
// to the CloudResourcesDestroyed and HostedClusterDestroyed conditions being
// True. ok reports whether a deletion timestamp and at least one of those
// conditions were present.
func ParseHostedClusterTeardown(raw []byte) (cloudResourcesDestroyedSec, hcDestroyedSec *float64, ok bool) {
	var doc struct {
		Metadata struct {
			DeletionTimestamp string `yaml:"deletionTimestamp"`
		} `yaml:"metadata"`
		Status struct {
			Conditions []conditionDoc `yaml:"conditions"`
		} `yaml:"status"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil || doc.Metadata.DeletionTimestamp == "" {
		return nil, nil, false
	}

	deletedAt, err := time.Parse(time.RFC3339, doc.Metadata.DeletionTimestamp)
	if err != nil {
		return nil, nil, false
	}

	for _, c := range doc.Status.Conditions {
		if c.Status != "True" || c.LastTransitionTime == "" {
			continue
		}
		transitionedAt, err := time.Parse(time.RFC3339, c.LastTransitionTime)
		if err != nil {
			continue
		}
		sec := clampedSecondsSince(deletedAt, transitionedAt)
		switch c.Type {
		case "CloudResourcesDestroyed":
			if cloudResourcesDestroyedSec == nil {
				cloudResourcesDestroyedSec = sec
			}
		case "HostedClusterDestroyed":
			if hcDestroyedSec == nil {
				hcDestroyedSec = sec
			}
		}
	}

	return cloudResourcesDestroyedSec, hcDestroyedSec, cloudResourcesDestroyedSec != nil || hcDestroyedSec != nil
}

func isStartMessage(msg string) bool {
	switch msg {
	case msgDeletingHostedCluster, msgMarkingCloudCleanup, msgFoundHostedCluster:
		return true
	}
	return false
}

func isCompleteMessage(msg string) bool {
	switch msg {
	case msgDestroyedCluster, msgFinalizedHostedCluster:
		return true
	}
	return false
}

func isAzureInfraStartMessage(msg string) bool {
	switch msg {
	case msgDeletedRoleAssignment, msgDeletingMainResourceGroup, msgCleanedUpRoleAssignments:
		return true
	}
	return false
}

func azureResourceGroup(l destroyLogLine) string {
	if l.ResourceGroup != "" {
		return l.ResourceGroup
	}
	return resourceGroupFromScope(l.Scope)
}

// resourceGroupFromScope returns the resource group segment of an Azure ARM
// scope such as "/subscriptions/.../resourceGroups/<rg>/providers/...".
func resourceGroupFromScope(scope string) string {
	const marker = "resourceGroups/"
	idx := strings.Index(scope, marker)
	if idx < 0 {
		return ""
	}
	rest := scope[idx+len(marker):]
	if slash := strings.Index(rest, "/"); slash >= 0 {
		rest = rest[:slash]
	}
	return rest
}

// matchClusterByResourceGroup maps an Azure resource group ("<cluster>-<cluster>")
// to the longest known cluster name it is derived from.
func matchClusterByResourceGroup(rg string, known map[string]struct{}) string {
	best := ""
	for name := range known {
		if rg == name || strings.HasPrefix(rg, name+"-") {
			if len(name) > len(best) {
				best = name
			}
		}
	}
	return best
}

func ensureTeardownState(states map[string]*teardownState, name string) *teardownState {
	st, ok := states[name]
	if !ok {
		st = &teardownState{}
		states[name] = st
	}
	return st
}

func earlierTime(a, b time.Time) time.Time {
	if a.IsZero() {
		return b
	}
	if b.IsZero() || b.After(a) {
		return a
	}
	return b
}

func secondsBetween(start, end time.Time) *float64 {
	if start.IsZero() || end.IsZero() {
		return nil
	}
	return clampedSecondsSince(start, end)
}

func clampedSecondsSince(start, end time.Time) *float64 {
	sec := end.Sub(start).Seconds()
	if sec < 0 {
		sec = 0
	}
	return &sec
}
