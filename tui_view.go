package main

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"ofam.dev/ochazuke/core"
	"ofam.dev/ochazuke/ui"
	"ofam.dev/ochazuke/widgets/markdown"
	"ofam.dev/ochazuke/widgets/picker"
)

func osMkdirTempSmoke() (string, error) { return os.MkdirTemp("", "o-gh-smoke-*") }
func removeAllQuiet(dir string)         { _ = os.RemoveAll(dir) }

type geom struct {
	tableW, tableH, rows, detailH int
	side                          bool
}

func (env *Env) geometry(a *App, w, h int) geom {
	if w <= 0 || h <= 0 {
		w, h = 120, 32
	}
	body := h - 3
	if a.Typing {
		body--
	}
	body = max(body, 3)
	g := geom{tableW: w, tableH: body, detailH: body}
	if a.Detail {
		if w >= env.StackW {
			g.side = true
			g.tableW = int(math.Round(float64(max(0, w-1)) * a.Ratio))
		} else {
			g.tableH = int(math.Round(float64(max(0, body-1)) * a.Ratio))
			g.detailH = body - 1 - g.tableH
		}
	}
	g.rows = max(g.tableH-2, 1)
	return g
}

func textW(s string) int { return utf8.RuneCountInString(s) }

func textNode(t, tone string) ui.ViewNode {
	return ui.ViewNode{Kind: ui.KindText, Tone: tone, Props: map[string]any{"text": t}}
}

func clipText(s string, w int) string {
	if r := []rune(s); w > 1 && len(r) > w {
		return string(r[:w-1]) + "…"
	}
	return s
}

func (env *Env) view(s core.State) ui.ViewNode {
	a := appOf(s)
	w := s.Width
	if w <= 0 {
		w = 120
	}
	g := env.geometry(&a, s.Width, s.Height)
	grid := a.Grid.Copy()
	grid.PageSize = g.rows
	body := grid.View(nodeList)
	if a.Detail {
		axis := "horizontal"
		if !g.side {
			axis = "vertical"
		}
		body = ui.ViewNode{
			ID:       "body",
			Kind:     ui.KindSplit,
			Ratio:    a.Ratio,
			Gap:      1,
			Props:    map[string]any{"axis": axis},
			Children: []ui.ViewNode{body, env.detailNode(&a, g)},
		}
	}
	children := []ui.ViewNode{env.titleLine(&a, w), body}
	if a.Typing {
		children = append(children, a.inputNode())
	}
	children = append(children, a.infoLine(s, w), env.statusLine(&a, w))
	root := ui.ViewNode{ID: "root", Kind: ui.KindVStack, Children: []ui.ViewNode{
		{ID: "page", Kind: ui.KindVStack, Scope: "pr", Children: children},
	}}
	for _, m := range s.Modals {
		root.Children = append(root.Children, env.modalView(s, m))
	}
	return root
}

func (env *Env) titleLine(a *App, w int) ui.ViewNode {
	line := " o-gh "
	spans := []ui.ToneSpan{{From: 0, To: textW(line), Tone: "title"}}
	for _, id := range tabOrder {
		count := len(a.Data[id])
		if id == allCollection {
			count = len(allItems(a.Data))
		}
		label := fmt.Sprintf(" %s %d ", tabTitle(id), count)
		tone := "muted"
		if id == a.Tab {
			tone = "badge"
		}
		spans = append(spans, ui.ToneSpan{From: textW(line), To: textW(line) + textW(label), Tone: tone})
		line += label + " "
	}
	if a.Poll.Viewer != "" {
		tail := " @" + a.Poll.Viewer
		spans = append(spans, ui.ToneSpan{From: textW(line), To: textW(line) + textW(tail), Tone: "muted"})
		line += tail
	}
	n := textNode(clipText(line, w), "title")
	n.Props["spans"] = spans
	return n
}

func (a *App) inputNode() ui.ViewNode {
	label := "/ " + tabTitle(a.Tab) + " [" + string(a.Grid.MatchMode) + "]"
	line := a.Line
	line.Sync(a.Grid.Query)
	return ui.ViewNode{
		ID:        nodeFilter,
		Kind:      ui.KindInput,
		Focusable: true,
		Title:     label,
		Props: map[string]any{
			"value":       a.Grid.Query,
			"cursor":      line.Cursor,
			"placeholder": "type to filter · enter keeps · esc clears · tab match mode · ctrl+a/e/k/u/w edit",
		},
	}
}

