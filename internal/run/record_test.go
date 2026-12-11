package run

import (
	"path/filepath"
	"testing"
	"time"
)

func TestReadRecordsAppliesConfirmations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.jsonl")
	now := time.Now()
	for _, e := range []entry{
		{Op: "record", ID: "a", Artifact: "roll", Intent: "rolls/?", Time: now},
		{Op: "record", ID: "b", Artifact: "roll", Intent: "rolls/?", Time: now},
		{Op: "confirm", ID: "a", Location: "rolls/1.json", Time: now},
	} {
		if err := appendEntry(path, e); err != nil {
			t.Fatal(err)
		}
	}
	got := readRecords(path)
	if len(got) != 2 || got[0].State != Confirmed || got[0].Location != "rolls/1.json" || got[1].State != Pending || got[1].Location != "" {
		t.Fatalf("records = %+v", got)
	}
}
