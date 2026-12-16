package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"ofam.dev/ochazuke/config"
	"ofam.dev/ochazuke/core"
	otea "ofam.dev/ochazuke/tea"
	"ofam.dev/ochazuke/ui"
	"ofam.dev/ochazuke/widgets/input"
	"ofam.dev/ochazuke/widgets/markdown"
	"ofam.dev/ochazuke/widgets/picker"
	"ofam.dev/ochazuke/widgets/table"
)

//go:embed testdata/poll.json
var smokePollFixture []byte

// Frame, node and modal IDs.
const (
	pageID       = "gh"
	nodeList     = "list"
	nodeFilter   = "filter"
	modalPalette = "palette"
	modalHelp    = "help"
	modalViewer  = "viewer"

	allCollection = "all"
)

// Collection tabs in TUI order.
var tabOrder = []string{Mine, Reviews, OncallReviews, Watched, Ignored, allCollection}

func tabTitle(id string) string {
	if id == allCollection {
		return "All"
	}
	if c, ok := collectionByID(id); ok {
		return c.Title
	}
	return id
}

// modes are the TUI's input modes.
var tuiModes = []core.Mode{
	{Name: "normal"},
	{Name: "input"},
	{Name: "palette"},
	{Name: "help"},
	{Name: "viewer"},
}

type sortSpec struct{ field, title string }

var prSortKeys = []sortSpec{
	{"updated_at", "Updated"},
	{"key", "PR"},
	{"title", "Title"},
	{"author", "Author"},
	{"ci", "CI"},
	{"review", "Review"},
}

var prGroupFields = []string{"", "repo", "author", "ci", "status"}

type viewerData struct {
	Title  string
	Source string
	Offset int
}

// App is the TUI page state, kept by value in the page frame's Data.
type App struct {
	Tab       string // Mine, Reviews, OncallReviews, Watched, Ignored, all
	Data      Collections
	Poll      Poll
	Grid      table.Model
	Line      input.Line
	SortIdx   int // -1 = default order
	GroupIdx  int // index into prGroupFields
	Typing    bool
	Detail    bool
	Ratio     float64
	DetailOff int
	detailKey string
	Now       time.Time
	Status    string
	Tone      string
}

func (a App) clone() App {
	a.Grid = a.Grid.Copy()
	a.Line.Text = slices.Clone(a.Line.Text)
	return a
}

func appOf(s core.State) App {
	a, _ := s.Pages[pageID].Data.(App)
	return a
}

func withApp(s core.State, a App) core.State {
	f := s.Pages[pageID]
	f.Data = a
	s.Pages = maps.Clone(s.Pages)
	s.Pages[pageID] = f
	return s
}

func (a *App) note(msg string) { a.Status, a.Tone = msg, "success" }
func (a *App) info(msg string) { a.Status, a.Tone = msg, "info" }
func (a *App) warn(msg string) { a.Status, a.Tone = msg, "warning" }
func (a *App) fail(msg string) { a.Status, a.Tone = msg, "error" }

func (a *App) tabItems() []Item {
	if a.Tab == allCollection {
		return allItems(a.Data)
	}
	return a.Data[a.Tab]
}

func (a *App) focusedItem() (Item, bool) {
	row, ok := a.Grid.FocusedRow()
	if !ok {
		return Item{}, false
	}
	for _, it := range a.tabItems() {
		if rowIDPfx+it.Key == row.ID {
			return it, true
		}
	}
	return Item{}, false
}

func focusRow(g *table.Model, id string) bool {
	for i, it := range g.Items() {
		if !it.Header && it.Row.ID == id {
			g.SelectedIdx = i
			g.Focused()
			return true
		}
	}
	return false
}

func prTableColumns() []table.Column {
	return []table.Column{
		{Key: "key", Title: "PR", Width: 24},
		{Key: "title", Title: "Title"},
		{Key: "author", Title: "Author", Width: 14},
		{Key: "ci", Title: "CI", Width: 8},
		{Key: "review", Title: "Review", Width: 18},
		{Key: "updated", Title: "Updated", Width: 7, Align: "right"},
	}
}

func prTableRows(items []Item, now time.Time) []table.Row {
	out := make([]table.Row, 0, len(items))
	for _, it := range items {
		cells := prCells(it, now)
		id := rowIDPfx + it.Key
		out = append(out, table.Row{
			ID:  id,
			Ref: &core.Ref{Kind: "gh.pr", ID: id},
			Cells: map[string]any{
				"key":        cells[0],
				"title":      cells[1],
				"author":     cells[2],
				"ci":         cells[3],
				"review":     cells[4],
				"updated":    cells[5],
				"repo":       it.Repo,
				"status":     strings.ToLower(it.Status),
				"updated_at": it.Updated,
				"url":        it.URL,
			},
			Unread: it.CI == "fail",
		})
	}
	return out
}

// Env is the TUI session environment shared by handlers and view.
type Env struct {
	Tool     *Tool
	Km       *core.Keymap
	Bindings []core.Binding
	Specs    []core.CommandSpec
	Theme    ui.Theme
	Match    table.MatchMode
	Ratio    float64
	StackW   int
	Detail   bool
	Refresh  time.Duration
	Notes    []string
}

