package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestStore_LevelAndExpectedNoise(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "b.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_ = db.PutRun(Run{ID: "r1", Status: "running", Created: time.Now()})
	_ = db.AddLogs("r1", []LogLine{
		{Text: "SCRIPT ERROR: Invalid call"},
		{Text: "WARNING: something odd"},
		{Text: "ERROR: Condition \"status < 0\" is true. at: init_output_device (drivers/alsa/audio_driver_alsa.cpp:97)"},
		{Text: "WARNING: Could not set V-Sync mode, as changing V-Sync mode is not supported by the graphics driver."},
		{Text: "hello"},
	})
	r, _ := db.GetRun("r1")
	if r.Errors != 1 || r.Warnings != 1 {
		t.Fatalf("errors %d warnings %d", r.Errors, r.Warnings)
	}
	errs, _ := db.Logs("r1", 0, "error", 10)
	if len(errs) != 1 || errs[0].Text != "SCRIPT ERROR: Invalid call" {
		t.Fatalf("%+v", errs)
	}
}
