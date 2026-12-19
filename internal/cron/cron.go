// Package cron parses a cron expression of five fields and finds the times
// that it matches, in UTC.
package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// A field of the expression, in the order of the expression.
type field struct {
	name     string
	min, max int
}

var fields = [5]field{
	{"minute", 0, 59},
	{"hour", 0, 23},
	{"day of the month", 1, 31},
	{"month", 1, 12},
	{"day of the week", 0, 6},
}

// Schedule is a parsed expression. Each field is a set of the numbers that it
// matches, one bit for each number.
type Schedule struct {
	expr                        string
	minute, hour, dom, mon, dow uint64
	// domStar and dowStar say that the field begins with "*": the field is
	// then no restriction when the other day field restricts.
	domStar, dowStar bool
}

// Parse parses expr: five fields of minute, hour, day of the month, month and
// day of the week, as numbers, "*", lists with ",", ranges with "-", and
// steps with "/" after "*" or a range. Day 0 of the week is Sunday. An error
// names the field. An expression that matches no time is an error.
func Parse(expr string) (*Schedule, error) {
	parts := strings.Fields(expr)
	if len(parts) != len(fields) {
		return nil, fmt.Errorf("a cron expression has five fields (minute, hour, day of the month, month, day of the week), and %q has %d", expr, len(parts))
	}
	var sets [5]uint64
	for i, f := range fields {
		set, err := f.parse(parts[i])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.name, err)
		}
		sets[i] = set
	}
	s := &Schedule{expr: strings.Join(parts, " "), minute: sets[0], hour: sets[1], dom: sets[2], mon: sets[3], dow: sets[4],
		domStar: strings.HasPrefix(parts[2], "*"), dowStar: strings.HasPrefix(parts[4], "*")}
	// The calendar repeats every 400 years, so an expression with a match
	// has one within 400 years of any time.
	if s.Next(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)).IsZero() {
		return nil, fmt.Errorf("day of the month: %q matches no day of the months that month allows", parts[2])
	}
	return s, nil
}

// String returns the expression, with one space between its fields.
func (s *Schedule) String() string { return s.expr }

func (f field) parse(text string) (uint64, error) {
	var set uint64
	for item := range strings.SplitSeq(text, ",") {
		lo, hi, step := f.min, f.max, 1
		rng, stepText, hasStep := strings.Cut(item, "/")
		if hasStep {
			n, err := f.number(stepText)
			if err != nil {
				return 0, err
			}
			if n < 1 {
				return 0, fmt.Errorf("the step in %q is 0 or less", item)
			}
			step = n
		}
		switch a, b, isRange := strings.Cut(rng, "-"); {
		case rng == "*":
		case isRange:
			var err error
			if lo, err = f.number(a); err != nil {
				return 0, err
			}
			if hi, err = f.number(b); err != nil {
				return 0, err
			}
			if lo > hi {
				return 0, fmt.Errorf("the range %q runs down", rng)
			}
		case hasStep:
			return 0, fmt.Errorf("a step follows \"*\" or a range, and %q is neither", rng)
		default:
			n, err := f.number(rng)
			if err != nil {
				return 0, err
			}
			lo, hi = n, n
		}
		for n := lo; n <= hi; n += step {
			set |= 1 << n
		}
	}
	return set, nil
}

// number parses one number of the field, in its range.
func (f field) number(text string) (int, error) {
	for _, r := range text {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("%q is no number", text)
		}
	}
	n, err := strconv.Atoi(text)
	if err != nil {
		return 0, fmt.Errorf("%q is no number", text)
	}
	if n < f.min || n > f.max {
		return 0, fmt.Errorf("%d is out of the range %d to %d", n, f.min, f.max)
	}
	return n, nil
}

// dayMatches reports whether the day d matches the two day fields. When both
// restrict, a day matches when either matches, as in the common cron.
func (s *Schedule) dayMatches(d time.Time) bool {
	dom := s.dom&(1<<d.Day()) != 0
	dow := s.dow&(1<<int(d.Weekday())) != 0
	if !s.domStar && !s.dowStar {
		return dom || dow
	}
	return dom && dow
}

// daysIn400Years is the number of days in 400 years of the Gregorian calendar.
const daysIn400Years = 146097

// Next returns the first time after t that the expression matches, in UTC,
// or the zero time when the expression matches no time. The Gregorian
// calendar repeats every 400 years, and the search covers them. A time has
// whole minutes.
func (s *Schedule) Next(t time.Time) time.Time {
	t = t.UTC().Truncate(time.Minute).Add(time.Minute)
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	for range daysIn400Years {
		if s.mon&(1<<int(day.Month())) != 0 && s.dayMatches(day) {
			for h := 0; h < 24; h++ {
				if s.hour&(1<<h) == 0 {
					continue
				}
				for m := 0; m < 60; m++ {
					at := day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
					if s.minute&(1<<m) != 0 && !at.Before(t) {
						return at
					}
				}
			}
		}
		day = day.AddDate(0, 0, 1)
	}
	return time.Time{}
}
