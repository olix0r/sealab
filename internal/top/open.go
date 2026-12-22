package top

import "sealab/internal/rex"

// selectedLine returns the selected line of the tree.
func (v *view) selectedLine() (line, bool) {
	for _, l := range v.shown {
		if l.key == v.selected {
			return l, true
		}
	}
	return line{}, false
}

// doubleClick acts on a double click on row of the tree. tview gives the
// second of two quick clicks as a double click, also on another line: that
// click selects its line, as a click does, and opens nothing.
func (v *view) doubleClick(row int) {
	i := lineAt(row, len(v.shown))
	if i < 0 {
		return
	}
	if v.shown[i].key != v.selected {
		v.tree.Select(row, 0)
		return
	}
	v.openSelected(line.viewOf)
}

// viewOf returns the view that a line opens, or why the line opens none. A
// line that has no path has no spans.
func (l line) viewOf() (rex.View, string) {
	switch {
	case l.path == "":
		return rex.View{}, "this line has no spans: " + l.noPath
	case l.kind == taskLine:
		return rex.View{Kind: rex.Task, ID: l.name}, ""
	case l.kind == realmLine || l.kind == topLine:
		return rex.View{Kind: rex.Realm, ID: l.id}, ""
	}
	return rex.View{Kind: rex.Host}, ""
}

// openSelected opens the view of the selected line that of names: in a new
// pane of Rex when Rex is here, and in place of the tree when it is not. The
// line of a daemon stands for the task that it opens.
func (v *view) openSelected(of func(line) (rex.View, string)) {
	l, ok := v.selectedLine()
	if !ok {
		return
	}
	target, why := l.target(of)
	if why != "" {
		v.say(why)
		return
	}
	v.nav.open(target, v)
}

// target returns the view that of names for the line, or why there is none.
// The line of a daemon stands for the task that it opens.
func (l line) target(of func(line) (rex.View, string)) (rex.View, string) {
	if l.kind == daemonLine {
		if l.opens == nil {
			return rex.View{}, "this daemon has no task to open"
		}
		l = *l.opens
	}
	return of(l)
}

// traceOf returns the view of the trace of a task's line, or why the line
// opens none. A realm's line that stands for its one task too has the trace of
// that task.
func (l line) traceOf() (rex.View, string) {
	switch {
	case l.one != nil:
		return l.one.target(line.traceOf)
	case l.kind != taskLine:
		return rex.View{}, "this line is no task: t opens the trace of a task"
	case l.path == "":
		return rex.View{}, "this line has no spans: " + l.noPath
	case !rex.IsTraceID(l.trace):
		return rex.View{}, "the lists give no trace of this task"
	}
	return rex.View{Kind: rex.Trace, ID: l.trace}, ""
}

// usageOf returns the usage view of a line of a realm, of a task or of the line /,
// or why the line opens none. A line that has no path has no calls to count.
func (l line) usageOf() (rex.View, string) {
	switch {
	case l.path == "":
		return rex.View{}, "this line has no path to count: " + l.noPath
	case l.kind == taskLine:
		return rex.View{Kind: rex.UsageTask, ID: l.name}, ""
	case l.kind == realmLine || l.kind == topLine:
		return rex.View{Kind: rex.Usage, ID: l.id}, ""
	}
	return rex.View{Kind: rex.Usage}, ""
}

// say shows text in the line of status, or clears it when text is empty.
func (v *view) say(text string) {
	v.note = text
	v.noteFailed = false
	v.fillStatus()
}

// fail shows text in the line of status as a failure.
func (v *view) fail(text string) {
	v.note, v.noteFailed = text, true
	v.fillStatus()
}

// info says in the line of status what the row of the selected line shows in
// short: the detail of a daemon, the state of a task, and the network and the
// devices of each.
func (v *view) info() {
	l, ok := v.selectedLine()
	switch {
	case !ok:
	case l.detail != "":
		v.say(l.detail)
	case l.state != "":
		v.say(l.state)
	default:
		v.say("this line has no state")
	}
}

// kindWord is what the filter finds a daemon's line by: a daemon with a
// schedule shows "cron" in the column KIND, and is a daemon too.
func (l line) kindWord() string {
	switch {
	case l.kind == daemonLine && l.cron:
		return "daemon cron"
	case l.kind == daemonLine:
		return "daemon"
	}
	return ""
}
