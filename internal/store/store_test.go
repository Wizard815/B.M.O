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

func TestStore_NotesAreNotFiledTwice(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "b.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_ = db.PutRun(Run{ID: "r1", Status: "running", Created: time.Now()})
	n1, added, _ := db.AddNote(Note{RunID: "r1", Kind: "control", Text: "Shop does nothing", Where: "/root/UI/Shop"})
	n2, again, _ := db.AddNote(Note{RunID: "r1", Kind: "control", Text: "Shop does nothing", Where: "/root/UI/Shop"})
	n3, other, _ := db.AddNote(Note{RunID: "r1", Kind: "control", Text: "Shop does nothing", Where: "/root/UI/Shop2"})
	if !added || again || !other || n1 != 1 || n2 != 1 || n3 != 2 {
		t.Fatalf("dedupe: %d %v, %d %v, %d %v", n1, added, n2, again, n3, other)
	}
	r, _ := db.GetRun("r1")
	notes, _ := db.Notes("r1")
	if r.Notes != 2 || len(notes) != 2 {
		t.Fatalf("count %d, notes %d", r.Notes, len(notes))
	}
	if ok, _ := db.DeleteNote("r1", 1); !ok {
		t.Fatal("delete")
	}
	r, _ = db.GetRun("r1")
	if r.Notes != 1 {
		t.Fatalf("count after delete %d", r.Notes)
	}
}

func TestStore_LevelReadsUnityAndUnrealLines(t *testing.T) {
	for text, want := range map[string]string{
		"NullReferenceException: Object reference not set to an instance of an object": "error",
		"System.InvalidOperationException: bad state":                                  "error",
		"Crash!!!":                                           "error",
		"Received signal SIGSEGV":                            "error",
		"LogTemp: Error: the door has no key":                "error",
		"[2026.12.15-10.00.00:000][  0]LogCore: Error: boom": "error",
		"Fatal error: [File:Unknown] [Line: 0]":              "error",
		"Assertion failed: Health >= 0":                      "error",
		"LogTemp: Warning: slow frame":                       "warning",
		"LogTemp: Display: Error: is just a word here":       "info",
		"No Exceptions here":                                 "info",
		"[bmo] {\"bmo\":\"death\"}":                          "info",
	} {
		if got := Level(text); got != want {
			t.Errorf("%q: %s, want %s", text, got, want)
		}
	}
}
