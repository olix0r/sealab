package linker

import (
	"errors"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/service"
)

// This file answers Explain: the steps from a path of a realm to its server.

// The ends of an explanation.
const (
	endServer      = "server"
	endSet         = "set"
	endNotFound    = "not_found"
	endUnavailable = "unavailable"
	// endAbove says that a bind leads above the caller, which sees no more.
	endAbove = "above"
)

type explainInput struct {
	Path  string `json:"path" jsonschema:"The path to explain: a given path of the realm, such as /model/anthropic, or a local path from it, such as ./guard/budget."`
	Realm string `json:"realm,omitempty" jsonschema:"The realm whose path it is: a realm that the caller made, as the caller writes its name, or its id. When absent, the caller's own realm, or for the host the root."`
}

type explainStep struct {
	Realm string `json:"realm,omitempty" jsonschema:"The realm that holds the bind, as the caller writes it. Absent for the caller's own realm, or for the host the root."`
	From  string `json:"from" jsonschema:"The left side of the bind."`
	To    string `json:"to,omitempty" jsonschema:"The right side of the bind: a path of the realm above, or a local path of the realm. Absent for a bind that leads above the caller."`
	Path  string `json:"path,omitempty" jsonschema:"The path after the step, in the realm that lends. Absent as to is."`
}

type explainOutput struct {
	Steps  []explainStep `json:"steps" jsonschema:"Each bind that the path takes, from the realm of the path up. A local path takes none."`
	End    string        `json:"end" jsonschema:"What the path leads to: server, set, not_found, unavailable, or above for a bind that leads above the caller."`
	Realm  string        `json:"realm,omitempty" jsonschema:"The realm of the server, as the caller writes it. Absent for the caller's own realm, for a service of the host, and when end is not server."`
	Daemon string        `json:"daemon,omitempty" jsonschema:"The daemon that serves, when the server is a daemon."`
	Task   string        `json:"task,omitempty" jsonschema:"The id of the task that serves, when the server is a task."`
	Name   string        `json:"name,omitempty" jsonschema:"The name that the server serves, or for a service of the host its name."`
	Rest   string        `json:"rest,omitempty" jsonschema:"What follows the name in the path, which goes to the server."`
	Reason string        `json:"reason,omitempty" jsonschema:"Why the path reaches no server, or why a call of it answers unavailable now."`
}

// cutRest cuts the given path path before its first part that has no form of a
// name, when that part and each after it can be a part of a rest. It gives path
// whole, and no rest, for any other path. A local path takes no call, so it has
// no rest.
func cutRest(path string) (names string, rest []string) {
	below, ok := strings.CutPrefix(path, "/")
	parts := strings.Split(below, "/")
	n := nameParts(parts)
	if !ok || n == 0 || n == len(parts) || slices.ContainsFunc(parts[n:], func(p string) bool { return !restPart(p) }) {
		return path, nil
	}
	return "/" + strings.Join(parts[:n], "/"), parts[n:]
}

// explanation is what explainNames finds of a path.
type explanation struct {
	explainOutput
	// passes says that a call of the path, with more parts after it, passes
	// the check of an endpoint: the server gets a first part below its name
	// that has the form of one, or one of a right side. With the end above,
	// the answer does not say it, but a call of the path shows it.
	passes bool
	// afterBind says that each part of the path is one that binds name, so that
	// a part that follows the path stands directly after them.
	afterBind bool
	// below is what to ask for the description of a right side that goes on
	// below a server, when the path reaches it. It is empty otherwise.
	below belowAsk
}

// belowAsk is a right side that goes on below a server, and the target that
// gives its description.
type belowAsk struct{ right, target string }

