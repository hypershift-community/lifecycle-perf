package promdump

import (
	"sort"
	"time"
)

// HistogramBucket is one cumulative bucket of a transition histogram. LE is the
// inclusive upper bound in seconds; Count is the cumulative number of
// observations less than or equal to LE.
type HistogramBucket struct {
	LE    float64 `json:"le"`
	Count uint64  `json:"count"`
}

// Histogram is one replica's snapshot of a lifecycle transition histogram at a
// single build. Buckets excludes the implicit +Inf bucket; SampleCount is the
// total observation count (from the _count series or the +Inf bucket as a
// fallback).
type Histogram struct {
	MetricName   string            `json:"metric_name"`
	ResourceKind string            `json:"resource_kind"`
	Condition    string            `json:"condition"`
	SampleCount  uint64            `json:"sample_count"`
	SampleSum    float64           `json:"sample_sum"`
	Buckets      []HistogramBucket `json:"buckets"`
	ObservedAt   time.Time         `json:"observed_at"`
}

// MergeHistograms combines several builds' snapshots of the same histogram.
// SampleCount and SampleSum are summed across every snapshot. Finite buckets
// are merged only on the upper bounds common to all snapshots that actually
// carry data, so a pre-CNTRLPLANE-5188 build (buckets capped at 600s) and a
// post-change build (capped at 2400s) merge on their shared bounds without
// violating cumulative monotonicity. All snapshots are post-change in the
// common case, so all 19 bounds up to 2400s survive.
func MergeHistograms(hists []Histogram) ([]HistogramBucket, uint64, float64) {
	var (
		totalCount uint64
		totalSum   float64
		qualifying []Histogram
	)
	for _, h := range hists {
		totalCount += h.SampleCount
		totalSum += h.SampleSum
		if h.SampleCount > 0 && len(h.Buckets) > 0 {
			qualifying = append(qualifying, h)
		}
	}
	if len(qualifying) == 0 {
		return nil, totalCount, totalSum
	}

	common := make(map[float64]bool, len(qualifying[0].Buckets))
	for _, b := range qualifying[0].Buckets {
		common[b.LE] = true
	}
	for _, h := range qualifying[1:] {
		present := make(map[float64]bool, len(h.Buckets))
		for _, b := range h.Buckets {
			present[b.LE] = true
		}
		for le := range common {
			if !present[le] {
				delete(common, le)
			}
		}
	}

	les := make([]float64, 0, len(common))
	for le := range common {
		les = append(les, le)
	}
	sort.Float64s(les)

	merged := make([]HistogramBucket, 0, len(les))
	for _, le := range les {
		var count uint64
		for _, h := range qualifying {
			for _, b := range h.Buckets {
				if b.LE == le {
					count += b.Count
					break
				}
			}
		}
		merged = append(merged, HistogramBucket{LE: le, Count: count})
	}
	return merged, totalCount, totalSum
}

// HistogramQuantile implements Prometheus' histogram_quantile linear
// interpolation over cumulative finite buckets. buckets must be sorted
// ascending by LE. When the rank falls in the +Inf bucket the highest finite
// bound is returned, matching Prometheus' upper-bound clamp.
func HistogramQuantile(q float64, buckets []HistogramBucket, totalCount uint64) (float64, bool) {
	if totalCount == 0 || q < 0 || q > 1 || len(buckets) == 0 {
		return 0, false
	}

	rank := q * float64(totalCount)
	var lowerBound, lowerCount float64
	for i := range buckets {
		upperCount := float64(buckets[i].Count)
		if upperCount >= rank {
			if upperCount == lowerCount {
				return lowerBound, true
			}
			return lowerBound + (buckets[i].LE-lowerBound)*(rank-lowerCount)/(upperCount-lowerCount), true
		}
		lowerBound = buckets[i].LE
		lowerCount = upperCount
	}
	return buckets[len(buckets)-1].LE, true
}