func newEnv(t *Tool) *Env {
	cfg := t.appCfg
	if cfg.Settings == nil {
		cfg = loadAppConfig(configDir())
	}
	env := &Env{
		Tool:   t,
		Theme:  ui.DefaultDarkTheme(),
		Notes:  slices.Clone(cfg.Notes),
		Detail: cfg.Settings.Bool("view.detail", true),
		Ratio:  min(max(cfg.Settings.Float("detailRatio", 0.52), 0.2), 0.8),
		StackW: cfg.Settings.Int("stackWidth", 110),
	}
	if cfg.Theme != nil {
		env.Theme = *cfg.Theme
	}
	switch m := table.MatchMode(cfg.Settings.String("matchMode", "substring")); m {
	case table.MatchSubstring, table.MatchFuzzy, table.MatchRegex:
		env.Match = m
	default:
		env.Match = table.MatchSubstring
	}
	env.Refresh = t.config().MaxAge
	if env.Refresh < 10*time.Second {
		env.Refresh = 10 * time.Second
	}
	env.Specs = commandSpecs()
	for _, d := range config.CheckBindings(tuiModes, cfg.Bindings, env.Specs...) {
		if d.Severity == config.SevError {
			env.Notes = append(env.Notes, fmt.Sprintf("bindings.json #%d: %s", d.Index, d.Message))
		}
	}
	env.Bindings = config.MergeBindings(defaultBindings(), cfg.Bindings)
	km, err := core.NewKeymap(tuiModes, env.Bindings, env.Specs...)
	if err != nil && len(env.Notes) == 0 {
		env.Notes = append(env.Notes, "bindings: "+strings.ReplaceAll(err.Error(), "\n", "; "))
	}
	env.Km = km
	return env
}

// --- commands and bindings --------------------------------------------------

func commandSpecs() []core.CommandSpec {
	user := func(id, desc string) core.CommandSpec {
		return core.CommandSpec{ID: id, Description: desc, Tags: []string{"user"}}
	}
	internal := func(id, desc string) core.CommandSpec { return core.CommandSpec{ID: id, Description: desc} }
	specs := []core.CommandSpec{
		user("pr.open", "Open the focused PR in the browser"),
		user("pr.open-files", "Open the focused PR's changed files in the browser"),
		user("pr.show", "Read the focused PR full screen as Markdown"),
		user("pr.yank-url", "Copy the focused PR's URL to the clipboard"),
		user("pr.yank-branch", "Copy the focused PR's head branch to the clipboard"),
		user("pr.watch", "Watch the focused PR"),
		user("pr.unwatch", "Stop watching the focused PR"),
		user("pr.ignore", "Ignore the focused PR"),
		user("pr.unignore", "Stop ignoring the focused PR"),
		user("pr.checkout", "Check out the focused PR branch with gh pr checkout"),
		user("pr.send-to-inbox", "Send the focused PR to the mtm inbox"),
		user("pr.refresh", "Poll GitHub now and reload all collections"),
		user("tab.next", "Switch to the next PR collection"),
		user("tab.prev", "Switch to the previous PR collection"),
		user("tab.mine", "Switch to Mine collection"),
		user("tab.reviews", "Switch to My Reviews collection"),
		user("tab.oncall", "Switch to On-call reviews collection"),
		user("tab.watched", "Switch to Watched collection"),
		user("tab.ignored", "Switch to Ignored collection"),
		user("tab.all", "Switch to All PRs"),
		user("filter.open", "Filter the PR table"),
		user("filter.mode.cycle", "Cycle filter match mode: substring, fuzzy, regex"),
		user("filter.clear", "Clear the filter"),
		user("sort.cycle", "Sort by the next column"),
		user("sort.reverse", "Reverse the sort direction"),
		user("group.cycle", "Group PRs by repo, author, CI, status, or none"),
		user("detail.toggle", "Show or hide the Markdown detail pane"),
		user("detail.scroll.down", "Scroll the detail pane down"),
		user("detail.scroll.up", "Scroll the detail pane up"),
		user("split.grow", "Widen the table next to the detail pane"),
		user("split.shrink", "Narrow the table next to the detail pane"),
		user("palette.open", "Open the command palette"),
		user("help.open", "Show active key bindings"),
		user("app.close", "Quit o-gh"),

		internal("input.accept", "Keep the filter and return to the table"),
		internal("input.cancel", "Clear the filter and return to the table"),
		internal(input.CmdInsert, "Type into the filter"),
		internal("palette.insert", "Type into the palette query"),
		internal("palette.backspace", "Delete the last palette character"),
		internal("palette.close", "Close the palette"),
		internal(picker.CmdConfirm, "Run the highlighted command"),
		internal(picker.CmdModeCycle, "Cycle the palette match mode"),
		internal("help.close", "Close help"),
		internal("viewer.close", "Close the PR viewer"),
		internal("data.poll", "Periodic reload"),
	}
	return append(specs, input.ReadlineSpecs()...)
}

