package cron

import (
	"strings"
	"testing"
	"time"
)

func at(s string) time.Time {
	t, err := time.Parse("2006-01-02 15:04:05", s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestParseTakesEachForm(t *testing.T) {
	for _, tc := range []struct {
		expr, after, want string
	}{
		{"* * * * *", "2030-01-02 03:04:05", "2030-01-02 03:05:00"},
		{"* * * * *", "2030-01-02 03:04:00", "2030-01-02 03:05:00"},
		{"30 4 * * *", "2030-01-02 03:04:05", "2030-01-02 04:30:00"},
		{"30 4 * * *", "2030-01-02 04:30:00", "2030-01-03 04:30:00"},
		{"0,15,45 * * * *", "2030-01-02 03:16:00", "2030-01-02 03:45:00"},
		{"10-12 * * * *", "2030-01-02 03:11:30", "2030-01-02 03:12:00"},
		{"*/20 * * * *", "2030-01-02 03:41:00", "2030-01-02 04:00:00"},
		{"5-30/10 * * * *", "2030-01-02 03:16:00", "2030-01-02 03:25:00"},
		{"1,10-12,*/30 * * * *", "2030-01-02 03:02:00", "2030-01-02 03:10:00"},
		{"0 3 1 * *", "2030-01-02 03:04:05", "2030-02-01 03:00:00"},
		{"0 3 1 * *", "2030-12-01 03:00:00", "2031-01-01 03:00:00"},
		{"0 0 * 6 *", "2030-01-02 00:00:00", "2030-06-01 00:00:00"},
		{"0 0 * * 0", "2030-01-02 00:00:00", "2030-01-06 00:00:00"}, // 2030-01-02 is a Wednesday
		{"0 0 * * 3", "2030-01-02 00:00:00", "2030-01-09 00:00:00"},
		{"0 0 * * 1-5", "2030-01-04 00:00:00", "2030-01-07 00:00:00"},
	} {
		s, err := Parse(tc.expr)
		if err != nil {
			t.Errorf("Parse(%q): %v", tc.expr, err)
			continue
		}
		if got := s.Next(at(tc.after)); !got.Equal(at(tc.want)) {
			t.Errorf("%q after %s: Next is %v, want %s", tc.expr, tc.after, got, tc.want)
		}
	}
}

func TestNextCountsInUTC(t *testing.T) {
	s, err := Parse("0 3 * * *")
	if err != nil {
		t.Fatal(err)
	}
	zone := time.FixedZone("far", 9*3600)
	after := time.Date(2030, 1, 2, 12, 30, 0, 0, zone) // 03:30 UTC
	if got, want := s.Next(after), at("2030-01-03 03:00:00"); !got.Equal(want) {
		t.Fatalf("Next is %v, want %v", got, want)
	}
}

func TestParseRefusesWhatItDoesNotTake(t *testing.T) {
	for _, tc := range []struct{ expr, field string }{
		{"", "five fields"},
		{"* * * *", "five fields"},
		{"* * * * * *", "five fields"},
		{"@daily", "five fields"},
		{"60 * * * *", "minute"},
		{"* 24 * * *", "hour"},
		{"* * 0 * *", "day of the month"},
		{"* * 32 * *", "day of the month"},
		{"* * * 0 *", "month"},
		{"* * * 13 *", "month"},
		{"* * * * 7", "day of the week"},
		{"* * * jan *", "month"},
		{"* * * * mon", "day of the week"},
		{"1,,2 * * * *", "minute"},
		{"5- * * * *", "minute"},
		{"30-10 * * * *", "minute"},
		{"*/0 * * * *", "minute"},
		{"*/x * * * *", "minute"},
		{"5/10 * * * *", "minute"},
		{"-5 * * * *", "minute"},
		{"+5 * * * *", "minute"},
		{"1-2-3 * * * *", "minute"},
		{"*/5/2 * * * *", "minute"},
		{"* * 31 4 *", "day of the month"},
		{"* * 30 2 *", "day of the month"},
	} {
		_, err := Parse(tc.expr)
		if err == nil {
			t.Errorf("Parse(%q) passed", tc.expr)
			continue
		}
		if !strings.Contains(err.Error(), tc.field) {
			t.Errorf("Parse(%q): %q does not name %q", tc.expr, err, tc.field)
		}
	}
}

func TestEitherDayFieldMatchesWhenBothAreRestricted(t *testing.T) {
	// 2030-01-13 is a Sunday, and 2030-01-15 is a Tuesday.
	s, err := Parse("0 0 15 * 0")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ after, want string }{
		{"2030-01-01 00:00:00", "2030-01-06 00:00:00"}, // a Sunday, not the 15th
		{"2030-01-12 00:00:00", "2030-01-13 00:00:00"},
		{"2030-01-13 00:00:00", "2030-01-15 00:00:00"}, // the 15th, not a Sunday
	} {
		if got := s.Next(at(tc.after)); !got.Equal(at(tc.want)) {
			t.Errorf("after %s: Next is %v, want %s", tc.after, got, tc.want)
		}
	}
	// One restricted field alone restricts.
	s, _ = Parse("0 0 15 * *")
	if got, want := s.Next(at("2030-01-01 00:00:00")), at("2030-01-15 00:00:00"); !got.Equal(want) {
		t.Errorf("day of the month alone: Next is %v, want %v", got, want)
	}
	s, _ = Parse("0 0 * * 0")
	if got, want := s.Next(at("2030-01-07 00:00:00")), at("2030-01-13 00:00:00"); !got.Equal(want) {
		t.Errorf("day of the week alone: Next is %v, want %v", got, want)
	}
	// A field that starts with * is no restriction, so both must match.
	s, _ = Parse("0 0 */10 * 0")
	if got, want := s.Next(at("2030-01-01 00:00:00")), at("2030-03-31 00:00:00"); !got.Equal(want) {
		t.Errorf("day of the month with a step and a day of the week: Next is %v, want %v", got, want)
	}
}

func TestAMonthWithoutDay31SkipsToTheNextThatHasIt(t *testing.T) {
	s, err := Parse("0 0 31 * *")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ after, want string }{
		{"2030-01-31 00:00:00", "2030-03-31 00:00:00"}, // no 31 February
		{"2030-03-31 00:00:00", "2030-05-31 00:00:00"}, // no 31 April
	} {
		if got := s.Next(at(tc.after)); !got.Equal(at(tc.want)) {
			t.Errorf("after %s: Next is %v, want %s", tc.after, got, tc.want)
		}
	}
}

func TestFebruary29WaitsForALeapYear(t *testing.T) {
	s, err := Parse("0 0 29 2 *")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ after, want string }{
		{"2030-01-01 00:00:00", "2032-02-29 00:00:00"},
		{"2096-03-01 00:00:00", "2104-02-29 00:00:00"}, // 2100 is no leap year
	} {
		if got := s.Next(at(tc.after)); !got.Equal(at(tc.want)) {
			t.Errorf("after %s: Next is %v, want %s", tc.after, got, tc.want)
		}
	}
}

func TestStringGivesTheExpression(t *testing.T) {
	s, _ := Parse("0 3 1 * *")
	if s.String() != "0 3 1 * *" {
		t.Fatalf("String is %q", s)
	}
}

func TestNextFindsAMatchBeyondNineYears(t *testing.T) {
	s, err := Parse("0 0 */31 2 0") // 1 February that is a Sunday
	if err != nil {
		t.Fatal(err)
	}
	got := s.Next(time.Date(2043, 2, 1, 0, 0, 0, 0, time.UTC))
	if want := time.Date(2054, 2, 1, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("Next = %v, want %v", got, want)
	}
}