func (a *App) infoLine(s core.State, w int) ui.ViewNode {
	var parts []string
	items := a.Grid.Items()
	pos := "no PRs"
	if len(items) > 0 {
		pos = fmt.Sprintf("row %d/%d", a.Grid.SelectedIdx+1, len(items))
	}
	if len(a.Grid.Rows) != len(items) {
		pos += fmt.Sprintf(" (%d of %d match)", len(items), len(a.Grid.Rows))
	}
	parts = append(parts, pos)
	tone := "muted"
	if a.Grid.Query != "" || a.Typing {
		parts = append(parts, fmt.Sprintf("filter %s %q", a.Grid.MatchMode, a.Grid.Query))
	}
	if a.Grid.FilterErr != "" {
		parts = append(parts, "regex error: "+a.Grid.FilterErr)
		tone = "error"
	}
	if a.SortIdx >= 0 && a.SortIdx < len(prSortKeys) {
		dir := "↑"
		if a.Grid.SortDir == 2 {
			dir = "↓"
		}
		parts = append(parts, "sort "+prSortKeys[a.SortIdx].title+" "+dir)
	}
	if a.Grid.GroupField != "" {
		parts = append(parts, "group "+a.Grid.GroupField)
	}
	if in := s.Input; in.Count != nil || len(in.Prefix) > 0 {
		p := strings.Join(in.Prefix, " ")
		if in.Count != nil {
			p = strconv.Itoa(*in.Count) + " " + p
		}
		parts = append(parts, "pending "+strings.TrimSpace(p))
	}
	return textNode(clipText(" "+strings.Join(parts, " · "), w), tone)
}

func (env *Env) statusLine(a *App, w int) ui.ViewNode {
	if a.Status != "" {
		return textNode(clipText(" "+oneLine(a.Status), w), a.Tone)
	}
	hint := " ? help · : commands · enter open · g v view · w/W watch · d d ignore · y y URL · g i inbox · / filter · o sort · g b group · tab collection · r refresh · q quit"
	return textNode(clipText(hint, w), "muted")
}

func (env *Env) detailNode(a *App, g geom) ui.ViewNode {
	it, ok := a.focusedItem()
	title := "PR Detail"
	src := "_no pull requests in this collection_"
	if ok {
		title = it.Key
		src = viewText(it)
	}
	m := markdown.New(title, src)
	m.Offset = a.DetailOff
	m.PageSize = max(g.detailH-2, 1)
	return m.View("detail")
}

func (env *Env) modalView(s core.State, f core.Frame) ui.ViewNode {
	switch f.ID {
	case modalPalette:
		m, _ := f.Data.(*picker.Model)
		if m == nil {
			break
		}
		return ui.ViewNode{
			ID:    "palette.overlay",
			Kind:  ui.KindOverlay,
			Scope: "palette",
			Title: "Command palette · " + string(m.MatchMode),
			Props: map[string]any{"widthPct": 70, "heightPct": 70},
			Children: []ui.ViewNode{
				m.View(modalPalette),
				textNode("enter runs · esc closes · tab match mode · ↑↓ move · ctrl+a/e/k/u/w edit", "muted"),
			},
		}
	case modalHelp:
		off, _ := f.Data.(int)
		lines := env.helpLines()
		off = min(max(off, 0), len(lines))
		return ui.ViewNode{
			ID:        modalHelp,
			Kind:      ui.KindOverlay,
			Scope:     "help",
			Focusable: true,
			Title:     "Help · active key bindings",
			Props:     map[string]any{"widthPct": 80, "heightPct": 85},
			Children:  []ui.ViewNode{textNode(strings.Join(lines[off:], "\n"), "text")},
		}
	case modalViewer:
		v, ok := f.Data.(viewerData)
		if !ok {
			break
		}
		m := markdown.New(v.Title, v.Source)
		m.Offset = v.Offset
		m.PageSize = max(s.Height*9/10-4, 1)
		node := m.View(modalViewer)
		node.Scope = "viewer"
		return ui.ViewNode{
			ID:    "viewer.overlay",
			Kind:  ui.KindOverlay,
			Scope: "viewer",
			Title: v.Title,
			Props: map[string]any{"widthPct": 90, "heightPct": 90},
			Children: []ui.ViewNode{
				node,
				textNode("j/k scroll · space/ctrl+f page · g g/G top/bottom · esc/q closes", "muted"),
			},
		}
	}
	return ui.ViewNode{ID: f.ID + ".overlay", Kind: ui.KindOverlay, Children: []ui.ViewNode{textNode(f.ID, "muted")}}
}