func bind(mode, keys, cmd, hint string) core.Binding {
	return core.Binding{Mode: mode, Keys: strings.Fields(keys), Command: cmd, Hint: hint}
}

func bindClass(mode, cls, cmd string, args map[string]any, hint string) core.Binding {
	return core.Binding{Mode: mode, Class: cls, Command: cmd, Args: args, Hint: hint}
}

var rowMotions = []string{
	"motion.down", "motion.up", "motion.top", "motion.bottom",
	"motion.page.down", "motion.page.up", "motion.half.down", "motion.half.up",
}

func standardMotions(mode string) []core.Binding {
	var out []core.Binding
	for _, bd := range core.StandardBindings(mode) {
		if slices.Contains(rowMotions, bd.Command) || bd.Command == core.CmdCountPush {
			out = append(out, bd)
		}
	}
	return out
}

func defaultBindings() []core.Binding {
	text := map[string]any{"text": "$text"}
	out := []core.Binding{
		bind("normal", "enter", "pr.open", "open PR"),
		bind("normal", "g f", "pr.open-files", "open files"),
		bind("normal", "g v", "pr.show", "view PR"),
		bind("normal", "v", "pr.show", "view PR"),
		bind("normal", "y y", "pr.yank-url", "copy URL"),
		bind("normal", "y b", "pr.yank-branch", "copy branch"),
		bind("normal", "w", "pr.watch", "watch"),
		bind("normal", "W", "pr.unwatch", "unwatch"),
		bind("normal", "d d", "pr.ignore", "ignore"),
		bind("normal", "u", "pr.unignore", "unignore"),
		bind("normal", "g c", "pr.checkout", "checkout"),
		bind("normal", "g i", "pr.send-to-inbox", "send to inbox"),
		bind("normal", "r", "pr.refresh", "refresh"),
		bind("normal", "ctrl+l", "pr.refresh", "refresh"),
		bind("normal", "tab", "tab.next", "next collection"),
		bind("normal", "shift+tab", "tab.prev", "prev collection"),
		bind("normal", "/", "filter.open", "filter"),
		bind("normal", "alt+m", "filter.mode.cycle", "match mode"),
		bind("normal", "esc", "filter.clear", "clear filter"),
		bind("normal", "o", "sort.cycle", "sort"),
		bind("normal", "O", "sort.reverse", "reverse sort"),
		bind("normal", "g b", "group.cycle", "group by"),
		bind("normal", "p", "detail.toggle", "detail pane"),
		bind("normal", "ctrl+w j", "detail.scroll.down", "scroll detail down"),
		bind("normal", "ctrl+w k", "detail.scroll.up", "scroll detail up"),
		bind("normal", "ctrl+w >", "split.grow", "wider table"),
		bind("normal", "ctrl+w <", "split.shrink", "narrower table"),
		bind("normal", ":", "palette.open", "commands"),
		bind("normal", "?", "help.open", "help"),
		bind("normal", "q", "app.close", "quit"),
	}
	out = append(out, standardMotions("normal")...)
	out = append(out,
		bindClass("input", core.ClassPrintable, input.CmdInsert, text, "type"),
		bindClass("input", core.ClassPaste, input.CmdInsert, text, "paste"),
		bind("input", "enter", "input.accept", "keep filter"),
		bind("input", "esc", "input.cancel", "clear filter"),
		bind("input", "tab", "filter.mode.cycle", "match mode"),
		bind("input", "alt+m", "filter.mode.cycle", "match mode"),
		bind("input", "down", "motion.down", "next row"),
		bind("input", "ctrl+n", "motion.down", "next row"),
		bind("input", "up", "motion.up", "previous row"),
		bind("input", "ctrl+p", "motion.up", "previous row"),

		bindClass("palette", core.ClassPrintable, "palette.insert", text, "type"),
		bindClass("palette", core.ClassPaste, "palette.insert", text, "paste"),
		bind("palette", "backspace", "palette.backspace", "delete"),
		bind("palette", "enter", picker.CmdConfirm, "run"),
		bind("palette", "esc", "palette.close", "close"),
		bind("palette", "tab", picker.CmdModeCycle, "match mode"),
		bind("palette", "alt+m", picker.CmdModeCycle, "match mode"),
		bind("palette", "down", "motion.down", "next"),
		bind("palette", "ctrl+n", "motion.down", "next"),
		bind("palette", "up", "motion.up", "previous"),
		bind("palette", "ctrl+p", "motion.up", "previous"),

		bind("viewer", "esc", "viewer.close", "close"),
		bind("viewer", "q", "viewer.close", "close"),
		bind("viewer", "enter", "viewer.close", "close"),
		bind("viewer", "space", "motion.page.down", "page down"),

		bind("help", "esc", "help.close", "close"),
		bind("help", "q", "help.close", "close"),
		bind("help", "?", "help.close", "close"),
	)
	// Full Readline editing in every text mode; mode-specific keys win clashes.
	for _, mode := range []string{"input", "palette"} {
		taken := map[string]bool{}
		for _, bd := range out {
			if bd.Mode == mode && len(bd.Keys) > 0 {
				taken[strings.Join(bd.Keys, " ")] = true
			}
		}
		for _, rb := range input.ReadlineBindings(mode, "") {
			if k := strings.Join(rb.Keys, " "); !taken[k] {
				taken[k] = true
				out = append(out, rb)
			}
		}
	}
	out = append(out, standardMotions("viewer")...)
	return append(out, standardMotions("help")...)
}

