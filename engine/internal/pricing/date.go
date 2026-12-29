package pricing

import (
	"encoding/json"
	"fmt"
	"time"
)

// vendors publish effective calendar dates without defining a timestamp or timezone
type Date struct {
	Y int
	M int
	D int
}

const dateLayout = "2006-01-02"

// use the reporting timezone so a rate change lands on the same day as the matching bucket
func DateOf(t time.Time) Date {
	y, m, d := t.Local().Date()
	return Date{Y: y, M: int(m), D: d}
}

// LocalDay returns t's local date and a run of Unix seconds around t with the
// same date, so calls close together needn't each work it out. It ends early
// if the clocks change that day.
func LocalDay(t time.Time) (day Date, from, until int64) {
	t = t.Local()
	from = t.Unix() - int64(t.Hour()*3600+t.Minute()*60+t.Second())
	until = from + 86400
	start, end := t.ZoneBounds()
	if !start.IsZero() {
		from = max(from, start.Unix())
	}
	if !end.IsZero() {
		until = min(until, end.Unix())
	}
	return DateOf(t), from, until
}

func parseDateFast(b []byte) (Date, bool) {
	if len(b) != 10 || b[4] != '-' || b[7] != '-' {
		return Date{}, false
	}
	for _, i := range [...]int{0, 1, 2, 3, 5, 6, 8, 9} {
		if b[i] < '0' || b[i] > '9' {
			return Date{}, false
		}
	}
	y := int(b[0]-'0')*1000 + int(b[1]-'0')*100 + int(b[2]-'0')*10 + int(b[3]-'0')
	m := int(b[5]-'0')*10 + int(b[6]-'0')
	d := int(b[8]-'0')*10 + int(b[9]-'0')
	if m < 1 || m > 12 || d < 1 || d > daysInMonth(y, m) {
		return Date{}, false
	}
	return Date{Y: y, M: m, D: d}, true
}

func daysInMonth(y, m int) int {
	switch m {
	case 4, 6, 9, 11:
		return 30
	case 2:
		if y%4 == 0 && (y%100 != 0 || y%400 == 0) {
			return 29
		}
		return 28
	default:
		return 31
	}
}

func ParseDate(s string) (Date, error) {
	if len(s) == 10 && s[4] == '-' && s[7] == '-' {
		var buf [10]byte
		copy(buf[:], s)
		if d, ok := parseDateFast(buf[:]); ok {
			return d, nil
		}
	}
	t, err := time.Parse(dateLayout, s)
	if err != nil {
		return Date{}, err
	}
	return Date{Y: t.Year(), M: int(t.Month()), D: t.Day()}, nil
}

func MustParseDate(s string) Date {
	d, err := ParseDate(s)
	if err != nil {
		panic(err)
	}
	return d
}

func (d Date) String() string {
	if d.IsZero() {
		return ""
	}
	return fmt.Sprintf("%04d-%02d-%02d", d.Y, d.M, d.D)
}

func (d Date) IsZero() bool { return d.Y == 0 && d.M == 0 && d.D == 0 }

func (d Date) ord() int { return d.Y*10000 + d.M*100 + d.D }

func (d Date) After(o Date) bool  { return d.ord() > o.ord() }
func (d Date) Before(o Date) bool { return d.ord() < o.ord() }

func (d Date) MarshalJSON() ([]byte, error) { return json.Marshal(d.String()) }

func (d *Date) UnmarshalJSON(b []byte) error {
	if len(b) == 12 && b[0] == '"' && b[11] == '"' {
		if parsed, ok := parseDateFast(b[1:11]); ok {
			*d = parsed
			return nil
		}
	}
	if len(b) == 2 && b[0] == '"' && b[1] == '"' {
		*d = Date{}
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	if s == "" {
		*d = Date{}
		return nil
	}
	parsed, err := ParseDate(s)
	if err != nil {
		return err
	}
	*d = parsed
	return nil
}
