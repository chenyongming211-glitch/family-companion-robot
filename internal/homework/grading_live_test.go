//go:build homeworkvisionlive

package homework

import (
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

// No live provider is contacted by a build tag or environment variables
// alone. One explicit selection runs one synthetic worksheet, four calls.
var liveWorksheet string

func init() {
	flag.Func("xiaoman-live-worksheet", "billable synthetic check: carry, borrow or double, optionally suffixed with -revise, or carry-angle or carry-blank", func(name string) error {
		if name == "" || liveWorksheet != "" {
			return errors.New("select one worksheet exactly once")
		}
		liveWorksheet = name
		return nil
	})
}

// The test runner can repeat the same test via -count or -cpu. Do not
// interpret repetition within this process as a second paid selection.
var worksheetStarted bool

func TestGradingLive(t *testing.T) {
	if liveWorksheet == "" {
		t.Skip("no billable worksheet selected")
	}
	if worksheetStarted {
		t.Skip("worksheet already attempted in this process")
	}
	for _, e := range exercises {
		steps, ok := e.series(liveWorksheet)
		if !ok {
			continue
		}
		v, err := NewVision(os.Getenv("QWEN_REALTIME_URL"), os.Getenv("DASHSCOPE_API_KEY"))
		if err != nil {
			t.Fatal("missing or invalid cloud vision configuration")
		}
		dir, err := os.MkdirTemp("", "xiaoman-"+liveWorksheet+"-")
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("synthetic review directory: %s", dir)
		worksheetStarted = true
		e.run(t, v, steps, func(name string, a Analysis) {
			// Keep only the parsed synthetic response for manual review. Never
			// print the model text, original request, authorization or image.
			data, err := json.MarshalIndent(a, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name+".json"), data, 0600); err != nil {
				t.Fatal(err)
			}
		})
		return
	}
	t.Fatal("select exactly one known worksheet")
}
