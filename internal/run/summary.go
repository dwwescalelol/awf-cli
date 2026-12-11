package run

import "time"

// Summary is the aggregate of a run, built from its events. The workflow's
// sha and a task's key identify the task's exact content.
type Summary struct {
	Workflow string `json:"workflow"`
	Version  string `json:"version"`
	SHA      string `json:"sha"`
	Run      string `json:"run"`
	State    State  `json:"state"`
	Cause    string `json:"cause,omitempty"`
	// Path is each visit to a task, in run order.
	Path []*Visit `json:"path"`
	// Tasks holds each visited task's totals, by task key.
	Tasks map[string]*TaskTotals `json:"tasks"`
	Total Totals                 `json:"total"`
	begin time.Time
}

// Visit is one visit to a task: its attempts, and the outcome that ended it.
type Visit struct {
	Task     string `json:"task"`
	Attempts int    `json:"attempts"`
	// Completed reports whether an attempt succeeded.
	Completed bool   `json:"completed"`
	Outcome   string `json:"outcome,omitempty"`
	// Cause is why the last failed attempt failed.
	Cause string `json:"cause,omitempty"`
	// Artifacts are the artifacts the visit's attempts recorded.
	Artifacts []ArtifactRecord `json:"artifacts,omitempty"`
}

// Totals sums usage and time.
type Totals struct {
	Usage
	DurationMs int64 `json:"durationMs"`
}

func (t *Totals) add(u *Usage, ms int64) {
	t.DurationMs += ms
	if u == nil {
		return
	}
	t.InputTokens += u.InputTokens
	t.OutputTokens += u.OutputTokens
	t.Turns += u.Turns
	t.Cost += u.Cost
}

// TaskTotals sums a task's visits.
type TaskTotals struct {
	Model    string `json:"model,omitempty"`
	Visits   int    `json:"visits"`
	Attempts int    `json:"attempts"`
	Totals
}

// NewSummary returns the empty summary of a run of w.
func NewSummary(w Workflow, run string) *Summary {
	return &Summary{
		Workflow: w.Name,
		Version:  w.Version.String(),
		SHA:      w.SHA,
		Run:      run,
		Path:     []*Visit{},
		Tasks:    map[string]*TaskTotals{},
	}
}

// Record adds an event to the summary.
func (s *Summary) Record(e Event) {
	switch e.Kind {
	case KindRun:
		s.State = e.State
		if e.State == Running {
			s.begin = e.Time
		} else {
			s.Cause = e.Cause
			s.Total.DurationMs = e.Time.Sub(s.begin).Milliseconds()
		}
	case KindAttemptStart:
		t := s.Task(e.Task)
		if e.Model != "" {
			t.Model = e.Model
		}
		t.Attempts++
		if e.Attempt == 1 {
			t.Visits++
			s.Path = append(s.Path, &Visit{Task: e.Task})
		}
		if v := s.visit(); v != nil {
			v.Attempts = e.Attempt
		}
	case KindAttemptSuccess, KindAttemptFailure:
		s.Task(e.Task).add(e.Usage, e.Duration)
		s.Total.add(e.Usage, 0)
		v := s.visit()
		if v == nil {
			return
		}
		v.Artifacts = append(v.Artifacts, e.Artifacts...)
		if e.Kind == KindAttemptSuccess {
			v.Completed, v.Outcome, v.Cause = true, e.Outcome, ""
		} else {
			v.Cause = e.Cause
		}
	}
}

// Task returns a task's totals, adding them when the task has none.
func (s *Summary) Task(name string) *TaskTotals {
	t, ok := s.Tasks[name]
	if !ok {
		t = &TaskTotals{}
		s.Tasks[name] = t
	}
	return t
}

func (s *Summary) visit() *Visit {
	if len(s.Path) == 0 {
		return nil
	}
	return s.Path[len(s.Path)-1]
}
