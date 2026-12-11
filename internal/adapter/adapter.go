// Package adapter defines how a foreign format converts to and from an AWF
// manifest. Each format lives in its own package under internal/adapter and
// imports manifest only. No adapter touches the internal model.
package adapter

import "github.com/dwwescalelol/awf-cli/internal/manifest"

// File is one file an exporter writes, at Path relative to the export
// directory.
type File struct {
	Path string
	Data []byte
}

// Loss is a field the target format cannot carry. Path names the field in
// the AWF document.
type Loss struct {
	Path   string
	Reason string
}

func (l Loss) String() string { return l.Path + ": " + l.Reason }

// Exporter turns a sealed AWF manifest into a foreign format's files.
type Exporter interface {
	ExportWorkflow(doc *manifest.Workflow) ([]File, []Loss, error)
	ExportTask(name string, doc *manifest.TaskDocument) ([]File, []Loss, error)
}

// Importer describes where a foreign format holds each part of an AWF
// document. An agent follows it, with the rules ImportPrompt adds, to write
// the document.
type Importer interface {
	Sources() string
}
