package store

import "testing"

func TestNormalizeRunPagination(t *testing.T) {
	tests := []struct {
		name                  string
		limit, offset         int
		wantLimit, wantOffset int
	}{
		{name: "defaults", limit: 0, offset: 0, wantLimit: DefaultRunLimit, wantOffset: 0},
		{name: "explicit page", limit: 50, offset: 100, wantLimit: 50, wantOffset: 100},
		{name: "negative limit uses default", limit: -1, offset: 0, wantLimit: DefaultRunLimit, wantOffset: 0},
		{name: "oversized limit is capped", limit: 10000, offset: 0, wantLimit: MaxRunLimit, wantOffset: 0},
		{name: "negative offset is zero", limit: 25, offset: -10, wantLimit: 25, wantOffset: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			limit, offset := NormalizeRunPagination(tc.limit, tc.offset)
			if limit != tc.wantLimit || offset != tc.wantOffset {
				t.Errorf("NormalizeRunPagination(%d, %d) = (%d, %d), want (%d, %d)",
					tc.limit, tc.offset, limit, offset, tc.wantLimit, tc.wantOffset)
			}
		})
	}
}
