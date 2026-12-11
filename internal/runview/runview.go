// Package runview is the live terminal view of a workflow run: one row per
// task with its state, outcome and metrics, and the run's totals.
package runview

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/dwwescalelol/awf-cli/internal/awf"
	"github.com/dwwescalelol/awf-cli/internal/run"
)

// Done ends the view with the run's result.
type Done struct {
	Result run.Result
	Err    error
}

// Sink forwards a run's events to the view.
type Sink struct{ P *tea.Program }

func (s Sink) Emit(e run.Event) { s.P.Send(e) }

type state int

const (
	pending state = iota
	running
	succeeded
	failed
)

type task struct {
	name     string
	state    state
	model    string
	attempt  int
	runs     int
	outcome  string
	cause    string
	started  time.Time
	outcomes []string
	// first orders started tasks by their first attempt.
	first int
}

// totals is the task's usage and time from the run's summary, with the time
// of an attempt still running.
func (m *Model) totals(t *task, now time.Time) run.Totals {
	var out run.Totals
	if tt, ok := m.summary.Tasks[t.name]; ok {
		out = tt.Totals
	}
	if t.state == running {
		out.DurationMs += now.Sub(t.started).Milliseconds()
	}
	return out
}

// Model is the view's Bubble Tea model.
type Model struct {
	name       string
	version    string
	run        string
	tasks      []*task
	byName     map[string]*task
	spin       spinner.Model
	begin      time.Time
	end        time.Time
	cancel     func()
	cancelling bool
	done       *Done
	started    int
	summary    *run.Summary
	width      int
}

// New returns the view of a run of w. cancel stops the run.
func New(w run.Workflow, cancel func()) *Model {
	m := &Model{
		name:    w.Name,
		version: w.Version.String(),
		summary: run.NewSummary(w, ""),
		byName:  map[string]*task{},
		spin:    spinner.New(spinner.WithSpinner(spinner.MiniDot), spinner.WithStyle(accent)),
		cancel:  cancel,
	}
	for _, st := range order(w.Workflow) {
		t := &task{name: st.Task.Name}
		for _, o := range st.Task.Outcomes {
			t.outcomes = append(t.outcomes, o.Name)
		}
		m.tasks = append(m.tasks, t)
		m.byName[t.name] = t
	}
	return m
}

// order lists the tasks reachable from the start task, breadth first.
func order(w *awf.Workflow) []*awf.State {
	out := []*awf.State{w.Start}
	for i := 0; i < len(out); i++ {
		for _, e := range out[i].Out {
			if !slices.Contains(out, e.To) {
				out = append(out, e.To)
			}
		}
	}
	return out
}

// Result is the run's result once the view has ended.
func (m *Model) Result() *Done { return m.done }

func (m *Model) Init() tea.Cmd { return m.spin.Tick }

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			if m.cancelling {
				return m, tea.Quit
			}
			m.cancelling = true
			m.cancel()
		}
	case run.Event:
		m.event(msg)
	case Done:
		m.finish(msg, time.Now())
		return m, tea.Quit
	case tea.WindowSizeMsg:
		m.width = msg.Width
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd
	}
	return m, nil
}

// finish ends the view. A task still running when the run ends failed.
func (m *Model) finish(d Done, now time.Time) {
	m.done = &d
	if m.end.IsZero() {
		m.end = now
	}
	for _, t := range m.tasks {
		if t.state == running {
			m.summary.Task(t.name).DurationMs += m.end.Sub(t.started).Milliseconds()
			t.state = failed
		}
	}
}

func (m *Model) event(e run.Event) {
	m.summary.Record(e)
	if m.run == "" {
		m.run = e.Run
	}
	if e.Kind == run.KindRun {
		if e.State == run.Running {
			m.begin = e.Time
		} else {
			m.end = e.Time
		}
		return
	}
	t, ok := m.byName[e.Task]
	if !ok {
		return
	}
	switch e.Kind {
	case run.KindAttemptStart:
		if t.first == 0 {
			m.started++
			t.first = m.started
		}
		t.state, t.attempt, t.started = running, e.Attempt, e.Time
		if e.Model != "" {
			t.model = e.Model
		}
	case run.KindAttemptSuccess, run.KindAttemptFailure:
		if e.Kind == run.KindAttemptSuccess {
			t.state, t.outcome, t.cause = succeeded, e.Outcome, ""
			t.runs++
		} else {
			t.state, t.cause = failed, e.Cause
		}
	}
}

var (
	accent  = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	good    = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	bad     = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	warn    = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	outcome = lipgloss.NewStyle().Foreground(lipgloss.Color("5")).Bold(true)
	bold    = lipgloss.NewStyle().Bold(true)
	faint   = lipgloss.NewStyle().Faint(true)
)

