package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/dwwescalelol/awf-cli/internal/adapter"
	"github.com/dwwescalelol/awf-cli/internal/adapter/claude"
	"github.com/dwwescalelol/awf-cli/internal/load"
	"github.com/dwwescalelol/awf-cli/internal/store"
	"github.com/spf13/cobra"
)

var (
	errIntoScope = errors.New("inside an awf scope")
	errFormat    = errors.New("unknown export format")
)

// formatAWF copies the sealed document as it is. Every other format is an
// adapter that converts the document's manifest.
const formatAWF = "awf"

var exporters = map[string]adapter.Exporter{
	"claude": claude.Adapter{},
}

func exportCmd() *cobra.Command {
	return kindCmd(&cobra.Command{
		Use:   "export",
		Short: "Copy a sealed workflow or task to a file outside an awf scope",
	}, exportKindCmd(store.Workflow), exportKindCmd(store.Task))
}

const exportLong = `Copy a sealed document to <path>, a file outside any awf scope.

The source is a document in any namespace, or a file given by -f. Export
refuses a draft, an unsealed file, and a <path> that already exists.

--format awf, the default, copies the document to the file <path>. Any other
format writes that format's files to the directory <path> and warns about each
field the format cannot carry. Formats: claude.`

func exportKindCmd(kind store.DocumentKind) *cobra.Command {
	cmd := documentCmd(kind, "Copy a sealed "+kind.String()+" to a file outside an awf scope", func(cmd *cobra.Command, r request) error {
		format, _ := cmd.Flags().GetString("format")
		e, err := exportDocument(r, format)
		if err != nil {
			return err
		}
		for _, l := range e.losses {
			warn(l.String())
		}
		fmt.Println(formatExported(e))
		return nil
	})
	cmd.Flags().String("format", formatAWF, "export format: "+formatAWF+" or claude")
	formats := []cobra.Completion{formatAWF}
	for name := range exporters {
		formats = append(formats, name)
	}
	cmd.RegisterFlagCompletionFunc("format", cobra.FixedCompletions(formats, cobra.ShellCompDirectiveNoFileComp))
	cmd.Use = kind.String() + " ([<namespace>#]<id>[@<version>] | -f <path>) <path>"
	cmd.Long = exportLong
	cmd.Args = destArgs(kind, "<path>", true)
	return cmd
}

type exported struct {
	kind   store.DocumentKind
	from   string
	path   string
	losses []adapter.Loss
}

func formatExported(e exported) string {
	return fmt.Sprintf("exported %s %s\n%s", e.kind, e.from, e.path)
}

func exportDocument(r request, format string) (exported, error) {
	exporter, ok := exporters[format]
	if !ok && format != formatAWF {
		return exported{}, fmt.Errorf("%q: %w", format, errFormat)
	}
	dest := r.args[sourceArgs(r.file)]
	if format == formatAWF {
		if err := checkKind(dest, r.kind); err != nil {
			return exported{}, err
		}
	}
	if store.InScope(dest) {
		return exported{}, fmt.Errorf("%s: %w, export writes outside one", dest, errIntoScope)
	}
	d, err := resolve(r)
	if err != nil {
		return exported{}, err
	}
	if d.at != nil && d.at.Draft || store.IsDraft(d.path) && store.InScope(d.path) {
		return exported{}, fmt.Errorf("%s: %w, seal it or name a sealed version", d.path, errUnsealed)
	}
	var files []adapter.File
	var losses []adapter.Loss
	if r.kind == store.Task {
		files, losses, err = exportTask(d, exporter)
	} else {
		files, losses, err = exportWorkflow(d, exporter)
	}
	if err != nil {
		return exported{}, err
	}
	if format == formatAWF {
		data, err := os.ReadFile(d.path)
		if err != nil {
			return exported{}, err
		}
		files = []adapter.File{{Data: data}}
	} else if _, err := os.Lstat(dest); err == nil {
		return exported{}, fmt.Errorf("%s: %w", dest, store.ErrExists)
	}
	for _, f := range files {
		path := filepath.Join(dest, f.Path)
		err := store.Create(path, f.Data)
		if errors.Is(err, fs.ErrExist) {
			return exported{}, fmt.Errorf("%s: %w", path, store.ErrExists)
		}
		if err != nil {
			return exported{}, err
		}
	}
	return exported{kind: r.kind, from: origin(d), path: dest, losses: losses}, nil
}

// exportTask checks the task is sealed and, given an exporter, converts it.
func exportTask(d document, exporter adapter.Exporter) ([]adapter.File, []adapter.Loss, error) {
	f, err := load.ReadTask(d.path, d.at)
	if err := exportable(d.path, hasSHA(f), err); err != nil || exporter == nil {
		return nil, nil, err
	}
	name := store.Stem(d.path)
	if d.at != nil {
		name = d.at.ID.Name()
	}
	return exporter.ExportTask(name, f.Doc)
}

// exportWorkflow checks the workflow is sealed and, given an exporter,
// converts it.
func exportWorkflow(d document, exporter adapter.Exporter) ([]adapter.File, []adapter.Loss, error) {
	f, err := load.ReadWorkflow(d.path, d.scope, d.at)
	if err := exportable(d.path, hasSHA(f), err); err != nil || exporter == nil {
		return nil, nil, err
	}
	return exporter.ExportWorkflow(f.Doc)
}

func exportable(path string, sealed bool, err error) error {
	if err != nil {
		return err
	}
	if !sealed {
		return fmt.Errorf("%s: %w, seal it or name a sealed version", path, errUnsealed)
	}
	return nil
}
