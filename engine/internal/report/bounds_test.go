package report

import (
	"testing"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func TestDateBoundExcludesUndated(t *testing.T) {
	turns := []model.Turn{
		turn("dated", "cheap", "/p", local(2026, 8, 1, 10, 0), 1),
		turn("undated", "cheap", "/p", time.Time{}, 1),
	}
	until := Build(turns, tbl(), Filter{To: "2026-07-01"}, Daily, 0, nil)
	if until.MatchedTurns != 0 {
		t.Fatalf("until-only matched %d, want 0; an undated call is not on or before the bound", until.MatchedTurns)
	}
	since := Build(turns, tbl(), Filter{From: "2026-09-01"}, Daily, 0, nil)
	if since.MatchedTurns != 0 {
		t.Fatalf("since-only matched %d, want 0", since.MatchedTurns)
	}
	open := Build(turns, tbl(), Filter{}, Daily, 0, nil)
	if open.MatchedTurns != 2 {
		t.Fatalf("unbounded matched %d, want both calls", open.MatchedTurns)
	}
}

func TestRepeatedHourStaysTwoBuckets(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = old })

	first := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)
	second := time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC)
	turns := []model.Turn{
		turn("a", "cheap", "/p", first, 1),
		turn("b", "cheap", "/p", second, 1),
	}
	rep := Build(turns, tbl(), Filter{}, Hourly, 0, nil)
	if len(rep.Series) != 2 {
		t.Fatalf("series = %+v, want the repeated hour kept apart", rep.Series)
	}
	if rep.Series[0].Key != "2026-11-01 01:00" || rep.Series[1].Key != "2026-11-01 01:00 -05:00" {
		t.Fatalf("keys = %q, %q", rep.Series[0].Key, rep.Series[1].Key)
	}
	if rep.Series[0].Turns != 1 || rep.Series[1].Turns != 1 {
		t.Fatalf("turns merged: %+v", rep.Series)
	}
}