func (m *Model) View() tea.View {
	return tea.NewView(m.render(time.Now()))
}

func (m *Model) render(now time.Time) string {
	var b strings.Builder
	header := "  " + bold.Render(m.name) + " " + faint.Render(m.version)
	if m.run != "" {
		header += faint.Render("  run " + m.run[:min(8, len(m.run))])
	}
	b.WriteString("\n" + header + "\n\n")

	nameW, modelW, outcomeW := 0, 0, len("running")
	for _, t := range m.tasks {
		nameW = max(nameW, lipgloss.Width(t.name+runsTag(t)+m.artifactsTag(t)))
		modelW = max(modelW, len(shortModel(t.model)))
		for _, o := range t.outcomes {
			outcomeW = max(outcomeW, len(o))
		}
		outcomeW = max(outcomeW, len(statusText(t)))
	}

	ended := !m.end.IsZero()
	for _, t := range m.rows() {
		name := t.name + faint.Render(runsTag(t)) + accent.Render(m.artifactsTag(t))
		row := "  " + m.icon(t, ended) + " " + pad(name, nameW)
		if t.state == pending {
			if ended {
				row = faint.Render(row)
			}
			b.WriteString(row + "\n")
			continue
		}
		row += "  " + pad(m.status(t), outcomeW)
		row += "  " + faint.Render(pad(shortModel(t.model), modelW))
		if tt := m.totals(t, now); tt.Usage == (run.Usage{}) {
			row += "  " + strings.Repeat(" ", metricsWidth-7) + fmt.Sprintf("%7s", duration(tt.DurationMs))
		} else {
			row += "  " + metrics(tt)
		}
		b.WriteString(row + "\n")
		if t.cause != "" {
			b.WriteString("      " + bad.Faint(true).Render("↳ "+truncate(t.cause, 100)) + "\n")
		}

	}

	if !m.begin.IsZero() {
		total := m.summary.Total
		total.DurationMs = now.Sub(m.begin).Milliseconds()
		if ended {
			total.DurationMs = m.end.Sub(m.begin).Milliseconds()
		}
		rule := strings.Repeat("─", 4+nameW+2+outcomeW+2+modelW+2+metricsWidth)
		b.WriteString("  " + faint.Render(rule) + "\n")
		label := pad(bold.Render("total"), 2+nameW+2+outcomeW+2+modelW)
		b.WriteString("  " + label + "  " + metrics(total) + "\n")
	}

	if a := m.renderArtifacts(); a != "" {
		b.WriteString("\n" + a)
	}
	if len(m.summary.Path) > 0 {
		b.WriteString("\n" + m.renderTrail() + "\n")
	}
	b.WriteString("\n" + m.footer(now) + "\n")
	if m.done != nil && m.done.Err == nil && m.done.Result.Data != nil {
		b.WriteString("\n  " + faint.Render("result") + "\n    " + highlight(m.done.Result.Data, "    ") + "\n")
	}
	return b.String()
}

// rows lists the tasks in the order they first ran, then the tasks that
// have not run, in workflow order.
func (m *Model) rows() []*task {
	out := slices.Clone(m.tasks)
	slices.SortStableFunc(out, func(p, q *task) int {
		switch {
		case p.first == q.first:
			return 0
		case p.first == 0:
			return 1
		case q.first == 0:
			return -1
		}
		return p.first - q.first
	})
	return out
}

