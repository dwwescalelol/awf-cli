package run

import (
	"encoding/json"
	"io"
	"sync"
	"time"

	"github.com/dwwescalelol/awf-cli/internal/harness"
)

// State is the state of a run.
type State string

const (
	Running   State = "running"
	Completed State = "completed"
	Failed    State = "failed"
)

// Event kinds.
const (
	KindRun            = "run"
	KindAttemptStart   = "attempt.start"
	KindToolCall       = "tool.call"
	KindAttemptSuccess = "attempt.success"
	KindAttemptFailure = "attempt.failure"
)

// Event is one record of a run, emitted as it happens.
type Event struct {
	Time     time.Time `json:"time"`
	Run      string    `json:"run"`
	Kind     string    `json:"kind"`
	State    State     `json:"state,omitempty"`
	Task     string    `json:"task,omitempty"`
	Attempt  int       `json:"attempt,omitempty"`
	Model    string    `json:"model,omitempty"`
	Outcome  string    `json:"outcome,omitempty"`
	Data     any       `json:"data,omitempty"`
	Cause    string    `json:"cause,omitempty"`
	Duration int64     `json:"durationMs,omitempty"`
	Usage    *Usage    `json:"usage,omitempty"`
	// Call is the tool call a harness reported.
	Call *harness.ToolCall `json:"call,omitempty"`
	// Artifacts are the artifacts the attempt recorded.
	Artifacts []ArtifactRecord `json:"artifacts,omitempty"`
}

// Usage is the token usage of an attempt, as its harness reports it.
type Usage = harness.Usage

// Sink receives a run's events.
type Sink interface {
	Emit(Event)
}

// JSONLines writes each event to w as one line of JSON.
type JSONLines struct {
	mu sync.Mutex
	w  io.Writer
}

func NewJSONLines(w io.Writer) *JSONLines { return &JSONLines{w: w} }

func (s *JSONLines) Emit(e Event) {
	data, err := json.Marshal(e)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.w.Write(append(data, '\n'))
}
