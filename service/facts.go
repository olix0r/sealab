package service

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// The bounds of the facts of a call: docs/realm-contract.md, "What a service
// does".
const (
	maxFactKey   = 64
	maxFactValue = 128
	maxFacts     = 16
	// maxFactsBytes bounds the keys and the values together, with one byte
	// for each pair and one between two pairs.
	maxFactsBytes = 2048
)

var (
	factKey   = regexp.MustCompile(`^[a-z0-9_]+(\.[a-z0-9_]+)*$`)
	factValue = regexp.MustCompile(`^[A-Za-z0-9._:/@-]+$`)
)

// checkFactKey reports the rule that key breaks. The keys that it refuses for
// their name are sealab's own on a span.
func checkFactKey(key string) error {
	switch {
	case key == "" || len(key) > maxFactKey:
		return fmt.Errorf("the key %q has %d bytes, want 1 to %d", key, len(key), maxFactKey)
	case !factKey.MatchString(key):
		return fmt.Errorf("the key %q is no words of a-z, 0-9 and _ with one dot between two words", key)
	case strings.HasPrefix(key, "sealab.") || key == "http.response.status_code":
		return fmt.Errorf("the key %q is one that sealab states", key)
	}
	return nil
}

// checkFactValue reports the rule that value breaks.
func checkFactValue(value string) error {
	switch {
	case value == "" || len(value) > maxFactValue:
		return fmt.Errorf("the value %q has %d bytes, want 1 to %d", value, len(value), maxFactValue)
	case !factValue.MatchString(value):
		return fmt.Errorf("the value %q holds a byte outside letters, digits and . _ - : / @", value)
	}
	return nil
}

// ValidFact reports whether a key and a value pass the rules of a fact. The
// telemetry service takes the pairs of a span that these rules take.
func ValidFact(key, value string) bool {
	return checkFactKey(key) == nil && checkFactValue(value) == nil
}

// Facts is the list of facts that a service states for one call. Handler
// makes one for each call; a service reaches it with FactsOf. Facts is not
// safe for concurrent use.
type Facts struct {
	pairs []Fact
	size  int // the bytes that maxFactsBytes bounds
}

// Add keeps the pair and returns true. It keeps nothing and returns false when
// the key or the value breaks the rules of a fact, when the key is held
// already, when the list holds 16 pairs, or when the list would pass
// 2048 bytes. Add on a nil Facts keeps nothing.
// A value must name no person and hold no content; that rule is the
// service's.
func (f *Facts) Add(key, value string) bool {
	if f == nil || checkFactKey(key) != nil || checkFactValue(value) != nil || len(f.pairs) >= maxFacts {
		return false
	}
	for _, p := range f.pairs {
		if p.Key == key {
			return false
		}
	}
	size := f.size + len(key) + 1 + len(value)
	if len(f.pairs) > 0 {
		size++
	}
	if size > maxFactsBytes {
		return false
	}
	f.pairs = append(f.pairs, Fact{key, value})
	f.size = size
	return true
}

type factsKey struct{}

func withFacts(ctx context.Context, f *Facts) context.Context {
	return context.WithValue(ctx, factsKey{}, f)
}

// FactsOf returns the Facts that Handler made for the call of ctx, and nil
// outside a call of Handler. A service states a fact with
// FactsOf(ctx).Add(key, value).
func FactsOf(ctx context.Context) *Facts {
	f, _ := ctx.Value(factsKey{}).(*Facts)
	return f
}

// Fact is one pair of a call's facts.
type Fact struct{ Key, Value string }
