package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"ofam.dev/ochazuke/config"
	"ofam.dev/ochazuke/core"
	"ofam.dev/ochazuke/ui"
)

// Namespace is the singular namespace o-gh declares.
const Namespace = "gh"

const (
	prNoun     = "pr"
	signalNoun = "signal"
)

// Settings keys (~/.config/o-gh/settings.json).
const (
	setUsername     = "github.username"
	setMine         = "pr.mine-query"
	setReviews      = "pr.reviews-query"
	setLimit        = "pr.limit"
	setIgnore       = "pr.ignore"
	setIgnoreChecks = "pr.ignore-checks"
	setMaxAge       = "poll.max-age"
	setSignals      = "pr.signals"
	setOncallMode   = "oncall.mode"
	setOncallStart  = "oncall.start"
	setOncallWeeks  = "oncall.weeks"
	setOncallQuery  = "oncall.review-query"
)

const (
	defaultMine    = "is:pr is:open author:@me archived:false sort:updated-desc"
	defaultReviews = "is:pr is:open review-requested:@me archived:false sort:updated-desc"
)

//go:embed settings.json
var defaultSettingsData []byte

var defaultSettings = func() map[string]any {
	var defaults map[string]any
	if err := json.Unmarshal(defaultSettingsData, &defaults); err != nil {
		panic(fmt.Errorf("o-gh default settings: %w", err))
	}
	return defaults
}()

// AppConfig holds optional user config loaded from $XDG_CONFIG_HOME/o-gh.
type AppConfig struct {
	Bindings []core.Binding
	Theme    *ui.Theme
	Settings *config.Settings
	Notes    []string
}

// configDir is $XDG_CONFIG_HOME/o-gh, else ~/.config/o-gh.
func configDir() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "o-gh")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "o-gh")
	}
	return ""
}

// loadAppConfig reads optional bindings.json, themes.json and settings.json
// (JSONC) from dir. Missing files are fine; broken ones are recorded in Notes.
func loadAppConfig(dir string) AppConfig {
	var cfg AppConfig
	read := func(name string) []byte {
		if dir == "" {
			return nil
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			cfg.Notes = append(cfg.Notes, name+": "+err.Error())
		}
		return data
	}
	if data := read("bindings.json"); data != nil {
		if bs, err := config.LoadBindings(data); err != nil {
			cfg.Notes = append(cfg.Notes, err.Error())
		} else {
			cfg.Bindings = bs
		}
	}
	if data := read("themes.json"); data != nil {
		if th, err := config.LoadTheme(data, ui.DefaultDarkTheme()); err != nil {
			cfg.Notes = append(cfg.Notes, err.Error())
		} else {
			cfg.Theme = &th
		}
	}
	set, err := config.LoadSettings(read("settings.json"), defaultSettings)
	if err != nil {
		cfg.Notes = append(cfg.Notes, err.Error())
		set, _ = config.LoadSettings(nil, defaultSettings)
	}
	cfg.Settings = set
	return cfg
}

