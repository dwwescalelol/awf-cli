package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/dwwescalelol/awf-cli/internal/load"
	awfrun "github.com/dwwescalelol/awf-cli/internal/run"
	"github.com/dwwescalelol/awf-cli/internal/store"
	"github.com/spf13/cobra"
)

var (
	errInputJSON = errors.New("input is not JSON")
	errRunFailed = errors.New("run failed")
)

const runLong = `Run a sealed workflow and print the result of its last task as JSON.

The run's input is a JSON value, given by --input or read from --input-file.
--input-file - reads standard input. Without either, the input is null.

Each task runs on the first model of its model chain that awf can run. An
anthropic model runs in headless Claude Code (claude -p) on your Claude Code
login. Every other model calls its provider's API.

With --api, an anthropic model calls the API too. A provider's API needs its
credentials: ANTHROPIC_API_KEY, GEMINI_API_KEY or GOOGLE_API_KEY,
OPENAI_API_KEY, or a local Ollama server at OLLAMA_HOST.

Events are written as JSON lines to standard error, or to --events.`

func runCmd() *cobra.Command {
	wf := documentCmd(store.Workflow, "Run a sealed workflow", func(cmd *cobra.Command, r request) error {
		flags := cmd.Flags()
		inline, _ := flags.GetString("input")
		file, _ := flags.GetString("input-file")
		events, _ := flags.GetString("events")
		api, _ := flags.GetBool("api")
		input, err := readInput(inline, file, cmd.InOrStdin())
		if err != nil {
			return err
		}
		sink := io.Writer(os.Stderr)
		if events != "" {
			f, err := os.Create(events)
			if err != nil {
				return err
			}
			defer f.Close()
			sink = f
		}
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
		defer stop()
		res, err := runWorkflow(ctx, r, input, api, awfrun.NewJSONLines(sink))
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

func runWorkflow(ctx context.Context, r request, input any, api bool, sink awfrun.Sink) (awfrun.Result, error) {
	d, err := resolve(r)
	if err != nil {
		return awfrun.Result{}, err
	}
	f, err := load.ReadWorkflow(d.path, d.scope, d.at, load.RequireSealed)
	if errors.Is(err, load.ErrUnsealed) {
		return awfrun.Result{}, fmt.Errorf("%w, seal it or name a sealed version", err)
	}
	if err != nil {
		return awfrun.Result{}, err
	}
	rn := &awfrun.Runner{Models: awfrun.NewGenkit(ctx), Events: sink}
	if !api {
		rn.Agents = awfrun.Claude{}
	}
	return rn.Run(ctx, awfrun.Workflow{Workflow: f.Compiled, SHA: *f.Doc.SHA}, input)
}