// --- loading and rebuilding -------------------------------------------------

func (env *Env) load(a *App, fresh bool) {
	cfg := env.Tool.config()
	cs, p, err := env.Tool.collect(context.Background(), cfg, fresh)
	if err != nil {
		a.fail("poll: " + err.Error())
		return
	}
	a.Data, a.Poll, a.Now = cs, p, env.Tool.now()
	env.rebuild(a)
}

func (env *Env) rebuild(a *App) {
	keep, hasKeep := a.Grid.FocusedRow()
	a.Grid.Columns = prTableColumns()
	a.Grid.Rows = prTableRows(a.tabItems(), a.Now)
	if hasKeep {
		focusRow(&a.Grid, keep.ID)
	}
	a.Grid.Focused()
}

// --- engine handlers --------------------------------------------------------

type appFn func(s core.State, a *App, c core.Command) (core.State, []core.Effect)

func (env *Env) wrap(f appFn) core.Handler {
	return func(s core.State, c core.Command) core.StepResult {
		a := appOf(s).clone()
		a.Status, a.Tone = "", ""
		a.Grid.PageSize = env.geometry(&a, s.Width, s.Height).rows
		s, effects := f(s, &a, c)
		env.afterStep(&a)
		return core.Next(withApp(s, a), effects...)
	}
}

func (env *Env) afterStep(a *App) {
	key := a.Tab + ":"
	if r, ok := a.Grid.FocusedRow(); ok {
		key += r.ID
	}
	if key != a.detailKey {
		a.detailKey, a.DetailOff = key, 0
	}
}

func setPage(s core.State, mode, focus string) core.State {
	f := s.Pages[pageID]
	f.Mode, f.FocusID = mode, focus
	s.Pages = maps.Clone(s.Pages)
	s.Pages[pageID] = f
	return s
}

func openModal(s core.State, id, mode string, data any) core.State {
	s = closeModal(s, id)
	s.Modals = append(slices.Clone(s.Modals), core.Frame{ID: id, Kind: core.FrameModal, Mode: mode, FocusID: id, Data: data})
	return s
}

func closeModal(s core.State, id string) core.State {
	if i := slices.IndexFunc(s.Modals, func(f core.Frame) bool { return f.ID == id }); i >= 0 {
		ms := slices.Clone(s.Modals)
		s.Modals = slices.Delete(ms, i, i+1)
	}
	return s
}

func modalData(s core.State, id string) any {
	for _, f := range s.Modals {
		if f.ID == id {
			return f.Data
		}
	}
	return nil
}

func setModalData(s core.State, id string, data any) core.State {
	for i, f := range s.Modals {
		if f.ID == id {
			ms := slices.Clone(s.Modals)
			ms[i].Data = data
			s.Modals = ms
			return s
		}
	}
	return s
}

func topModalID(s core.State) string {
	if len(s.Modals) == 0 {
		return ""
	}
	return s.Modals[len(s.Modals)-1].ID
}

func dispatch(cmd core.Command) core.Effect {
	return core.CustomEffect{Kind: "dispatch", Data: cmd}
}