// --- live keybinding help ---------------------------------------------------

type keyHelp struct{ Keys, Command, Desc string }

var helpSections = []struct {
	mode, title string
	chain       []core.ContextFrame
}{
	{"normal", "PRs table", []core.ContextFrame{{Scope: "pr"}, {Scope: "app"}}},
	{"input", "Filter input (/)", []core.ContextFrame{{Scope: "pr"}, {Scope: "app"}}},
	{"palette", "Command palette (:)", []core.ContextFrame{{Scope: "palette"}, {Scope: "app"}}},
	{"viewer", "PR Viewer (v / g v)", []core.ContextFrame{{Scope: "viewer"}, {Scope: "app"}}},
	{"help", "Help", []core.ContextFrame{{Scope: "help"}, {Scope: "app"}}},
}

var classSamples = map[string]string{
	core.ClassDigit0:    "0",
	core.ClassDigit:     "5",
	core.ClassAlpha:     "x",
	core.ClassPrintable: "x",
	core.ClassPaste:     core.PasteKey,
	core.ClassAny:       "x",
}

func resolveWinner(km *core.Keymap, chain []core.ContextFrame, mode string, keys []string) *core.Binding {
	in := core.InputState{}
	for i, k := range keys {
		res := km.Resolve(core.KeyQuery{Chain: chain, Mode: mode, Input: in, Key: k, Text: k})
		in = res.Input
		last := i == len(keys)-1
		switch {
		case !last && res.Outcome == core.Pending:
		case last && (res.Outcome == core.Matched || res.Outcome == core.PushedLayer):
			return res.Trace.Winner
		case last && res.Outcome == core.Pending && res.Trace.Winner != nil:
			return res.Trace.Winner
		default:
			return nil
		}
	}
	return nil
}

func (env *Env) activeBindings(mode string, chain []core.ContextFrame) []keyHelp {
	var out []keyHelp
	seen := map[string]bool{}
	for _, bd := range env.Bindings {
		if bd.Hidden || bd.Unbind || (bd.Mode != mode && bd.Mode != "") || (bd.Command == "" && bd.Layer == nil) {
			continue
		}
		keys, label := bd.Keys, strings.Join(bd.Keys, " ")
		if len(keys) == 0 {
			sample, ok := classSamples[bd.Class]
			if !ok {
				continue
			}
			keys, label = []string{sample}, "‹"+bd.Class+"›"
			if bd.Class == core.ClassDigit0 {
				label = "0"
			}
		}
		if seen[label] {
			continue
		}
		win := resolveWinner(env.Km, chain, mode, keys)
		if win == nil || win.Command != bd.Command || strings.Join(win.Keys, " ") != strings.Join(bd.Keys, " ") || win.Class != bd.Class || win.Scope != bd.Scope {
			continue
		}
		seen[label] = true
		desc := bd.Hint
		if spec, ok := env.Km.Commands.Lookup(bd.Command); ok && spec.Description != "" {
			desc = spec.Description
		}
		out = append(out, keyHelp{Keys: label, Command: bd.Command, Desc: desc})
	}
	return out
}

func keysByCommand(env *Env, mode string) map[string][]string {
	out := map[string][]string{}
	seen := map[string]bool{}
	for _, sec := range helpSections {
		if sec.mode != mode {
			continue
		}
		for _, k := range env.activeBindings(mode, sec.chain) {
			if !seen[k.Command+"|"+k.Keys] {
				seen[k.Command+"|"+k.Keys] = true
				out[k.Command] = append(out[k.Command], k.Keys)
			}
		}
	}
	return out
}

func (env *Env) helpLines() []string {
	var lines []string
	for _, sec := range helpSections {
		bs := env.activeBindings(sec.mode, sec.chain)
		if len(bs) == 0 {
			continue
		}
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, sec.title)
		for _, k := range bs {
			lines = append(lines, fmt.Sprintf("  %-12s %s  (%s)", k.Keys, k.Desc, k.Command))
		}
	}
	lines = append(lines, "",
		"Bindings, theme and settings load from $XDG_CONFIG_HOME/o-gh or ~/.config/o-gh.",
		"Data lives in $O_GH_DATA, $XDG_DATA_HOME/o-gh or ~/.local/share/o-gh.")
	for _, n := range env.Notes {
		lines = append(lines, "config: "+n)
	}
	return lines
}
