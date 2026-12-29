package report

import (
	"testing"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func TestDateBoundExcludesUndated(t *testing.T) {
	turns := []*model.Turn{
		turn("dated", "cheap", "/p", local(2026, 8, 1, 10, 0), 1),
		turn("undated", "cheap", "/p", time.Time{}, 1),
	}
	until := Build(recordsOf(turns), tbl(), Filter{To: "2026-07-01"}, Daily, 0, nil)
	if until.MatchedTurns != 0 {
		t.Fatalf("until-only matched %d, want 0; an undated call is not on or before the bound", until.MatchedTurns)
	}
	since := Build(recordsOf(turns), tbl(), Filter{From: "2026-09-01"}, Daily, 0, nil)
	if since.MatchedTurns != 0 {
		t.Fatalf("since-only matched %d, want 0", since.MatchedTurns)
	}
	open := Build(recordsOf(turns), tbl(), Filter{}, Daily, 0, nil)
	if open.MatchedTurns != 2 {
		t.Fatalf("unbounded matched %d, want both calls", open.MatchedTurns)
	}
}

func TestRepeatedHourStaysTwoBuckets(t *testing.T) {
	old := time.Local
	t.Cleanup(func() { time.Local = old })
	cases := []struct {
		zone          string
		first, second time.Time
		key, offset   string
	}{
		{"America/New_York", time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC), time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC), "2026-11-01 01:00", " -05:00"},
		{"Europe/Dublin", time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC), time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC), "2026-10-25 01:00", " +00:00"},
	}
	for _, c := range cases {
		loc, err := time.LoadLocation(c.zone)
		if err != nil {
			t.Fatal(err)
		}
		time.Local = loc
		turns := []*model.Turn{
			turn("a", "cheap", "/p", c.first, 1),
			turn("b", "cheap", "/p", c.second, 1),
		}
		rep := Build(recordsOf(turns), tbl(), Filter{}, Hourly, 0, nil)
		if len(rep.Series) != 2 || rep.Series[0].Key != c.key || rep.Series[1].Key != c.key+c.offset {
			t.Fatalf("%s: series = %+v, want %q and %q", c.zone, rep.Series, c.key, c.key+c.offset)
		}
	}
}

func TestFractionalSecondsStayInTheirHour(t *testing.T) {
	old := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = old })
	turns := []*model.Turn{
		turn("a", "cheap", "/p", time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC), 1),
		turn("b", "cheap", "/p", time.Date(2026, 8, 1, 10, 0, 0, 1_000_000, time.UTC), 1),
	}
	rep := Build(recordsOf(turns), tbl(), Filter{}, Hourly, 0, nil)
	if len(rep.Series) != 1 || rep.Series[0].Key != "2026-08-01 10:00" {
		t.Fatalf("series = %+v, want one 10:00 bucket", rep.Series)
	}
}
