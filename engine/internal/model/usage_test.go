package model

import "testing"

func TestUsageTotalCountsBilledBucketsOnly(t *testing.T) {
	u := Usage{
		Input: 10, Output: 3, CacheRead: 4, CacheWrite: 5, CacheWrite1h: 2,
		Reasoning: 1, ContextTokens: 100, Unclassified: 6,
	}
	// 1-hour cache writes are a subset of cache writes, and reasoning and
	// context are not separate billed buckets.
	if got, want := u.Total(), int64(10+3+4+5+6); got != want {
		t.Fatalf("total = %d, want %d", got, want)
	}
	if u.IsZero() {
		t.Fatal("measured usage was treated as empty")
	}
}

func TestUsageAddSumsBucketsAndKeepsTheLargestContext(t *testing.T) {
	var got Usage
	got.Add(Usage{
		Input: 2, Output: 3, CacheRead: 4, CacheWrite: 5, CacheWrite1h: 1,
		Reasoning: 6, ContextTokens: 10, Unclassified: 7,
	})
	got.Add(Usage{Input: 1, CacheWrite1h: 2, ContextTokens: 4, Reasoning: 1})
	want := Usage{
		Input: 3, Output: 3, CacheRead: 4, CacheWrite: 5, CacheWrite1h: 3,
		Reasoning: 7, ContextTokens: 10, Unclassified: 7,
	}
	if got != want {
		t.Fatalf("sum = %+v, want %+v", got, want)
	}
}

func TestUsageIsZeroTreatsReasoningAsUsage(t *testing.T) {
	if (Usage{Reasoning: 1}).IsZero() {
		t.Fatal("reasoning-only usage was empty")
	}
	if !(Usage{}).IsZero() {
		t.Fatal("a zero value was not empty")
	}
	// Context size and a 1-hour figure without cache writes are not usage.
	if !(Usage{ContextTokens: 50, CacheWrite1h: 4}).IsZero() {
		t.Fatal("context and an orphan 1-hour figure counted as usage")
	}
}

func TestSanitizeDropsNegativeCountsAndCapsOneHourWrites(t *testing.T) {
	got, ok := (Usage{Input: -3, Output: 4, CacheWrite: 5, CacheWrite1h: 9, Reasoning: -1}).Sanitize()
	if !ok {
		t.Fatal("in-range usage rejected")
	}
	want := Usage{Output: 4, CacheWrite: 5, CacheWrite1h: 5}
	if got != want {
		t.Fatalf("sanitized = %+v, want %+v", got, want)
	}
}

func TestSanitizeRejectsOneCallBucketPastTheCorruptionLimit(t *testing.T) {
	if _, ok := (Usage{Output: MaxPerCallTokens}).Sanitize(); !ok {
		t.Fatal("rejected a bucket at the per-call limit")
	}
	if _, ok := (Usage{Output: MaxPerCallTokens + 1}).Sanitize(); ok {
		t.Fatal("accepted a per-call bucket above the corruption limit")
	}
	// Context is the whole prompt, so it may exceed any one billed bucket.
	got, ok := (Usage{Input: 10, ContextTokens: MaxPerCallTokens + 100}).Sanitize()
	if !ok || got.Input != 10 || got.ContextTokens != MaxPerCallTokens+100 {
		t.Fatalf("sanitized = %+v ok=%v, want the context size kept", got, ok)
	}
}

func TestSanitizeAggregateKeepsSessionCountersPastOneCall(t *testing.T) {
	got, ok := (Usage{Output: MaxPerCallTokens + 1, Unclassified: MaxPerCallTokens + 2}).SanitizeAggregate()
	if !ok || got.Output != MaxPerCallTokens+1 || got.Unclassified != MaxPerCallTokens+2 {
		t.Fatalf("aggregate = %+v ok=%v, want the session counters kept", got, ok)
	}
	got, ok = (Usage{CacheWrite: 8, CacheWrite1h: 20}).SanitizeAggregate()
	if !ok || got.CacheWrite != 8 || got.CacheWrite1h != 8 {
		t.Fatalf("aggregate = %+v ok=%v, want the 1-hour figure capped at cache writes", got, ok)
	}
}