// explain answers Explain for caller, and returns as below what to ask for the
// description of a right side: see explanation. It names no realm above the base of the
// caller. As find does for a call, it follows the parts that have the form of a
// name, and takes what follows them as a part of the rest, below the endpoint.
func (l *Linker) explain(caller *child, in explainInput) (out explainOutput, below belowAsk, err error) {
	names, rest := cutRest(in.Path)
	p, err := paths.Parse(names)
	if err != nil {
		return explainOutput{}, belowAsk{}, service.Errorf(service.InvalidArgument, "%v", err)
	}
	found, err := l.explainNames(caller, in, p)
	out, below = found.explainOutput, found.below
	if err != nil || len(rest) == 0 {
		return out, below, err
	}
	_, noPath := paths.Parse(in.Path)
	refused := service.Errorf(service.InvalidArgument, "%v", noPath)
	for i := range out.Steps {
		// A step that leads above the caller has no path.
		if out.Steps[i].Path != "" {
			out.Steps[i].Path += "/" + strings.Join(rest, "/")
		}
	}
	switch out.End {
	case endServer:
		if !found.passes {
			return explainOutput{}, belowAsk{}, refused
		}
		out.Rest = strings.TrimPrefix(out.Rest+"/"+strings.Join(rest, "/"), "/")
	case endSet:
		// A set has no path with a part that is no name.
		out.End, out.Reason = endNotFound, "no bind holds "+in.Path
	case endAbove:
		if found.afterBind && !found.passes {
			return explainOutput{}, belowAsk{}, refused
		}
	case endUnavailable:
		if found.afterBind {
			return explainOutput{}, belowAsk{}, refused
		}
	}
	return out, below, nil
}