func newEngine(env *Env) *core.Engine {
	e := core.NewEngine(env.Km)
	reg := func(id string, f appFn) { e.Handle(id, env.wrap(f)) }

	for _, id := range rowMotions {
		reg(id, env.handleMotion)
	}
	for _, id := range input.ReadlineCommandIDs() {
		reg(id, env.handleReadline)
	}
	reg(input.CmdInsert, env.handleFilterInsert)
	reg("input.accept", func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
		a.Typing = false
		return setPage(s, "normal", nodeList), nil
	})
	reg("input.cancel", func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
		a.Typing = false
		a.Grid.Query = ""
		a.Line.Set("")
		a.Grid.Focused()
		return setPage(s, "normal", nodeList), nil
	})
	reg("filter.open", func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
		a.Typing = true
		a.Line.Sync(a.Grid.Query)
		return setPage(s, "input", nodeFilter), nil
	})
	reg("filter.clear", func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
		if a.Grid.Query != "" {
			a.Grid.Query = ""
			a.Line.Set("")
			a.Grid.Focused()
			a.info("filter cleared")
		}
		return s, nil
	})
	reg("filter.mode.cycle", func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
		switch a.Grid.MatchMode {
		case table.MatchSubstring:
			a.Grid.MatchMode = table.MatchFuzzy
		case table.MatchFuzzy:
			a.Grid.MatchMode = table.MatchRegex
		default:
			a.Grid.MatchMode = table.MatchSubstring
		}
		a.Grid.Focused()
		a.info("match mode: " + string(a.Grid.MatchMode))
		return s, nil
	})
	reg("sort.cycle", func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
		a.SortIdx++
		if a.SortIdx >= len(prSortKeys) {
			a.SortIdx = -1
			a.Grid.SortField = ""
			a.Grid.SortDir = table.SortNone
			a.info("sort: default")
		} else {
			sk := prSortKeys[a.SortIdx]
			a.Grid.SortField = sk.field
			a.Grid.SortDir = table.SortAsc
			if sk.field == "updated_at" {
				a.Grid.SortDir = table.SortDesc
			}
			a.info("sort: " + sk.title)
		}
		a.Grid.Focused()
		return s, nil
	})
	reg("sort.reverse", func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
		if a.SortIdx < 0 {
			a.SortIdx = 0
			a.Grid.SortField = prSortKeys[0].field
			a.Grid.SortDir = table.SortAsc
		} else if a.Grid.SortDir == table.SortAsc {
			a.Grid.SortDir = table.SortDesc
		} else {
			a.Grid.SortDir = table.SortAsc
		}
		a.Grid.Focused()
		a.info("sort reversed")
		return s, nil
	})
	reg("group.cycle", func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
		a.GroupIdx = (a.GroupIdx + 1) % len(prGroupFields)
		a.Grid.GroupField = prGroupFields[a.GroupIdx]
		a.Grid.Focused()
		if a.Grid.GroupField == "" {
			a.info("grouping: off")
		} else {
			a.info("grouped by " + a.Grid.GroupField)
		}
		return s, nil
	})

	switchTab := func(tab string) appFn {
		return func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
			a.Tab = tab
			env.rebuild(a)
			a.info(tabTitle(tab))
			return s, nil
		}
	}
	reg("tab.next", func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
		idx := slices.Index(tabOrder, a.Tab)
		a.Tab = tabOrder[(idx+1)%len(tabOrder)]
		env.rebuild(a)
		return s, nil
	})
	reg("tab.prev", func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
		idx := slices.Index(tabOrder, a.Tab)
		a.Tab = tabOrder[(idx-1+len(tabOrder))%len(tabOrder)]
		env.rebuild(a)
		return s, nil
	})
	reg("tab.mine", switchTab(Mine))
	reg("tab.reviews", switchTab(Reviews))
	reg("tab.oncall", switchTab(OncallReviews))
	reg("tab.watched", switchTab(Watched))
	reg("tab.ignored", switchTab(Ignored))
	reg("tab.all", switchTab(allCollection))

	reg("detail.toggle", func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
		a.Detail = !a.Detail
		return s, nil
	})
	reg("detail.scroll.down", func(s core.State, a *App, c core.Command) (core.State, []core.Effect) {
		a.DetailOff += c.Times() * 3
		return s, nil
	})
	reg("detail.scroll.up", func(s core.State, a *App, c core.Command) (core.State, []core.Effect) {
		a.DetailOff = max(0, a.DetailOff-c.Times()*3)
		return s, nil
	})
	reg("split.grow", func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
		a.Ratio = min(0.8, a.Ratio+0.05)
		return s, nil
	})
	reg("split.shrink", func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
		a.Ratio = max(0.2, a.Ratio-0.05)
		return s, nil
	})

	// PR domain actions.
	reg("pr.open", env.onFocusedPR(func(a *App, k PRKey) {
		if _, err := env.Tool.openPR(context.Background(), k); err != nil {
			a.fail(err.Error())
			return
		}
		a.note("opened " + k.String())
	}))
	reg("pr.open-files", env.onFocusedPR(func(a *App, k PRKey) {
		if _, err := env.Tool.openFiles(context.Background(), k); err != nil {
			a.fail(err.Error())
			return
		}
		a.note("opened files for " + k.String())
	}))
	reg("pr.yank-url", env.onFocusedPR(func(a *App, k PRKey) {
		res := env.Tool.yankURL(k)
		if copied, _ := res["copied"].(bool); copied {
			a.note("copied " + k.URL())
		} else {
			a.info(k.URL())
		}
	}))
	reg("pr.yank-branch", env.onFocusedPR(func(a *App, k PRKey) {
		res, err := env.Tool.yankBranch(context.Background(), env.Tool.config(), k)
		if err != nil {
			a.fail(err.Error())
			return
		}
		branch, _ := res["branch"].(string)
		a.note("copied branch " + branch)
	}))
	reg("pr.watch", env.onFocusedPR(func(a *App, k PRKey) {
		if _, err := env.Tool.watch(k); err != nil {
			a.fail(err.Error())
			return
		}
		env.load(a, false)
		a.note("watching " + k.String())
	}))
	reg("pr.unwatch", env.onFocusedPR(func(a *App, k PRKey) {
		if _, err := env.Tool.unwatch(k); err != nil {
			a.fail(err.Error())
			return
		}
		env.load(a, false)
		a.note("unwatched " + k.String())
	}))
	reg("pr.ignore", env.onFocusedPR(func(a *App, k PRKey) {
		if _, err := env.Tool.ignore(k); err != nil {
			a.fail(err.Error())
			return
		}
		env.load(a, false)
		a.note("ignored " + k.String())
	}))
	reg("pr.unignore", env.onFocusedPR(func(a *App, k PRKey) {
		if _, err := env.Tool.unignore(env.Tool.config(), k); err != nil {
			a.fail(err.Error())
			return
		}
		env.load(a, false)
		a.note("unignored " + k.String())
	}))
	reg("pr.checkout", env.onFocusedPR(func(a *App, k PRKey) {
		if _, err := env.Tool.checkout(context.Background(), k, ""); err != nil {
			a.fail(err.Error())
			return
		}
		a.note("checked out " + k.String())
	}))
	reg("pr.send-to-inbox", env.onFocusedPR(func(a *App, k PRKey) {
		if _, err := env.Tool.sendToInbox(context.Background(), k, ""); err != nil {
			a.fail(err.Error())
			return
		}
		a.note("sent " + k.String() + " to mtm inbox")
	}))
	reg("pr.show", func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
		it, ok := a.focusedItem()
		if !ok {
			a.warn("no PR selected")
			return s, nil
		}
		src := viewText(it)
		if k, err := parseKey(it.URL); err == nil {
			if full, err := env.Tool.viewPR(context.Background(), env.Tool.config(), k); err == nil {
				src = full
			}
		}
		return openModal(s, modalViewer, "viewer", viewerData{Title: it.Key + " · " + it.Title, Source: src}), nil
	})
	reg("pr.refresh", func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
		env.load(a, true)
		if a.Tone != "error" {
			a.note(fmt.Sprintf("refreshed · %d mine · %d reviews · %d watched",
				len(a.Data[Mine]), len(a.Data[Reviews]), len(a.Data[Watched])))
		}
		return s, nil
	})
	reg("data.poll", func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
		env.load(a, false)
		return s, nil
	})

	// Modals: palette, help, viewer.
	reg("palette.open", env.paletteOpen)
	reg("palette.insert", env.paletteCmd)
	reg("palette.backspace", env.paletteCmd)
	reg("palette.close", env.paletteCmd)
	reg(picker.CmdConfirm, env.paletteCmd)
	reg(picker.CmdModeCycle, env.paletteCmd)

	reg("help.open", func(s core.State, _ *App, _ core.Command) (core.State, []core.Effect) {
		return openModal(s, modalHelp, "help", 0), nil
	})
	reg("help.close", func(s core.State, _ *App, _ core.Command) (core.State, []core.Effect) {
		return closeModal(s, modalHelp), nil
	})
	reg("viewer.close", func(s core.State, _ *App, _ core.Command) (core.State, []core.Effect) {
		return closeModal(s, modalViewer), nil
	})
	reg("app.close", func(s core.State, _ *App, _ core.Command) (core.State, []core.Effect) {
		return s, []core.Effect{core.QuitEffect{}}
	})
	return e
}

