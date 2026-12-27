package top

import (
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// The views have the terminal's own background and text color, so that each
// looks like the panes beside it, on a light theme too. The default of tview
// is white on black. The zero Theme holds tcell.ColorDefault in each field.
func init() { tview.Styles = tview.Theme{} }

// role says what a thing means, and not what it looks like. This file is the
// one place that names a color: a view takes a style from a role.
//
// A color is the index of the terminal's palette, from 1 to 6, so that the
// theme of the terminal decides what it looks like, in a dark pane and in a
// light one. The indexes 0, 7, 8 and 15 are left out: in some themes they are
// close to the background. Never write a color as RGB here.
//
// When a thing fits two roles, the first of failed, warning, running, model,
// tool, place and quiet wins.
type role int

const (
	// roleFailed is a task, a span or a call that failed, and an error in the
	// line of status.
	roleFailed role = iota
	// roleWarning is what a person should know and what is no failure: output
	// that was cut, a store that dropped rows, a read that starts again.
	roleWarning
	// roleRunning is what runs now.
	roleRunning
	// roleModel is a call of a model and the name of a model.
	roleModel
	// roleTool is a call of a tool or of a service.
	roleTool
	// rolePlace is the name of a realm.
	rolePlace
	// roleQuiet is what is there to look up and not to read first: the times
	// of the spans, the head of a table, what ended well, the zeros and the
	// "-" of an empty cell. The name of a line, with its id and the lines of
	// the tree, is one cell and has the role of its line, but for a shared
	// name, whose two halves have a role each.
	roleQuiet
	// roleStrong is the title of a view, the line / and the name of the thing that
	// the view shows.
	roleStrong
	// roleKey is a key in the line of status.
	roleKey
	// roleSelected is the selected line. The whole line has this one style,
	// so that no color in it is hard to read.
	roleSelected
)

// The indexes of the palette that the roles use.
const (
	paletteRed     = 1
	paletteGreen   = 2
	paletteYellow  = 3
	paletteBlue    = 4
	paletteMagenta = 5
	paletteCyan    = 6
)

// ink is the style of a text in the color with the index of the palette.
func ink(index int) tcell.Style {
	return tcell.StyleDefault.Foreground(tcell.PaletteColor(index))
}

// roles holds the style of each role.
var roles = [...]tcell.Style{
	roleFailed:   ink(paletteRed),
	roleWarning:  ink(paletteYellow),
	roleRunning:  ink(paletteGreen),
	roleModel:    ink(paletteMagenta),
	roleTool:     ink(paletteCyan),
	rolePlace:    ink(paletteBlue),
	roleQuiet:    tcell.StyleDefault.Dim(true),
	roleStrong:   tcell.StyleDefault.Bold(true),
	roleKey:      tcell.StyleDefault.Reverse(true),
	roleSelected: tcell.StyleDefault.Reverse(true),
}

// styleOf returns the style of a role.
func styleOf(r role) tcell.Style { return roles[r] }

// textStyle is the style of what has no role: the terminal's own text color.
var textStyle = tcell.StyleDefault

// selectedStyle is the style of the selected line of a table. A table with
// none swaps the two colors of the line, and with the terminal's own colors
// both are ColorDefault: the swap shows nothing.
var selectedStyle = styleOf(roleSelected)

// modelStyles are the colors of the models of a view, from the model with the
// most output: the first is the role model. A color of this list says nothing
// of failure, so red is not in it.
var modelStyles = []tcell.Style{
	roles[roleModel], ink(paletteCyan), ink(paletteBlue), ink(paletteGreen), ink(paletteYellow),
}

// modelStyle returns the style of the model with the rank, counted from 0 by
// output: the text color after the fifth.
func modelStyle(rank int) tcell.Style {
	if rank < len(modelStyles) {
		return modelStyles[rank]
	}
	return textStyle
}

// strongTitle returns the title of a box in the style of the role strong. The
// text must pass cell first: a title with a "[" that cell did not guard would
// read as a tag.
func strongTitle(title string) string { return "[::b]" + title }

// paint returns text, which has passed cell, in the color of the role failed.
func paint(text string) string { return "[maroon]" + text + "[-]" }

// inPlace returns text, which has passed cell, in the style of the role place,
// for a part of a cell that has another style. It drops the dim of that style.
func inPlace(text string) string { return "[navy::D]" + text + "[-::-]" }

// stateRole returns the role of the state of a task, or false for a state
// that has none.
func stateRole(state string) (role, bool) {
	switch state {
	case "running":
		return roleRunning, true
	case "failed":
		return roleFailed, true
	case "exited", "stopped":
		return roleQuiet, true
	}
	return 0, false
}

// quietText says that text is a zero, as "0", "0%", "0:00:00" or "0 B", or
// the "-" of an empty cell.
func quietText(text string) bool {
	return text == "-" || text != "" && strings.Trim(text, "0:.% B") == "" && strings.Contains(text, "0")
}

// withoutColor returns style with its attributes and no color.
func withoutColor(style tcell.Style) tcell.Style {
	_, _, attr := style.Decompose()
	return textStyle.Attributes(attr)
}
