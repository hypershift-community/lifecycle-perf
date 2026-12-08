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

// MergedHistogram is the result of merging several builds' snapshots of the
// same histogram. Buckets holds the merged cumulative finite buckets (nil when
// no snapshot carried bucket data); SampleCount, SampleSum, and Builds
// describe exactly the snapshots that contributed to Buckets so the merged
// view is mathematically self-consistent.
type MergedHistogram struct {
	Buckets     []HistogramBucket
	SampleCount uint64
	SampleSum   float64
	Builds      int
}

// maxBucketLE returns the largest finite upper bound in buckets, or 0 when
// buckets is empty.
func maxBucketLE(buckets []HistogramBucket) float64 {
	var maxLE float64
	for _, b := range buckets {
		if b.LE > maxLE {
			maxLE = b.LE
		}
	}
	return maxLE
}

// MergeHistograms combines several builds' snapshots of the same histogram.
//
// Bucket bounds are only merged across the snapshots that share the widest
// bucket schema (the largest maximum finite upper bound). A window that mixes
// pre-CNTRLPLANE-5188 builds (bucket cap 600s) with post-change builds (bucket
// cap 2400s) therefore keeps the full 2400s schema from the newer builds
// instead of being clamped to the older 600s bounds until the old build rolls
// out. Builds that span an interior bound differently from the widest schema
// still merge on their shared bounds, and SampleCount, SampleSum, and Builds
// are summed over the selected (widest-schema) snapshots only so they always
// agree with the emitted Buckets.
//
// Backward compatibility: a window that contains only pre-change builds has a
// single widest schema (600s), so every snapshot is selected and merges exactly
// as before. When no snapshot carries buckets, Buckets is nil while SampleCount,
// SampleSum, and Builds are still reported across the snapshots that have data.
func MergeHistograms(hists []Histogram) MergedHistogram {
	var (
		qualifying []Histogram
	)
	for _, h := range hists {
		if h.SampleCount > 0 && len(h.Buckets) > 0 {
			qualifying = append(qualifying, h)
		}
	}

	if len(qualifying) == 0 {
		var (
			totalCount uint64
			totalSum   float64
			builds     int
		)
		for _, h := range hists {
			totalCount += h.SampleCount
			totalSum += h.SampleSum
			if h.SampleCount > 0 {
				builds++
			}
		}
		return MergedHistogram{Buckets: nil, SampleCount: totalCount, SampleSum: totalSum, Builds: builds}
	}

	widestLE := maxBucketLE(qualifying[0].Buckets)
	for _, h := range qualifying[1:] {
		if le := maxBucketLE(h.Buckets); le > widestLE {
			widestLE = le
		}
	}

	selected := make([]Histogram, 0, len(qualifying))
	for _, h := range qualifying {
		if maxBucketLE(h.Buckets) == widestLE {
			selected = append(selected, h)
		}
	}

	var (
		totalCount uint64
		totalSum   float64
	)
	for _, h := range selected {
		totalCount += h.SampleCount
		totalSum += h.SampleSum
	}

	common := make(map[float64]bool, len(selected[0].Buckets))
	for _, b := range selected[0].Buckets {
		common[b.LE] = true
	}
	for _, h := range selected[1:] {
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
		for _, h := range selected {
			for _, b := range h.Buckets {
				if b.LE == le {
					count += b.Count
					break
				}
			}
		}
		merged = append(merged, HistogramBucket{LE: le, Count: count})
	}
	return MergedHistogram{Buckets: merged, SampleCount: totalCount, SampleSum: totalSum, Builds: len(selected)}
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
