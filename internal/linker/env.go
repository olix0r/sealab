package linker

import (
	"context"
	"maps"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// maxEnv and maxEnvBytes bound the environment of a realm, of a daemon and of
// a task: the record holds it, and a start gives it to the Runner.
// TestTheServicesGiveTheirNumbers keeps them equal to the prose.
const (
	maxEnv      = 64
	maxEnvBytes = 32 << 10
)

// checkEnv refuses the environment of a realm, of a daemon or of a task, and
// the refusal of one over the bounds names it by whose. It refuses one over the
// bounds before it reads a key, the count before any length, so that no check
// after it costs more than an environment within them does. A key has the rule
// of the name of a variable, and a value holds no NUL: no task could start
// with one.
func checkEnv(whose string, env map[string]string) error {
	n := 0
	if len(env) <= maxEnv {
		for k, v := range env {
			if n += len(k) + len(v); n > maxEnvBytes {
				break
			}
		}
	}
	if len(env) > maxEnv || n > maxEnvBytes {
		return service.Errorf(service.InvalidArgument, "%s has at most %d environment variables, of at most %d bytes in their names and values", whose, maxEnv, maxEnvBytes)
	}
	for k, v := range env {
		if !runner.ValidEnvName(k) {
			return service.Errorf(service.InvalidArgument, "%q is not the name of an environment variable", k)
		}
		if strings.ContainsRune(v, 0) {
			return service.Errorf(service.InvalidArgument, "the value of %s holds a NUL byte", k)
		}
	}
	return nil
}

// taskEnv returns the environment of a task in the realm x: the realm's,
// and over it the task's own. The caller holds l.mu.
func taskEnv(x *child, own map[string]string) map[string]string {
	if x == nil || len(x.rec.Env) == 0 {
		return own
	}
	env := maps.Clone(x.rec.Env)
	maps.Copy(env, own)
	return env
}

// tracedEnv returns env with below in service.TraceEnv: the trace context
// that the task's programs are below, in the form of the header. An empty
// below changes nothing.
//
// A maker's value that is a trace context gives way to below too: taskTrace
// took the maker's trace and flags for the task, so below is that trace with
// the span of the task's life, and the task's work is below its life as in
// any other trace. A maker's value that is no trace context, the empty value
// among them, stays as the maker wrote it: it names no trace, and a maker
// that writes it asks the task's programs for none. The task's record keeps
// the env that the caller gave, so Show gives the maker's value.
func tracedEnv(env map[string]string, below string) map[string]string {
	if below == "" {
		return env
	}
	if v, named := env[service.TraceEnv]; named {
		if _, ok := service.ParseTraceParent([]string{v}); !ok {
			return env
		}
	}
	out := make(map[string]string, len(env)+1)
	maps.Copy(out, env)
	out[service.TraceEnv] = below
	return out
}

// lifeIn returns a new id for the span of the life of a task whose trace
// context is trace, and the trace context of what is below that span: the
// same trace, with the span of the life in place of the span that trace
// names. Both are empty for a trace that is none.
//
// The task's programs must be below the span of the life, and not below the
// span of the call that started the task: that span is of the caller's
// path, which a reader of the task's path often cannot read, and the span
// of a Spawn ends long before the task does.
func lifeIn(trace string) (span, below string) {
	tp, ok := service.ParseTraceParent([]string{trace})
	if !ok {
		return "", ""
	}
	tp.SpanID = service.NewSpanID()
	return tp.SpanID, tp.String()
}

// taskTrace returns the trace context of a task that starts with env, in
// the form of the header, and who chose its trace: a value of
// service.TraceByAttr. env is the task's environment before tracedEnv, so a
// value of service.TraceEnv in it is a maker's.
//
// A maker that names a trace context in the variable chose the trace of the
// task, as a client that sends a trace context chooses the trace of its
// call: the trace that the Linker holds for the task is then the one that
// the task's programs read, and the word is service.TraceByMaker. For a
// realm's variable the maker is the realm's, and the choice holds for every
// task that any caller runs in the realm.
//
// Without a maker's value, the trace is the trace of the call of ctx, which
// started the task, with the Linker's span of that call: the span of the
// task's life is below that span (see lifeIn). The word is then the word of
// that call. The task
// must not take the Linker's word in place of it: a call whose trace a
// client or a maker chose starts a task in that trace, and a reader of the
// task's spans often cannot read the span of the call that holds the claim.
// A maker's value that is no trace context names no trace. The task's
// programs read it, and the task is in the trace of the call of ctx all the
// same.
func taskTrace(ctx context.Context, env map[string]string) (trace, by string) {
	if tp, ok := service.ParseTraceParent([]string{env[service.TraceEnv]}); ok {
		return tp.String(), service.TraceByMaker
	}
	if tp, ok := ctx.Value(traceKey{}).(service.TraceParent); ok {
		by, _ := ctx.Value(traceByKey{}).(string)
		return tp.String(), by
	}
	return "", ""
}

// checkWorkdir refuses a working directory that the Runner would refuse, so
// that a realm that holds one never runs a task.
func checkWorkdir(w string) error {
	if w != "" && !runner.ValidWorkdir(w) {
		return service.Errorf(service.InvalidArgument, "%q is no working directory: %s", w, runner.WorkdirRule)
	}
	return nil
}