// artifactsTag counts the artifacts a task recorded.
func (m *Model) artifactsTag(t *task) string {
	n := 0
	for _, v := range m.summary.Path {
		if v.Task == t.name {
			n += len(v.Artifacts)
		}
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(" ◆%d", n)
}

// renderArtifacts lists each recorded artifact with the visit that recorded
// it and the reference the agent gave.
func (m *Model) renderArtifacts() string {
	type row struct {
		name, visit, ref string
		pending          bool
	}
	var rows []row
	visits := map[string]int{}
	for _, v := range m.summary.Path {
		visits[v.Task]++
		for _, a := range v.Artifacts {
			visit := v.Task
			if t := m.summary.Tasks[v.Task]; t != nil && t.Visits > 1 {
				visit = fmt.Sprintf("%s #%d", v.Task, visits[v.Task])
			}
			if a.State == run.Confirmed {
				rows = append(rows, row{name: a.Artifact, visit: visit, ref: a.Location})
			} else {
				rows = append(rows, row{name: a.Artifact, visit: visit, ref: a.Intent, pending: true})
			}
		}
	}
	if len(rows) == 0 {
		return ""
	}
	nameW, visitW := len("artifact"), len("task")
	for _, r := range rows {
		nameW = max(nameW, len(r.name))
		visitW = max(visitW, len(r.visit))
	}
	var b strings.Builder
	statusW := len("confirmed")
	b.WriteString("    " + faint.Render(pad("artifact", nameW)+"  "+pad("task", visitW)+"  "+pad("status", statusW)+"  location") + "\n")
	for _, r := range rows {
		mark, status, ref := good.Render("◆"), good.Render(pad("confirmed", statusW)), truncate(r.ref, 80)
		if r.pending {
			mark, status, ref = warn.Render("◇"), warn.Render(pad("pending", statusW)), faint.Render(ref)
		}
		b.WriteString("  " + mark + " " + pad(r.name, nameW) + "  " + faint.Render(pad(r.visit, visitW)) + "  " + status + "  " + ref + "\n")
	}
	return b.String()
}

// renderTrail draws the visits as a path, each arrow labelled with the
// outcome that took it, wrapped to the terminal's width.
func (m *Model) renderTrail() string {
	var parts []string
	path := m.summary.Path
	for i, v := range path {
		name := v.Task
		if i == len(path)-1 {
			switch t := m.byName[v.Task]; {
			case t != nil && t.state == running:
				name = accent.Render(name)
			case !v.Completed:
				name = bad.Render(name)
			}
		}
		parts = append(parts, name)
		if i == len(path)-1 {
			break
		}
		if v.Outcome == "" {
			parts = append(parts, faint.Render("→"))
		} else {
			parts = append(parts, faint.Render("─")+outcome.Faint(true).Render(v.Outcome)+faint.Render("→"))
		}
	}
	width := m.width - 4
	if width <= 0 {
		width = 80
	}
	var lines []string
	line := ""
	for _, p := range parts {
		switch {
		case line == "":
			line = p
		case lipgloss.Width(line)+1+lipgloss.Width(p) > width:
			lines = append(lines, line)
			line = p
		default:
			line += " " + p
		}
	}
	lines = append(lines, line)
	return "  " + strings.Join(lines, "\n  ")
}

func (m *Model) icon(t *task, ended bool) string {
	switch t.state {
	case running:
		if ended {
			return bad.Render("✗")
		}
		return m.spin.View()
	case succeeded:
		return good.Render("✓")
	case failed:
		if ended {
			return bad.Render("✗")
		}
		return warn.Render("!")
	}
	return faint.Render("·")
}

// statusText is a started task's status without styling, for width.
func statusText(t *task) string {
	switch {
	case t.state == running && t.attempt > 1:
		return fmt.Sprintf("attempt %d", t.attempt)
	case t.state == running:
		return "running"
	case t.state == failed:
		return "failed"
	case t.outcome != "":
		return t.outcome
	}
	return "ok"
}

func (m *Model) status(t *task) string {
	text := statusText(t)
	switch {
	case t.state == running && t.attempt > 1:
		return warn.Render(text)
	case t.state == running:
		return accent.Render(text)
	case t.state == failed:
		return bad.Render(text)
	case t.outcome != "":
		return outcome.Render(text)
	}
	return good.Render(text)
}

func (m *Model) footer(now time.Time) string {
	switch {
	case m.done != nil && m.done.Err == nil:
		return "  " + good.Render("✓ completed") + faint.Render(" at "+m.done.Result.Task)
	case m.done != nil:
		return "  " + bad.Render("✗ failed") + faint.Render(" "+truncate(m.done.Err.Error(), 200))
	case m.cancelling:
		return "  " + warn.Render("cancelling…") + faint.Render(" ctrl+c again to quit now")
	}
	return "  " + faint.Render("ctrl+c to cancel")
}

// runsTag marks a task that succeeded more than once in the run.
func runsTag(t *task) string {
	if t.runs > 1 {
		return fmt.Sprintf(" ×%d", t.runs)
	}
	return ""
}

func shortModel(model string) string {
	_, name, ok := strings.Cut(model, "/")
	if !ok {
		return model
	}
	return name
}

// metricsWidth is the width of the metrics columns.
const metricsWidth = 8 + 2 + 8 + 2 + 8 + 2 + 7 + 2 + 7

func metrics(tt run.Totals) string {
	u := tt.Usage
	cost := "-"
	if u.Cost > 0 {
		cost = fmt.Sprintf("$%.3f", u.Cost)
	}
	return faint.Render(fmt.Sprintf("%8s  %8s  %8s  ", fmt.Sprintf("%d turns", u.Turns), tokens(u.InputTokens)+" in", tokens(u.OutputTokens)+" out")) +
		fmt.Sprintf("%7s  %7s", cost, duration(tt.DurationMs))
}

func tokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

func duration(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
}

func pad(s string, w int) string {
	if n := lipgloss.Width(s); n < w {
		return s + strings.Repeat(" ", w-n)
	}
	return s
}

func truncate(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}
