// Package inferencetest reads what the tests of the providers check of an
// inference service.
package inferencetest

import "strings"

// Facts returns the facts that the lines "call" of the record log state, in
// their order, as key=value with a comma between two. The service writes a fact
// on the line when it states the fact of the call.
func Facts(log string) string {
	var facts []string
	for _, field := range strings.Fields(log) {
		if strings.HasPrefix(field, "gen_ai.") {
			facts = append(facts, field)
		}
	}
	return strings.Join(facts, ",")
}
