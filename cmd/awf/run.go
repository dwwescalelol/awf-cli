package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"

	tea "charm.land/bubbletea/v2"
	"golang.org/x/term"

	"github.com/dwwescalelol/awf-cli/internal/harness/claude"
	"github.com/dwwescalelol/awf-cli/internal/harness/native"
	"github.com/dwwescalelol/awf-cli/internal/load"
	awfrun "github.com/dwwescalelol/awf-cli/internal/run"
	"github.com/dwwescalelol/awf-cli/internal/runview"
	"github.com/dwwescalelol/awf-cli/internal/store"
	"github.com/spf13/cobra"
)

var (
	errInputJSON    = errors.New("input is not JSON")
	errRunFailed    = errors.New("run failed")
	errRunCancelled = errors.New("run cancelled")
	// errShown wraps an error the live view has already shown.
	errShown = errors.New("shown")
)

const runLong = `Run a sealed workflow and print the result of its last task as JSON.

The run's input is a JSON value, given by --input or read from --input-file.
--input-file - reads standard input. Without either, the input is null.

Each task runs on the first model of its model chain that a harness serves.
An anthropic model runs on the Claude Code harness, headless Claude Code
(claude -p) on your Claude Code login. Every other model runs on the awf
harness, which calls its provider's API.

With --api, an anthropic model runs on the awf harness too. A provider's API needs its
credentials: ANTHROPIC_API_KEY, GEMINI_API_KEY or GOOGLE_API_KEY,
OPENAI_API_KEY, or a local Ollama server at OLLAMA_HOST.

In a terminal, awf shows the run live: each task's state, outcome, turns,
tokens, cost and time, and the run's totals. With --json, or when standard
output is not a terminal, awf prints the result as JSON instead, and writes
events as JSON lines to standard error. --events writes events to a file in
either mode.`

func runCmd() *cobra.Command {
	wf := documentCmd(store.Workflow, "Run a sealed workflow", func(cmd *cobra.Command, r request) error {
		flags := cmd.Flags()
		inline, _ := flags.GetString("input")
		file, _ := flags.GetString("input-file")
		events, _ := flags.GetString("events")
		api, _ := flags.GetBool("api")
		plain, _ := flags.GetBool("json")
		input, err := readInput(inline, file, cmd.InOrStdin())
		if err != nil {
			return err
		}
		live := !plain && isTerminal(os.Stdout) && isTerminal(os.Stdin)
		var sinks []awfrun.Sink
		if events != "" {
			f, err := os.Create(events)
			if err != nil {
				return err
			}
			defer f.Close()
			sinks = append(sinks, awfrun.NewJSONLines(f))
		} else if !live {
			sinks = append(sinks, awfrun.NewJSONLines(os.Stderr))
		}
		if live {
			// Library logs would break the live view.
			slog.SetDefault(slog.New(slog.DiscardHandler))
		}
		rn, w, err := prepareRun(cmd.Context(), r, api)
		if err != nil {
			return err
		}
		if live {
			return runLive(cmd.Context(), rn, w, input, sinks)
		}
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
		defer stop()
		rn.Events = fanout(sinks)
		res, err := rn.Run(ctx, w, input)
		if res.Run != "" {
			out, _ := json.MarshalIndent(res, "", "  ")
			fmt.Fprintln(cmd.OutOrStdout(), string(out))
		}
		if err != nil {
			return fmt.Errorf("%w: %w", errRunFailed, err)
		}
		return nil
	})
	wf.Long = runLong
	wf.Flags().String("input", "", "the run's input, as JSON")
	wf.Flags().String("input-file", "", "a file holding the run's input as JSON, or - for standard input")
	wf.Flags().String("events", "", "write events as JSON lines to this file instead of standard error")
	wf.Flags().Bool("api", false, "run anthropic models through the API instead of Claude Code")
	wf.Flags().Bool("json", false, "print the result as JSON and events as JSON lines, without the live view")
	wf.MarkFlagsMutuallyExclusive("input", "input-file")
	return kindCmd(&cobra.Command{
		Use:   "run",
		Short: "Run a sealed workflow",
	}, wf)
}

func readInput(inline, file string, stdin io.Reader) (any, error) {
	var data []byte
	switch {
	case inline != "":
		data = []byte(inline)
	case file == "-":
		var err error
		if data, err = io.ReadAll(stdin); err != nil {
			return nil, err
		}
	case file != "":
		var err error
		if data, err = os.ReadFile(file); err != nil {
			return nil, err
		}
	default:
		return nil, nil
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("%w: %w", errInputJSON, err)
	}
	return v, nil
}

// prepareRun loads the sealed workflow r names and the runner for it.
func prepareRun(ctx context.Context, r request, api bool) (*awfrun.Runner, awfrun.Workflow, error) {
	d, err := resolve(r)
	if err != nil {
		return nil, awfrun.Workflow{}, err
	}
	f, err := load.ReadWorkflow(d.path, d.scope, d.at, load.RequireSealed)
	if errors.Is(err, load.ErrUnsealed) {
		return nil, awfrun.Workflow{}, fmt.Errorf("%w, seal it or name a sealed version", err)
	}
	if err != nil {
		return nil, awfrun.Workflow{}, err
	}
	rn := &awfrun.Runner{}
	if !api {
		rn.Harnesses = append(rn.Harnesses, claude.Claude{})
		if self, err := os.Executable(); err == nil {
			rn.Recorder = []string{self, "record-server"}
		}
	}
	rn.Harnesses = append(rn.Harnesses, native.New(ctx))
	return rn, awfrun.Workflow{Workflow: f.Compiled, SHA: *f.Doc.SHA}, nil
}

// runLive runs w under the live view.
func runLive(ctx context.Context, rn *awfrun.Runner, w awfrun.Workflow, input any, sinks []awfrun.Sink) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	view := runview.New(w, cancel)
	p := tea.NewProgram(view)
	rn.Events = fanout(append(sinks, runview.Sink{P: p}))
	go func() {
		res, err := rn.Run(ctx, w, input)
		p.Send(runview.Done{Result: res, Err: err})
	}()
	if _, err := p.Run(); err != nil {
		return err
	}
	done := view.Result()
	if done == nil {
		return errRunCancelled
	}
	if done.Err != nil {
		return fmt.Errorf("%w: %w", errShown, done.Err)
	}
	return nil
}

type fanout []awfrun.Sink

func (f fanout) Emit(e awfrun.Event) {
	for _, s := range f {
		s.Emit(e)
	}
}

func isTerminal(f *os.File) bool {
	return term.IsTerminal(int(f.Fd()))
}