func (env *Env) onFocusedPR(do func(a *App, k PRKey)) appFn {
	return func(s core.State, a *App, _ core.Command) (core.State, []core.Effect) {
		it, ok := a.focusedItem()
		if !ok {
			a.warn("no PR selected")
			return s, nil
		}
		k, err := parseKey(it.URL)
		if err != nil {
			a.fail(err.Error())
			return s, nil
		}
		do(a, k)
		return s, nil
	}
}

func (env *Env) handleMotion(s core.State, a *App, c core.Command) (core.State, []core.Effect) {
	switch topModalID(s) {
	case modalPalette:
		return env.paletteCmd(s, a, c)
	case modalHelp:
		return env.helpScroll(s, a, c)
	case modalViewer:
		return env.viewerScroll(s, a, c)
	}
	a.Grid.HandleCommand(c)
	return s, nil
}

func (env *Env) handleReadline(s core.State, a *App, c core.Command) (core.State, []core.Effect) {
	if topModalID(s) == modalPalette {
		return env.paletteCmd(s, a, c)
	}
	a.Line.Sync(a.Grid.Query)
	if changed, _ := a.Line.HandleCommand(c); changed {
		a.Grid.Query = string(a.Line.Text)
		a.Grid.Focused()
	}
	return s, nil
}

func (env *Env) handleFilterInsert(s core.State, a *App, c core.Command) (core.State, []core.Effect) {
	a.Line.Sync(a.Grid.Query)
	if changed, _ := a.Line.HandleCommand(c); changed {
		a.Grid.Query = string(a.Line.Text)
		a.Grid.Focused()
	}
	return s, nil
}

func (env *Env) viewerScroll(s core.State, _ *App, c core.Command) (core.State, []core.Effect) {
	v, ok := modalData(s, modalViewer).(viewerData)
	if !ok {
		return s, nil
	}
	m := markdown.New(v.Title, v.Source)
	m.Offset = v.Offset
	m.PageSize = max(s.Height*9/10-4, 1)
	m.HandleCommand(c)
	v.Offset = m.Offset
	return setModalData(s, modalViewer, v), nil
}

