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
// creates or changes it.
const recordTool = "record_artifact"

// recordServer is the name an agent's MCP config gives the record server.
const recordServer = "awf_run"

// ArtifactRecord is an artifact an attempt recorded before creating or
// changing it. A record does not prove the artifact exists.
type ArtifactRecord struct {
	Artifact string    `json:"artifact"`
	Ref      string    `json:"ref"`
	Time     time.Time `json:"time"`
}

type recordArgs struct {
	Artifact string `json:"artifact" jsonschema:"the artifact's name"`
	Ref      string `json:"ref" jsonschema:"where the artifact is or will be: a path, URL or id"`
}

// ServeRecords serves the record tool on stdin and stdout. Each call appends
// a record to the file at path. names lists the artifacts the task declares.
func ServeRecords(ctx context.Context, path string, names []string) error {
	s := mcp.NewServer(&mcp.Implementation{Name: recordServer, Version: build.Version}, nil)
	desc := "Record an artifact before you create or change it. Call it once per artifact, before the call that creates it."
	mcp.AddTool(s, &mcp.Tool{Name: recordTool, Description: desc}, func(_ context.Context, _ *mcp.CallToolRequest, a recordArgs) (*mcp.CallToolResult, any, error) {
		if !slices.Contains(names, a.Artifact) {
			return nil, nil, fmt.Errorf("unknown artifact %q, the task declares %v", a.Artifact, names)
		}
		if err := appendRecord(path, ArtifactRecord{Artifact: a.Artifact, Ref: a.Ref, Time: time.Now().UTC()}); err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "recorded"}}}, nil, nil
	})
	return s.Run(ctx, &mcp.StdioTransport{})
}

func appendRecord(path string, r ArtifactRecord) error {
	data, err := json.Marshal(r)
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

// readRecords reads the records in the file at path. A missing file holds
// none.
func readRecords(path string) []ArtifactRecord {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []ArtifactRecord
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r ArtifactRecord
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			out = append(out, r)
		}
	}
	return out
}
