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
	v.openSelected()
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

// openSelected opens the view of the selected line: in a new pane of Rex
// when Rex is here, and in place of the tree when it is not.
func (v *view) openSelected() {
	l, ok := v.selectedLine()
	if !ok {
		return
	}
	target, why := l.viewOf()
	if why != "" {
		v.say(why)
		return
	}
	v.nav.open(target, v.say)
}

// say shows text in the line of status, or clears it when text is empty.
func (v *view) say(text string) {
	v.note = text
	v.fillStatus()
}
