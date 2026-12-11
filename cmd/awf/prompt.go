package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dwwescalelol/awf-cli/internal/adapter"
	"github.com/dwwescalelol/awf-cli/internal/adapter/claude"
	"github.com/dwwescalelol/awf-cli/internal/schema"
	"github.com/spf13/cobra"
)

var importers = map[string]adapter.Importer{
	"claude": claude.Adapter{},
}

// importExample is the example workflow an import prompt shows.
const importExample = "feat-dev-small"

func promptCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "prompt",
		Short: "Print a prompt for an agent to carry out",
	}
	cmd.AddCommand(promptImportCmd())
	return cmd
}

const promptImportLong = `Print a prompt that has an agent convert <path>, in a foreign format, into a
workflow draft in the store.

The prompt holds the spec rules, where each field comes from in the format,
and the awf commands the agent runs. Printing it changes nothing. Pipe it to
an agent:

  awf prompt import ./my-plugin --format claude | claude -p`

func promptImportCmd() *cobra.Command {
	names := slices.Sorted(func(yield func(string) bool) {
		for name := range importers {
			if !yield(name) {
				return
			}
		}
	})
	cmd := &cobra.Command{
		Use:   "import <path> --format <format>",
		Short: "Print a prompt that imports a foreign format into the store",
		Long:  promptImportLong,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			format, _ := cmd.Flags().GetString("format")
			out, err := importPrompt(args[0], format)
			if err != nil {
				return err
			}
			fmt.Print(out)
			return nil
		},
	}
	cmd.Flags().String("format", "", "source format: "+strings.Join(names, ", "))
	cmd.MarkFlagRequired("format")
	cmd.RegisterFlagCompletionFunc("format", cobra.FixedCompletions(names, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}

func importPrompt(path, format string) (string, error) {
	importer, ok := importers[format]
	if !ok {
		return "", fmt.Errorf("%q: %w", format, errFormat)
	}
	if _, err := os.Stat(path); err != nil {
		return "", err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	example, err := schema.Example(importExample)
	if err != nil {
		return "", err
	}
	return adapter.ImportPrompt(adapter.Import{
		Format:  format,
		Path:    abs,
		Spec:    schema.Spec,
		Example: example,
		Sources: importer.Sources(),
	}), nil
}
