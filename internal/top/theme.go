package top

import (
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// The views have the terminal's own background and text color, so that each
// looks like the panes beside it, on a light theme too. The default of tview
// is white on black. The zero Theme holds tcell.ColorDefault in each field.
func init() { tview.Styles = tview.Theme{} }

// selectedStyle is the style of the selected line of a table. A table with
// none swaps the two colors of the line, and with the terminal's own colors
// both are ColorDefault: the swap shows nothing.
var selectedStyle = tcell.StyleDefault.Reverse(true)