func (env *Env) paletteOpen(s core.State, _ *App, _ core.Command) (core.State, []core.Effect) {
	keys := keysByCommand(env, "normal")
	var items []picker.Item
	for _, spec := range env.Specs {
		if spec.HasTag("user") {
			items = append(items, paletteItem(spec, keys))
		}
	}
	m := picker.New("Commands", items)
	m.Scope = "palette"
	m.Placeholder = "type to filter commands · tab cycles match mode"
	m.MatchMode = picker.MatchMode(env.Match)
	return openModal(s, modalPalette, "palette", m), nil
}

func paletteItem(spec core.CommandSpec, keys map[string][]string) picker.Item {
	sub := spec.Description
	if k := keys[spec.ID]; len(k) > 0 {
		sub += "  [" + strings.Join(k, ", ") + "]"
	}
	return picker.Item{ID: spec.ID, Title: spec.ID, Subtitle: sub, Keywords: []string{spec.Description}}
}

func (env *Env) paletteCmd(s core.State, a *App, c core.Command) (core.State, []core.Effect) {
	old, ok := modalData(s, modalPalette).(*picker.Model)
	if !ok {
		return s, nil
	}
	m := *old
	switch c.ID {
	case "palette.insert":
		m.AppendQuery(c.Arg("text"))
	case "palette.backspace":
		m.BackspaceQuery()
	case "palette.close":
		return closeModal(s, modalPalette), nil
	default:
		m.PageSize = max(s.Height*70/100-4, 1)
		picked, _ := m.HandleCommand(c)
		if picked != nil {
			s = closeModal(s, modalPalette)
			return s, []core.Effect{dispatch(core.Command{ID: picked.ID, Source: "palette", Actor: core.Actor{Kind: "user"}})}
		}
	}
	if m.FilterErr != "" {
		a.warn("regex: " + m.FilterErr)
	}
	return setModalData(s, modalPalette, &m), nil
}

func (env *Env) helpScroll(s core.State, _ *App, c core.Command) (core.State, []core.Effect) {
	off, _ := modalData(s, modalHelp).(int)
	total := len(env.helpLines())
	page := max(s.Height*85/100-2, 1)
	n := c.Times()
	switch c.ID {
	case "motion.down":
		off += n
	case "motion.up":
		off -= n
	case "motion.top":
		off = 0
	case "motion.bottom":
		off = total
	case "motion.page.down":
		off += n * page
	case "motion.page.up":
		off -= n * page
	case "motion.half.down":
		off += n * page / 2
	case "motion.half.up":
		off -= n * page / 2
	}
	off = min(max(off, 0), max(total-page, 0))
	return setModalData(s, modalHelp, off), nil
}

// --- shell & headless driver ------------------------------------------------

func newShell(env *Env) *otea.Shell {
	a := App{
		Tab:     Mine,
		Data:    Collections{Mine: {}, Reviews: {}, OncallReviews: {}, Watched: {}, Ignored: {}},
		Detail:  env.Detail,
		Ratio:   env.Ratio,
		SortIdx: -1,
		Now:     env.Tool.now(),
	}
	a.Grid = *table.New(prTableColumns(), nil)
	a.Grid.MatchMode = env.Match
	env.load(&a, false)
	if len(env.Notes) > 0 && a.Status == "" {
		a.warn(strings.Join(env.Notes, " · "))
	}
	initial := core.NewState(core.Frame{ID: pageID, FocusID: nodeList, Mode: "normal", Data: a})
	sh := otea.New(newEngine(env), initial, env.view, env.Theme)
	sh.OnCustom = func(e core.CustomEffect) tea.Cmd {
		if e.Kind == "dispatch" {
			if d, ok := e.Data.(core.Command); ok {
				return func() tea.Msg { return core.CommandEvent{Command: d} }
			}
		}
		return nil
	}
	return sh
}

// driver feeds an otea.Shell synchronously without a TTY (for --smoke and tests).
type driver struct{ sh *otea.Shell }

func newDriver(sh *otea.Shell, w, h int) *driver {
	sh.Engine.PrefixTimeout = 0
	sh.MaxFPS = 0
	d := &driver{sh: sh}
	d.send(tea.WindowSizeMsg{Width: w, Height: h})
	return d
}

func (d *driver) send(msg tea.Msg) {
	_, cmd := d.sh.Update(msg)
	d.pump(cmd)
}

func (d *driver) key(r rune) {
	d.send(tea.KeyPressMsg{Code: r, Text: string(r)})
}

func (d *driver) pump(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	var m tea.Msg
	select {
	case m = <-done:
	case <-time.After(5 * time.Second):
		return
	}
	switch m := m.(type) {
	case tea.BatchMsg:
		for _, c := range m {
			d.pump(c)
		}
	case nil:
	default:
		d.send(m)
	}
}

func (d *driver) frame() string {
	return strings.TrimRight(ansi.Strip(d.sh.View().Content), "\n")
}