// explainNames answers Explain for the path p, which is in.Path up to its first
// part that has no form of a name.
func (l *Linker) explainNames(caller *child, in explainInput, p paths.Path) (out explanation, err error) {
	b, _ := base(caller)
	x := b
	if in.Realm != "" {
		if x, err = l.realmNamed(caller, in.Realm); err != nil {
			return explanation{}, err
		}
	}
	out.Steps = []explainStep{}
	parts := p.Parts()
	// A name of today in the first part is read as its path, as a request is.
	if !p.Local() {
		if key := todayKey(parts[0]); key != parts[0] && !l.heldSetOf(x).has(parts[0]) {
			parts = todayParts(key, parts[1:])
		}
	}
	var h *heldSet
	var r route
	// served says that the root has the service that the path leaves the binds
	// for, and named counts the parts of its path there.
	served, named := false, 0
	if !p.Local() {
		h = l.heldSetOf(x)
		r = h.tree().route(strings.Join(parts, "/"))
		if r.answer.Kind == paths.Outside {
			name, n := outside(r.answer.Rest)
			named = n
			served = n > 0 && l.root.t.lookup(name) != nil
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out.afterBind = len(r.steps) > 0 && r.kept() == 0
	if p.Local() {
		at := l.leadLocked(x, parts, len(parts), len(parts), false)
		l.explainLead(&out.explainOutput, b, at, in.Path)
		l.explainMet(&out.explainOutput, x, parts)
		out.passes = passesBelow(at.rest)
		return out, nil
	}
	id, hid, above, hidden := l.hiddenLocked(r)
	// A right side that goes on below a server holds the endpoint.
	var bound route
	below := false
	if h != nil {
		bound, below = l.boundBelowLocked(h.tree(), strings.Join(parts, "/"))
	}
	out.passes = below
	// A right side that leads to nothing is named, so that a wrong spelling is
	// read at once.
	defer func() {
		if to := rightSide(out.Steps); (out.End == endUnavailable || out.End == endNotFound) && to != "" && !strings.Contains(out.Reason, to) && l.leadsNowhereLocked(r) {
			out.Reason = to + " leads to nothing: " + out.Reason
		}
	}()
	at := x
	for _, s := range r.steps {
		for at != nil && at.path.Depth() > len(s.Realm) {
			at = at.parent
		}
		step := explainStep{From: s.Bind.Left.String()}
		if at != b {
			step.Realm = at.nameFrom(b)
		}
		// A maker's bind of the caller's own realm leads above it.
		if b != nil && at == b && !s.Bind.Own {
			out.Steps = append(out.Steps, step)
			out.End = endAbove
			if s, ok := r.local(); ok && !hidden {
				at := l.leadStepLocked(r, s)
				out.passes = out.passes || at.kind == paths.Server && passesBelow(at.rest)
			}
			return out, nil
		}
		step.To, step.Path = s.Bind.Right.String(), s.Path.String()
		out.Steps = append(out.Steps, step)
		// Each realm gives one step, and a realm below can hold the same left
		// side: the realm tells the step.
		if hidden && r.sets[len(s.Realm)].id == id {
			out.End, out.Reason = endUnavailable, "the bind of /"+hid+" is below /"+above+", which leads to a server and is no set"
			return out, nil
		}
	}
	// The server is asked for the description of a right side below it, unless
	// the path already has a reason.
	defer func() {
		if below && out.End == endServer && out.Reason == "" {
			out.below = belowAsk{out.Steps[r.deepest()].To, bound.target()}
		}
	}()
	if s, ok := r.local(); ok {
		at := l.leadStepLocked(r, s)
		out.passes = out.passes || passesBelow(at.rest)
		l.explainLead(&out.explainOutput, b, at, s.Path.String())
		// A realm that is gone has no bind to meet.
		id := r.sets[len(s.Realm)].id
		if from := l.realms[id]; from != nil || id == RootRealm {
			l.explainMet(&out.explainOutput, from, s.Path.Parts())
		}
		return out, nil
	}
	outside := r.answer.Kind == paths.Outside
	switch {
	case served && named < len(r.answer.Rest) && todayKey(strings.Join(r.answer.Rest[:named], "/")) != strings.Join(r.answer.Rest[:named], "/") && r.named > named:
		out.End, out.Reason = endUnavailable, "a bind leads to nothing"
	case served:
		out.passes = out.passes || passesBelow(r.answer.Rest[named:])
		out.End, out.Name, out.Rest = endServer, strings.Join(r.answer.Rest[:named], "/"), strings.Join(r.answer.Rest[named:], "/")
	case l.listLocked(h, parts).set:
		out.End = endSet
	case r.answer.Kind == paths.Unavailable || outside && len(r.steps) > 0:
		out.End, out.Reason = endUnavailable, "a bind leads to nothing"
	default:
		out.End, out.Reason = endNotFound, "no bind holds "+in.Path
	}
	return out, nil
}

// leadsNowhereLocked reports whether the right side of the first bind of r
// leads to nothing: to no server that is there and to no set. It reads the
// right side alone, and no part that follows it. The caller holds l.mu.
func (l *Linker) leadsNowhereLocked(r route) bool {
	first := r.steps[0]
	// A local right side is a way of the realm of the bind, whose left side
	// takes it. A given one is a path of the realm above.
	at, key := len(first.Realm), strings.Join(first.Bind.Left.Parts(), "/")
	if !first.Bind.Right.Local() {
		at, key = at-1, strings.Join(first.Bind.Right.Parts(), "/")
	}
	h := r.sets[at]
	way := h.tree().route(key)
	// The bind of the realm itself can be below a server, which says nothing
	// of its right side.
	if !first.Bind.Right.Local() {
		if _, _, _, hidden := l.hiddenLocked(way); hidden {
			return true
		}
	}
	if s, ok := way.local(); ok {
		lead := l.leadStepLocked(way, s)
		return lead.kind != paths.Server && !lead.set
	}
	if way.answer.Kind == paths.Outside {
		if name, n := outside(way.answer.Rest); n > 0 && l.root.t.lookup(name) != nil {
			return false
		}
	}
	return !l.listLocked(h, strings.Split(key, "/")).set
}

// passesBelow reports whether rest, the parts below a server's name, begins
// with a part that has the form of an endpoint.
func passesBelow(rest []string) bool { return len(rest) > 0 && validPart(rest[0]) }

// rightSide returns the right side of the first step, and "" with no step or
// none that says it.
func rightSide(steps []explainStep) string {
	if len(steps) == 0 {
		return ""
	}
	return steps[0].To
}

// explainLead sets the end of out from at, where the local path to leads. The
// path goes down from a realm at or below the base b. The caller holds l.mu.
func (l *Linker) explainLead(out *explainOutput, b *child, at lead, to string) {
	switch {
	case at.kind == paths.Server:
		out.End, out.Name, out.Rest = endServer, at.served, strings.Join(at.rest, "/")
		if at.realm != b {
			out.Realm = at.realm.nameFrom(b)
		}
		if at.daemon.isTask() {
			out.Task = at.daemon.id
		} else {
			out.Daemon = at.daemon.part
		}
		if l.servingTaskLocked(at.daemon) == "" {
			out.Reason = "the daemon has no task that runs"
		}
	case at.stopped:
		out.End, out.Reason = endUnavailable, "the daemon at "+to+" is stopped"
	case at.set:
		out.End = endSet
	case at.kind == paths.Unavailable:
		out.End, out.Reason = endUnavailable, "there is no daemon or realm at "+to
	default:
		out.End, out.Reason = endNotFound, "there is no daemon or realm at "+to
	}
}

// explainMet gives, for a local path of parts from x that leads to nothing, the
// bind that the path meets as the reason. The caller holds l.mu.
func (l *Linker) explainMet(out *explainOutput, x *child, parts []string) {
	if out.End != endUnavailable && out.End != endNotFound {
		return
	}
	var met *service.Error
	if errors.As(l.meetsBindLocked(x, parts), &met) {
		out.Reason = met.Message
	}
}
