package awf

import (
	"errors"
	"fmt"
)

var (
	ErrNoTerminal  = errors.New("no terminal task")
	ErrNoPath      = errors.New("no path to a terminal task")
	ErrUnreachable = errors.New("unreachable from start")
	ErrUnused      = errors.New("used by no task or tool")
)

type ArtifactError struct {
	Artifact string
	Err      error
}

func (e *ArtifactError) Error() string { return "artifacts/" + e.Artifact + ": " + e.Err.Error() }

func (e *ArtifactError) Unwrap() error { return e.Err }

type StateError struct {
	State string
	Err   error
}

func (e *StateError) Error() string { return "orchestration/" + e.State + ": " + e.Err.Error() }

func (e *StateError) Unwrap() error { return e.Err }

func (w *Workflow) TrapStates() []*State {
	if w.Start == nil {
		return nil
	}
	live := reach(terminals(w.States), reverse(w.States))
	entered := reach([]*State{w.Start}, next)

	var out []*State
	for _, s := range w.States {
		if entered[s] && !live[s] {
			out = append(out, s)
		}
	}
	return out
}

// Check reports why the machine can never finish: it has no terminal state, or
// it has states that trap a run. One call answers the whole machine.
func (w *Workflow) Check() []error {
	if w.Start == nil {
		return nil
	}
	if len(terminals(w.States)) == 0 {
		return []error{fmt.Errorf("orchestration: %w", ErrNoTerminal)}
	}

	trapped := w.TrapStates()
	errs := make([]error, 0, len(trapped))
	for _, s := range trapped {
		errs = append(errs, &StateError{State: s.Task.Name, Err: ErrNoPath})
	}
	return errs
}

func (w *Workflow) Unreachable() []*State {
	if w.Start == nil {
		return nil
	}
	entered := reach([]*State{w.Start}, next)

	var out []*State
	for _, s := range w.States {
		if !entered[s] {
			out = append(out, s)
		}
	}
	return out
}

func (w *Workflow) Warnings() []error {
	unreachable := w.Unreachable()
	out := make([]error, 0, len(unreachable))
	for _, s := range unreachable {
		out = append(out, &StateError{State: s.Task.Name, Err: ErrUnreachable})
	}
	for _, a := range w.UnusedArtifacts() {
		out = append(out, &ArtifactError{Artifact: a.Name, Err: ErrUnused})
	}
	return out
}

// UnusedArtifacts lists the workflow's declarations that no task or tool
// holds.
func (w *Workflow) UnusedArtifacts() []*Artifact {
	used := make(map[*Artifact]bool)
	for _, s := range w.States {
		for _, a := range s.Task.Artifacts {
			used[a] = true
		}
	}
	for _, srv := range w.Servers {
		for _, t := range srv.Tools {
			for _, a := range t.Artifacts {
				used[a] = true
			}
		}
	}
	var out []*Artifact
	for _, a := range w.Artifacts {
		if !used[a] {
			out = append(out, a)
		}
	}
	return out
}

func terminals(states []*State) []*State {
	var out []*State
	for _, s := range states {
		if s.IsTerminal() {
			out = append(out, s)
		}
	}
	return out
}

func next(s *State) []*State {
	out := make([]*State, 0, len(s.Out))
	for _, e := range s.Out {
		out = append(out, e.To)
	}
	return out
}

func reverse(states []*State) func(*State) []*State {
	back := make(map[*State][]*State, len(states))
	for _, s := range states {
		for _, e := range s.Out {
			back[e.To] = append(back[e.To], s)
		}
	}
	return func(s *State) []*State { return back[s] }
}

func reach(from []*State, step func(*State) []*State) map[*State]bool {
	seen := make(map[*State]bool, len(from))
	queue := make([]*State, 0, len(from))
	for _, s := range from {
		seen[s] = true
		queue = append(queue, s)
	}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		for _, to := range step(s) {
			if !seen[to] {
				seen[to] = true
				queue = append(queue, to)
			}
		}
	}
	return seen
}
