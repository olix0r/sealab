package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// FactsTrailer is the trailer that carries the facts of a call.
// docs/realm-contract.md, "What a service does", gives its form: a
// list of key=value pairs with a comma between two pairs.
const FactsTrailer = "Sealab-Facts"

const (
	maxFactKey    = 64
	maxFactValue  = 128
	maxFacts      = 16
	maxFactsBytes = 2048
)

var (
	factKey   = regexp.MustCompile(`^[a-z0-9_]+(\.[a-z0-9_]+)*$`)
	factValue = regexp.MustCompile(`^[A-Za-z0-9._:/@-]+$`)
)

// checkFactKey reports the rule that key breaks. The Linker states the keys
// that it refuses on its own span of a call, in exportOf.
func checkFactKey(key string) error {
	switch {
	case key == "" || len(key) > maxFactKey:
		return fmt.Errorf("the key %q has %d bytes, want 1 to %d", key, len(key), maxFactKey)
	case !factKey.MatchString(key):
		return fmt.Errorf("the key %q is no words of a-z, 0-9 and _ with one dot between two words", key)
	case strings.HasPrefix(key, "sealab.") || key == "http.response.status_code":
		return fmt.Errorf("the key %q is one that the Linker states", key)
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

// ValidFact reports whether a key and a value pass the rules of FactsTrailer.
// The telemetry service reads the facts that the Linker wrote on a span, and
// takes the pairs that these rules take.
func ValidFact(key, value string) bool {
	return checkFactKey(key) == nil && checkFactValue(value) == nil
}

// Facts is the list of facts that a service states for one call. Handler
// makes one for each call; a service reaches it with FactsOf. Facts is not
// safe for concurrent use.
type Facts struct {
	pairs []Fact
	size  int // the bytes of the encoded list
}

// Add keeps the pair and returns true. It keeps nothing and returns false when
// the key or the value breaks the rules of FactsTrailer, when the key is held
// already, when the list holds 16 pairs, or when the encoded list would pass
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

// AddAll keeps each pair of other, as Add does. AddAll of a nil other keeps
// nothing.
func (f *Facts) AddAll(other *Facts) {
	if other == nil {
		return
	}
	for _, p := range other.pairs {
		f.Add(p.Key, p.Value)
	}
}

// encode returns the value of the trailer.
func (f *Facts) encode() string {
	parts := make([]string, len(f.pairs))
	for i, p := range f.pairs {
		parts[i] = p.Key + "=" + p.Value
	}
	return strings.Join(parts, ",")
}

// send sets the trailer, when the list holds a pair. The key has
// http.TrailerPrefix, so that a trailer needs no declaration before the
// status.
func (f *Facts) send(w http.ResponseWriter) {
	if f != nil && len(f.pairs) > 0 {
		w.Header()[http.TrailerPrefix+FactsTrailer] = []string{f.encode()}
	}
}

// SendFacts sets the trailer Sealab-Facts of the answer of w to facts, a list
// that ReadFacts gave. It sets nothing for an empty list. Call it after the
// status and the body of an answer that has no Content-Length.
func SendFacts(w http.ResponseWriter, facts []Fact) {
	(&Facts{pairs: facts}).send(w)
}

type factsKey struct{}

func withFacts(ctx context.Context, f *Facts) context.Context {
	return context.WithValue(ctx, factsKey{}, f)
}

// WithFacts returns ctx with an empty Facts of its own, for work that serves
// more than one call. Each of those calls states its facts with AddAll.
func WithFacts(ctx context.Context) context.Context {
	return withFacts(ctx, &Facts{})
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

// ReadFacts reads the facts from the trailer of an answer. No FactsTrailer
// gives nil and no error. It refuses the whole list, with an error that names
// the rule, when the trailer has more than one value, when the value is empty
// or holds a space, when a pair has no =, or when the list breaks a rule of
// FactsTrailer.
func ReadFacts(trailer http.Header) ([]Fact, error) {
	values := trailer.Values(FactsTrailer)
	switch len(values) {
	case 0:
		return nil, nil
	case 1:
	default:
		return nil, fmt.Errorf("%s has %d values, want one", FactsTrailer, len(values))
	}
	v := values[0]
	switch {
	case v == "":
		return nil, errors.New(FactsTrailer + " is empty")
	case strings.Contains(v, " "):
		return nil, errors.New(FactsTrailer + " holds a space")
	case len(v) > maxFactsBytes:
		return nil, fmt.Errorf("%s has %d bytes, want at most %d", FactsTrailer, len(v), maxFactsBytes)
	}
	parts := strings.Split(v, ",")
	if len(parts) > maxFacts {
		return nil, fmt.Errorf("%s has %d pairs, want at most %d", FactsTrailer, len(parts), maxFacts)
	}
	facts := make([]Fact, 0, len(parts))
	seen := map[string]bool{}
	for _, p := range parts {
		key, value, ok := strings.Cut(p, "=")
		if !ok {
			return nil, fmt.Errorf("the pair %q has no =", p)
		}
		if err := checkFactKey(key); err != nil {
			return nil, err
		}
		if err := checkFactValue(value); err != nil {
			return nil, err
		}
		if seen[key] {
			return nil, fmt.Errorf("the key %q is twice", key)
		}
		seen[key] = true
		facts = append(facts, Fact{key, value})
	}
	return facts, nil
}
