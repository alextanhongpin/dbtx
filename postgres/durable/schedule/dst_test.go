package schedule_test

import (
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx/postgres/durable/schedule"
)

// nextWithin fails the test instead of hanging it when Next does not return.
func nextWithin(t *testing.T, sp schedule.Spec, from time.Time) time.Time {
	t.Helper()
	ch := make(chan time.Time, 1)
	go func() { ch <- sp.Next(from) }()
	select {
	case got := <-ch:
		return got
	case <-time.After(5 * time.Second):
		t.Fatalf("Next(%s) did not return", from)
		return time.Time{}
	}
}

// time.Date maps a wall time inside a daylight-saving gap to an earlier one, so
// stepping with it alone made Next loop forever.
func TestCronNextAcrossClockChanges(t *testing.T) {
	cases := []struct {
		name, zone, spec, from, want string
	}{
		{"gap before the hour", "America/New_York", "0 9 * * *", "2026-03-07T10:00:00-05:00", "2026-03-08T09:00:00-04:00"},
		{"tick inside the gap is skipped", "America/New_York", "30 2 * * *", "2026-03-07T03:00:00-05:00", "2026-03-09T02:30:00-04:00"},
		{"gap at midnight, day step", "America/Santiago", "0 9 * * 0", "2026-09-05T10:00:00-04:00", "2026-09-06T09:00:00-03:00"},
		{"gap at midnight, tick inside the gap", "America/Santiago", "@daily", "2026-09-05T10:00:00-04:00", "2026-09-07T00:00:00-03:00"},
		{"gap at midnight, month step", "America/Asuncion", "0 9 * 10 *", "2023-09-30T10:00:00-04:00", "2023-10-01T09:00:00-03:00"},
		{"half-hour gap", "Australia/Lord_Howe", "45 2 * * *", "2026-10-03T12:00:00+10:30", "2026-10-04T02:45:00+11:00"},
		{"gap inside an hour", "America/St_Johns", "20 1 * * *", "2007-03-10T12:00:00-03:30", "2007-03-11T01:20:00-02:30"},
		{"midnight occurs twice", "Asia/Magadan", "20 1 * * 0", "2014-10-25T12:00:00+12:00", "2014-10-26T01:20:00+12:00"},
		{"date that does not exist", "Pacific/Apia", "0 9 * * *", "2011-12-29T10:00:00-10:00", "2011-12-31T09:00:00+14:00"},
		{"clocks go back", "America/New_York", "0 9 * * *", "2026-10-31T10:00:00-04:00", "2026-11-01T09:00:00-05:00"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			loc, err := time.LoadLocation(c.zone)
			if err != nil {
				t.Fatal(err)
			}
			sp, err := schedule.Parse(c.spec, loc)
			if err != nil {
				t.Fatal(err)
			}
			from, _ := time.Parse(time.RFC3339, c.from)
			want, _ := time.Parse(time.RFC3339, c.want)
			if got := nextWithin(t, sp, from); !got.Equal(want) {
				t.Errorf("got %s, want %s", got, want.In(loc))
			}
		})
	}
}
