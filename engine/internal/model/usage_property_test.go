package model

import (
	"math"
	"testing"
)

func TestUsageAddNeverWrapsNonNegativeBuckets(t *testing.T) {
	var got Usage
	got.Input = math.MaxInt64 - 5
	got.Add(Usage{Input: 10, Output: 1})
	if got.Input != math.MaxInt64 || got.Output != 1 {
		t.Fatalf("add wrapped or dropped a bucket: %+v", got)
	}
	if got.Total() < 0 {
		t.Fatalf("total wrapped: %d", got.Total())
	}

	parts := []Usage{
		{Input: 3, Output: 4, CacheRead: 5, CacheWrite: 6, CacheWrite1h: 2, Reasoning: 1},
		{Input: 8, Output: 1, CacheRead: 0, CacheWrite: 2, CacheWrite1h: 2, Reasoning: 7, Unclassified: 9},
	}
	var sum Usage
	for _, part := range parts {
		sum.Add(part)
	}
	want := Usage{Input: 11, Output: 5, CacheRead: 5, CacheWrite: 8, CacheWrite1h: 4, Reasoning: 8, Unclassified: 9}
	if sum != want {
		t.Fatalf("sum = %+v, want %+v", sum, want)
	}
	if sum.Total() != 38 {
		t.Fatalf("total = %d, want 38", sum.Total())
	}
}

func TestSanitizeDropsNegativeBucketsAndKeepsTheRest(t *testing.T) {
	got, ok := (Usage{Input: -4, Output: 10, CacheRead: 3, CacheWrite: 8, CacheWrite1h: 100, Reasoning: -1}).Sanitize()
	if !ok {
		t.Fatal("a negative sibling bucket rejected the call")
	}
	want := Usage{Output: 10, CacheRead: 3, CacheWrite: 8, CacheWrite1h: 8}
	if got != want {
		t.Fatalf("sanitized = %+v, want %+v", got, want)
	}
}

func TestSanitizeRejectsOneOversizedCallAndKeepsASessionAggregate(t *testing.T) {
	_, ok := (Usage{Output: MaxPerCallTokens + 1}).Sanitize()
	if ok {
		t.Fatal("a single call past the corruption limit was kept")
	}
	got, ok := (Usage{Output: MaxPerCallTokens + 1}).SanitizeAggregate()
	if !ok || got.Output != MaxPerCallTokens+1 {
		t.Fatalf("aggregate = %+v ok=%v", got, ok)
	}
}