// Tool is o-gh: its settings, the gh runner, the inbox seam and the data directory.
type Tool struct {
	appCfg    AppConfig
	overrides map[string]any // runtime/test setting overrides
	store     Store
	gh        Runner
	inbox     Inbox
	// archive archives the inbox items with a key (tests replace it).
	archive func(ctx context.Context, key string) error
	// sleep waits between gh retries (tests replace it: none sleeps).
	sleep Sleeper
	now   func() time.Time
	// opener and clip open a URL and copy text; tests replace them.
	opener func(ctx context.Context, url string) error
	clip   func(text string) error

	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// newTool is a Tool with the real gh, inbox, opener and clipboard.
func newTool(stdin io.Reader, stdout, stderr io.Writer) *Tool {
	return &Tool{
		appCfg:  loadAppConfig(configDir()),
		store:   Store{Dir: dataDir()},
		gh:      ghRunner(os.Getenv("O_GH_GH")),
		inbox:   mtmInbox,
		archive: archiveItem,
		sleep:   realSleep,
		now:     time.Now,
		opener:  openURL,
		clip:    copyToClipboard,
		Stdin:   stdin,
		Stdout:  stdout,
		Stderr:  stderr,
	}
}

func (t *Tool) ensureSettings() *config.Settings {
	if t.appCfg.Settings == nil {
		t.appCfg = loadAppConfig(configDir())
	}
	return t.appCfg.Settings
}

// setSetting overrides a setting in memory (primarily for tests).
func (t *Tool) setSetting(name string, v any) error {
	if t.overrides == nil {
		t.overrides = map[string]any{}
	}
	t.overrides[name] = v
	return nil
}

func (t *Tool) rawSetting(name string) (any, bool) {
	if v, ok := t.overrides[name]; ok {
		return v, true
	}
	return t.ensureSettings().Raw(name)
}

func (t *Tool) stringSetting(name, def string) string {
	if v, ok := t.rawSetting(name); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return def
}

func (t *Tool) intSetting(name string, def int) int {
	if v, ok := t.rawSetting(name); ok {
		switch x := v.(type) {
		case int:
			return x
		case int64:
			return int(x)
		case float64:
			return int(x)
		}
	}
	return def
}

func (t *Tool) stringsSetting(name string, def []string) []string {
	if v, ok := t.rawSetting(name); ok {
		switch x := v.(type) {
		case []string:
			return slices.Clone(x)
		case []any:
			out := make([]string, 0, len(x))
			for _, e := range x {
				s, ok := e.(string)
				if !ok {
					return def
				}
				out = append(out, s)
			}
			return out
		}
	}
	return def
}

func (t *Tool) durationSetting(name string, def time.Duration) time.Duration {
	if v, ok := t.rawSetting(name); ok {
		switch x := v.(type) {
		case time.Duration:
			return x
		case string:
			if d, err := time.ParseDuration(x); err == nil {
				return d
			}
		case float64:
			return time.Duration(x) * time.Second
		case int:
			return time.Duration(x) * time.Second
		}
	}
	return def
}

// exportConfig serializes effective settings as JSON or JSONL.
func (t *Tool) exportConfig(jsonl bool) ([]byte, error) {
	merged := t.ensureSettings().Merged()
	for k, v := range t.overrides {
		merged[k] = v
	}
	if !jsonl {
		b, err := json.MarshalIndent(merged, "", "  ")
		if err != nil {
			return nil, err
		}
		return append(b, '\n'), nil
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, k := range keys {
		line, err := json.Marshal(map[string]any{"key": k, "value": merged[k]})
		if err != nil {
			return nil, err
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	return []byte(b.String()), nil
}

// Config is what a poll and the collections read from the settings.
type Config struct {
	Query  Query
	MaxAge time.Duration
	Rules  Rules
	// Signals are the kinds o-gh signals sends (all when none are set).
	Signals []string
	// OncallQuery is oncall.review-query whether or not you are on call;
	// Query.Oncall is it only while you are.
	OncallQuery  string
	OncallActive bool
	// Problem is a setting that cannot be used (signals refuse to run on it).
	Problem string
}

// config reads the settings.
func (t *Tool) config() Config {
	oc := Oncall{
		Mode:  t.stringSetting(setOncallMode, OncallAuto),
		Start: t.stringSetting(setOncallStart, ""),
		Weeks: t.intSetting(setOncallWeeks, 1),
	}
	c := Config{
		Query: Query{
			Username: strings.TrimSpace(t.stringSetting(setUsername, "")),
			Mine:     t.stringSetting(setMine, defaultMine),
			Reviews:  t.stringSetting(setReviews, defaultReviews),
			Limit:    t.intSetting(setLimit, defaultLimit),
		},
		MaxAge:      t.durationSetting(setMaxAge, 60*time.Second),
		Rules:       parseRules(t.stringsSetting(setIgnore, nil), t.stringsSetting(setIgnoreChecks, nil)),
		Signals:     t.stringsSetting(setSignals, allKinds()),
		OncallQuery: t.stringSetting(setOncallQuery, ""),
		Problem:     oc.Problem(),
	}
	if c.Problem == "" {
		c.Problem = signalKindsProblem(c.Signals)
	}
	if c.OncallActive = oc.Active(t.now()); c.OncallActive {
		c.Query.Oncall = c.OncallQuery
	}
	return c
}

// cloneTool makes a shallow copy of t sharing its store/fakes/overrides with fresh stdio.
func (t *Tool) cloneWithStdio(stdin io.Reader, stdout, stderr io.Writer) *Tool {
	return &Tool{
		appCfg:    t.appCfg,
		overrides: maps.Clone(t.overrides),
		store:     t.store,
		gh:        t.gh,
		inbox:     t.inbox,
		archive:   t.archive,
		sleep:     t.sleep,
		now:       t.now,
		opener:    t.opener,
		clip:      t.clip,
		Stdin:     stdin,
		Stdout:    stdout,
		Stderr:    stderr,
	}
}

// cachedPoll is poll.json: the poll and the query that made it.
type cachedPoll struct {
	Query Query `json:"query"`
	Poll  Poll  `json:"poll"`
}

// current is the state and a poll that answers it: the cached poll when
// it is younger than MaxAge, made by the same searches and asked for
// every watched PR; else a new poll, saved. fresh always polls. The poll
// runs holding the lock, so pages loading their lists at once poll once.
func (t *Tool) current(ctx context.Context, cfg Config, fresh bool) (Poll, State, error) {
	return t.currentPoll(ctx, cfg, fresh, true)
}

func (t *Tool) currentPoll(ctx context.Context, cfg Config, fresh, persist bool) (Poll, State, error) {
	var p Poll
	var st State
	err := t.store.locked(func() error {
		var err error
		if st, err = t.store.State(); err != nil {
			return err
		}
		q := cfg.Query
		q.Watched = st.watchedKeys()
		if fresh {
			// Tracked PRs the last signals run saw open are fetched by
			// number too, so a merge or close (which drops a PR out of the
			// is:open searches) is seen.
			snap := t.lastSnapshot()
			q.Watched = withTracked(q.Watched, snap)
			q.Closing = withClosing(snap, q.Watched)
		}
		if !fresh {
			var c cachedPoll
			if ok, _ := t.store.read(pollFile, &c); ok && t.now().Sub(c.Poll.At) < cfg.MaxAge &&
				c.Query.Username == q.Username && c.Query.Mine == q.Mine && c.Query.Reviews == q.Reviews && c.Query.Oncall == q.Oncall && c.Query.Limit == q.Limit && covers(c.Poll.Asked, q.Watched) {
				p = c.Poll
				return nil
			}
		}
		if p, err = t.poll(ctx, q); err != nil {
			return err
		}
		if len(p.Failed) > 0 {
			if fresh {
				return nil // signals keep what the last run knew of the parts that failed
			}
			// The page: the last good poll answers for the failed parts, and
			// nothing is cached, so the next load asks again.
			var c cachedPoll
			if ok, _ := t.store.read(pollFile, &c); ok {
				p.Failed = fillFailed(&p, c.Poll)
			}
			if len(p.Failed) > 0 {
				return errors.New(p.failures())
			}
			return nil
		}
		if !persist {
			return nil
		}
		return t.store.write(pollFile, cachedPoll{Query: q, Poll: p})
	})
	return p, st, err
}

// poll runs q through the tool's gh and sleeper.
func (t *Tool) poll(ctx context.Context, q Query) (Poll, error) {
	sleep := t.sleep
	if sleep == nil {
		sleep = realSleep
	}
	if q.Mine != "" || q.Reviews != "" || q.Oncall != "" {
		if q.Username == "" {
			out, err := t.gh(ctx, nil, "api", "user", "--jq", ".login")
			if err != nil {
				return Poll{}, fmt.Errorf("resolve GitHub username: %w", err)
			}
			q.Username = strings.TrimSpace(string(out))
			if q.Username == "" {
				return Poll{}, errors.New("gh api user returned no login")
			}
		}
		q.Mine = expandMe(q.Mine, q.Username)
		q.Reviews = expandMe(q.Reviews, q.Username)
		q.Oncall = expandMe(q.Oncall, q.Username)
		if q.Reviews != "" {
			q.Direct = userReviewQuery(q.Reviews, q.Username)
		}
	}
	return pollWith(ctx, t.gh, sleep, q, t.now())
}

// withClosing are the PRs the last run held as open review requests (and
// on-call requests), asked by number to learn whether they have merged or
// closed. PRs already fetched in full are left out.
func withClosing(prev *Snapshot, have []PRKey) []PRKey {
	if prev == nil {
		return nil
	}
	seen := map[string]bool{}
	for _, k := range have {
		seen[k.URL()] = true
	}
	var out []PRKey
	for _, u := range append(slices.Clone(prev.Reviews), prev.Oncall...) {
		if k, err := parseKey(u); err == nil && !seen[u] {
			seen[u] = true
			out = append(out, k)
		}
	}
	slices.SortFunc(out, func(a, b PRKey) int { return strings.Compare(a.URL(), b.URL()) })
	return out
}

// covers reports whether a poll asked for every watched PR.
func covers(asked []string, watched []PRKey) bool {
	for _, k := range watched {
		if !slices.Contains(asked, k.URL()) {
			return false
		}
	}
	return true
}

// collect is the collections from a current poll.
func (t *Tool) collect(ctx context.Context, cfg Config, fresh bool) (Collections, Poll, error) {
	p, st, err := t.current(ctx, cfg, fresh)
	if err != nil {
		return nil, Poll{}, err
	}
	c := classify(p, st, cfg.Rules)
	t.enrichMine(ctx, c, p.Viewer, true)
	return c, p, nil
}

// allItems merges all collections into a deduplicated, sorted slice.
func allItems(cs Collections) []Item {
	var all []Item
	seen := map[string]bool{}
	for _, col := range collections {
		for _, it := range cs[col.ID] {
			if !seen[it.URL] {
				seen[it.URL] = true
				all = append(all, it)
			}
		}
	}
	sortItems(all)
	return all
}

// lastSnapshot is signals.json (empty when there is none or it is unreadable;
// runSignals reads it again and reports a bad file).
func (t *Tool) lastSnapshot() *Snapshot {
	var snap Snapshot
	if ok, err := t.store.read(signalsFile, &snap); err != nil || !ok {
		return nil
	}
	return &snap
}

// withTracked adds the PRs the snapshot saw open to the keys to fetch.
func withTracked(keys []PRKey, prev *Snapshot) []PRKey {
	if prev == nil {
		return keys
	}
	have := map[string]bool{}
	for _, k := range keys {
		have[k.URL()] = true
	}
	var urls []string
	for url, ps := range prev.PRs {
		if ps.Status == "OPEN" && !have[url] {
			urls = append(urls, url)
		}
	}
	slices.Sort(urls)
	for _, u := range urls {
		if k, err := parseKey(u); err == nil {
			keys = append(keys, k)
		}
	}
	return keys
}

// item is the PR's item with its detail: the collections' row (else the PR
// alone), its fields replaced by a one-PR query that also reads the body
// and every check, which the polls leave out.
func (t *Tool) item(ctx context.Context, cfg Config, k PRKey) (Item, error) {
	cs, _, cerr := t.collect(ctx, cfg, false)
	if cerr != nil {
		return Item{}, cerr
	}
	base, have := cs.find(k.URL())
	have = have && !base.Stale
	p, err := t.poll(ctx, Query{Watched: []PRKey{k}, Detail: true})
	if err != nil {
		return Item{}, err
	}
	if len(p.Watched) == 0 {
		msg := k.String() + ": no such PR"
		if len(p.Errors) > 0 {
			msg += " (" + strings.Join(p.Errors, "; ") + ")"
		}
		return Item{}, errors.New(msg)
	}
	pr := p.Watched[0]
	if have {
		pr.DirectReviewRequested = base.DirectReviewRequested
		pr.IdealReviewer, pr.RecommendedReviewers, pr.ReviewerError = base.IdealReviewer, base.RecommendedReviewers, base.ReviewerError
		pr.ReviewerCandidates = base.ReviewerCandidates
		base.PR, base.CI = pr, cfg.Rules.CI(pr)
		return base, nil
	}
	st, err := t.store.State()
	if err != nil {
		return Item{}, err
	}
	one := classify(p, st, cfg.Rules)
	if it, ok := one.find(k.URL()); ok {
		return it, nil
	}
	return Item{PR: pr, CI: cfg.Rules.CI(pr)}, nil
}

// known is what o-gh knows of a PR without polling: the cached poll's row,
// else its key alone.
func (t *Tool) known(k PRKey) PR {
	var c cachedPoll
	if ok, _ := t.store.read(pollFile, &c); ok {
		for _, list := range [][]PR{c.Poll.Mine, c.Poll.Reviews, c.Poll.Direct, c.Poll.Oncall, c.Poll.Watched} {
			for _, pr := range list {
				if pr.URL == k.URL() {
					return pr
				}
			}
		}
	}
	return PR{URL: k.URL(), Key: k.String(), Repo: k.Owner + "/" + k.Name, Number: k.Number}
}

func (t *Tool) mark(k PRKey) Mark {
	pr := t.known(k)
	return Mark{URL: k.URL(), Key: k.String(), Title: pr.Title, Repo: pr.Repo, Number: k.Number, At: t.now().UTC()}
}

func (t *Tool) openPR(ctx context.Context, k PRKey) (map[string]string, error) {
	return map[string]string{"opened": k.URL()}, t.opener(ctx, k.URL())
}

func (t *Tool) openFiles(ctx context.Context, k PRKey) (map[string]string, error) {
	u := k.URL() + "/files"
	return map[string]string{"opened": u}, t.opener(ctx, u)
}

func (t *Tool) yankURL(k PRKey) map[string]any {
	return map[string]any{"url": k.URL(), "copied": t.clip(k.URL()) == nil}
}

func (t *Tool) yankBranch(ctx context.Context, cfg Config, k PRKey) (map[string]any, error) {
	pr := t.known(k)
	if pr.Head == "" {
		it, err := t.item(ctx, cfg, k)
		if err != nil {
			return nil, err
		}
		pr = it.PR
	}
	if pr.Head == "" {
		return nil, fmt.Errorf("%s: no head branch", k)
	}
	return map[string]any{"branch": pr.Head, "copied": t.clip(pr.Head) == nil}, nil
}

func (t *Tool) watch(k PRKey) (map[string]any, error) {
	m := t.mark(k)
	_, err := t.store.Change(func(st *State) error {
		st.Watched[m.URL] = m
		delete(st.Ignored, m.URL)
		return nil
	})
	return map[string]any{"pr": m.Key, "url": m.URL, "watching": true}, err
}

func (t *Tool) unwatch(k PRKey) (map[string]any, error) {
	_, err := t.store.Change(func(st *State) error {
		delete(st.Watched, k.URL())
		return nil
	})
	return map[string]any{"pr": k.String(), "url": k.URL(), "watching": false}, err
}

func (t *Tool) ignore(k PRKey) (map[string]any, error) {
	m := t.mark(k)
	_, err := t.store.Change(func(st *State) error {
		st.Ignored[m.URL] = m
		delete(st.Watched, m.URL)
		delete(st.Allowed, m.URL)
		return nil
	})
	return map[string]any{"pr": m.Key, "url": m.URL, "ignored": true}, err
}

// unignore drops the PR's ignore and, when a rule would still hide it,
// records the exception.
func (t *Tool) unignore(cfg Config, k PRKey) (map[string]any, error) {
	m := t.mark(k)
	pr := t.known(k)
	rule, ruled := cfg.Rules.rule(pr)
	_, err := t.store.Change(func(st *State) error {
		delete(st.Ignored, m.URL)
		if ruled {
			st.Allowed[m.URL] = m
		}
		return nil
	})
	out := map[string]any{"pr": m.Key, "url": m.URL, "ignored": false}
	if ruled {
		out["overrides"] = rule.Text
	}
	return out, err
}

func (t *Tool) checkout(ctx context.Context, k PRKey, dir string) (map[string]string, error) {
	if dir == "" {
		var err error
		if dir, err = os.Getwd(); err != nil {
			return nil, err
		}
	}
	cmd := exec.CommandContext(ctx, envOr("O_GH_GH", "gh"), "pr", "checkout", k.URL())
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("gh pr checkout %s in %s: %w: %s", k, dir, err, strings.TrimSpace(string(out)))
	}
	return map[string]string{"pr": k.String(), "dir": dir, "output": strings.TrimSpace(string(out))}, nil
}

func (t *Tool) sendToInbox(ctx context.Context, k PRKey, why string) (Signal, error) {
	pr := t.known(k)
	why = strings.TrimSpace(why)
	if why == "" {
		why = strings.TrimSpace("sent from o-gh: " + k.String() + " " + pr.Title)
	}
	s := Signal{Kind: "sent", URL: k.URL(), Key: k.String(), Title: pr.Title, Why: why}
	if err := t.inbox(ctx, s); err != nil {
		return Signal{}, err
	}
	return s, nil
}

func (t *Tool) refresh(ctx context.Context, cfg Config) (map[string]any, error) {
	cs, p, err := t.collect(ctx, cfg, true)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"polled": p.At, "viewer": p.Viewer}
	for _, col := range collections {
		out[col.ID] = len(cs[col.ID])
	}
	if len(p.Errors) > 0 {
		out["errors"] = p.Errors
	}
	if len(cfg.Rules.Problems) > 0 {
		out["rule_problems"] = cfg.Rules.Problems
	}
	return out, nil
}

func (t *Tool) openSearch(ctx context.Context, cfg Config, collID string) (map[string]string, error) {
	if collID == "" {
		collID = Mine
	}
	c, ok := collectionByID(collID)
	if !ok {
		return nil, errors.New("collection: one of mine, reviews, oncall")
	}
	q := map[string]string{Mine: cfg.Query.Mine, Reviews: cfg.Query.Reviews, OncallReviews: cfg.OncallQuery}[c.ID]
	if q == "" && c.ID == OncallReviews {
		return nil, fmt.Errorf("%s has no search: set %s", c.Title, setOncallQuery)
	}
	if q == "" {
		return nil, fmt.Errorf("%s is o-gh's own: GitHub has no search for it", c.Title)
	}
	u := "https://github.com/pulls?q=" + url.QueryEscape(q)
	return map[string]string{"opened": u}, t.opener(ctx, u)
}
