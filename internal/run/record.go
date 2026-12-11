package run

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/dwwescalelol/awf-cli/internal/build"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// recordTool is the tool an agent calls to record an artifact before it
// creates or changes it, and confirmTool the tool it calls after, with the
// artifact's real location.
const (
	recordTool  = "record_artifact"
	confirmTool = "confirm_artifact"
)

// recordServer is the name an agent's MCP config gives the record server.
const recordServer = "awf_run"

// Record states.
const (
	// Pending is an artifact recorded but not confirmed. It may not exist.
	Pending = "pending"
	// Confirmed is an artifact the agent confirmed after creating it.
	Confirmed = "confirmed"
)

// ArtifactRecord is an artifact an attempt recorded before creating or
// changing it, and its location once the agent confirmed it.
type ArtifactRecord struct {
	ID       string `json:"id"`
	Artifact string `json:"artifact"`
	State    string `json:"state"`
	// Intent is where the agent said the artifact would be.
	Intent string `json:"intent"`
	// Location is where the artifact is, once confirmed.
	Location string    `json:"location,omitempty"`
	Time     time.Time `json:"time"`
}

// entry is one line of a record file: a record, or the confirmation of one.
type entry struct {
	Op       string    `json:"op"`
	ID       string    `json:"id"`
	Artifact string    `json:"artifact,omitempty"`
	Intent   string    `json:"intent,omitempty"`
	Location string    `json:"location,omitempty"`
	Time     time.Time `json:"time"`
}

type recordArgs struct {
	Artifact string `json:"artifact" jsonschema:"the artifact's name"`
	Intent   string `json:"intent" jsonschema:"where the artifact will be, as far as you know before creating it"`
}

type confirmArgs struct {
	ID       string `json:"id" jsonschema:"the id record_artifact returned"`
	Location string `json:"location" jsonschema:"where the artifact is: the exact path, URL or id the creating call returned"`
}

// ServeRecords serves the record tools on stdin and stdout. Each call
// appends to the file at path. names lists the artifacts the task declares.
func ServeRecords(ctx context.Context, path string, names []string) error {
	s := mcp.NewServer(&mcp.Implementation{Name: recordServer, Version: build.Version}, nil)
	text := func(t string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: t}}}
	}
	mcp.AddTool(s, &mcp.Tool{Name: recordTool, Description: "Record an artifact before you create or change it. Returns the record's id."}, func(_ context.Context, _ *mcp.CallToolRequest, a recordArgs) (*mcp.CallToolResult, any, error) {
		if !slices.Contains(names, a.Artifact) {
			return nil, nil, fmt.Errorf("unknown artifact %q, the task declares %v", a.Artifact, names)
		}
		id := newID()[:8]
		if err := appendEntry(path, entry{Op: "record", ID: id, Artifact: a.Artifact, Intent: a.Intent, Time: time.Now().UTC()}); err != nil {
			return nil, nil, err
		}
		return text(fmt.Sprintf("recorded %s. After the call that creates the artifact, call %s with id %s and the exact location that call returned.", id, confirmTool, id)), nil, nil
	})
	mcp.AddTool(s, &mcp.Tool{Name: confirmTool, Description: "Confirm a recorded artifact after creating it, with its exact location."}, func(_ context.Context, _ *mcp.CallToolRequest, a confirmArgs) (*mcp.CallToolResult, any, error) {
		if !slices.ContainsFunc(readRecords(path), func(r ArtifactRecord) bool { return r.ID == a.ID }) {
			return nil, nil, fmt.Errorf("no record %q, call %s first", a.ID, recordTool)
		}
		if err := appendEntry(path, entry{Op: "confirm", ID: a.ID, Location: a.Location, Time: time.Now().UTC()}); err != nil {
			return nil, nil, err
		}
		return text("confirmed " + a.ID), nil, nil
	})
	return s.Run(ctx, &mcp.StdioTransport{})
}

func appendEntry(path string, e entry) error {
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(append(data, '\n')); err != nil {
		return err
	}
	return f.Sync()
}

// readRecords reads the records in the file at path, with their
// confirmations applied. A missing file holds none.
func readRecords(path string) []ArtifactRecord {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []ArtifactRecord
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e entry
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		switch e.Op {
		case "record":
			out = append(out, ArtifactRecord{ID: e.ID, Artifact: e.Artifact, State: Pending, Intent: e.Intent, Time: e.Time})
		case "confirm":
			for i := range out {
				if out[i].ID == e.ID {
					out[i].State, out[i].Location = Confirmed, e.Location
				}
			}
		}
	}
	return out
}