// fixtureRunner builds an offline GraphQL Runner from smokePollFixture.
func fixtureRunner() (Runner, error) {
	var doc struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(smokePollFixture, &doc); err != nil {
		return nil, err
	}
	nodes := map[string]map[string]any{}
	var mineURLs, reviewURLs []string
	for _, name := range []string{"mine", "reviews"} {
		var s struct {
			Nodes []map[string]any `json:"nodes"`
		}
		if err := json.Unmarshal(doc.Data[name], &s); err != nil {
			return nil, err
		}
		for _, n := range s.Nodes {
			u, _ := n["url"].(string)
			if u == "" {
				continue
			}
			nodes[u] = n
			if name == "mine" {
				mineURLs = append(mineURLs, u)
			} else {
				reviewURLs = append(reviewURLs, u)
			}
		}
	}
	var w0 struct {
		PullRequest map[string]any `json:"pullRequest"`
	}
	if err := json.Unmarshal(doc.Data["w0"], &w0); err == nil && w0.PullRequest != nil {
		if u, _ := w0.PullRequest["url"].(string); u != "" {
			nodes[u] = w0.PullRequest
		}
	}
	aliasRE := regexp.MustCompile(`w(\d+): repository\(owner: "([^"]+)", name: "([^"]+)"\) \{ pullRequest\(number: (\d+)\)`)
	return func(_ context.Context, stdin []byte, args ...string) ([]byte, error) {
		if strings.Join(args, " ") == "api user --jq .login" {
			return []byte("miso\n"), nil
		}
		if len(args) > 1 && strings.HasPrefix(args[1], "/orgs/") {
			return []byte("[[]]"), nil
		}
		var body struct {
			Query string `json:"query"`
		}
		if err := json.Unmarshal(stdin, &body); err != nil {
			return nil, err
		}
		data := map[string]any{"viewer": map[string]any{"login": "miso"}}
		buildSearch := func(urls []string) map[string]any {
			list := make([]any, 0, len(urls))
			for _, u := range urls {
				list = append(list, nodes[u])
			}
			return map[string]any{"issueCount": len(list), "nodes": list}
		}
		if strings.Contains(body.Query, "mine: search") {
			data["mine"] = buildSearch(mineURLs)
		}
		if strings.Contains(body.Query, "reviews: search") {
			data["reviews"] = buildSearch(reviewURLs)
		}
		if strings.Contains(body.Query, "direct: search") {
			data["direct"] = buildSearch(nil)
		}
		if strings.Contains(body.Query, "oncall: search") {
			data["oncall"] = buildSearch(nil)
		}
		for _, m := range aliasRE.FindAllStringSubmatch(body.Query, -1) {
			n, _ := strconv.Atoi(m[4])
			u := PRKey{Owner: m[2], Name: m[3], Number: n}.URL()
			if nd, ok := nodes[u]; ok {
				data["w"+m[1]] = map[string]any{"pullRequest": nd}
			} else {
				data["w"+m[1]] = nil
			}
		}
		return json.Marshal(map[string]any{"data": data})
	}, nil
}

// runSmoke renders the TUI headlessly on embedded fixture data (never calling real gh).
func runSmoke(out io.Writer, dump bool, w, h int) error {
	if w <= 0 {
		w = 120
	}
	if h <= 0 {
		h = 32
	}
	gh, err := fixtureRunner()
	if err != nil {
		return err
	}
	dir := ""
	if tmp, err := osMkdirTempSmoke(); err == nil {
		dir = tmp
		defer removeAllQuiet(tmp)
	}
	smokeNow := time.Date(2026, 10, 28, 6, 0, 0, 0, time.UTC)
	t := &Tool{
		appCfg:  AppConfig{Settings: mustDefaultSettings()},
		store:   Store{Dir: dir},
		gh:      gh,
		inbox:   func(context.Context, Signal) error { return nil },
		archive: func(context.Context, string) error { return nil },
		sleep:   func(context.Context, time.Duration) {},
		now:     func() time.Time { return smokeNow },
		opener:  func(context.Context, string) error { return nil },
		clip:    func(string) error { return nil },
		Stdin:   strings.NewReader(""),
		Stdout:  out,
		Stderr:  io.Discard,
	}
	const teapotURL = "https://github.com/pottery/teapot/pull/7"
	_, _ = t.store.Change(func(st *State) error {
		st.Watched[teapotURL] = Mark{URL: teapotURL}
		return nil
	})
	env := newEnv(t)
	sh := newShell(env)
	d := newDriver(sh, w, h)
	frame := d.frame()
	for _, want := range []string{"o-gh", "Mine 2", "My Reviews 2", "Watched 1", "tea-shop/kitchen#12"} {
		if !strings.Contains(frame, want) {
			return fmt.Errorf("smoke frame missing %q", want)
		}
	}
	if dump {
		_, err := fmt.Fprintln(out, frame)
		return err
	}
	_, err = fmt.Fprintf(out, "smoke ok (%dx%d): %d mine, %d reviews, %d watched\n",
		w, h, len(appOf(sh.State).Data[Mine]), len(appOf(sh.State).Data[Reviews]), len(appOf(sh.State).Data[Watched]))
	return err
}

func mustDefaultSettings() *config.Settings {
	s, _ := config.LoadSettings(nil, defaultSettings)
	return s
}
