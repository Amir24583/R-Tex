package db

import (
	"io/fs"
	"testing"
	"testing/fstest"
)

// A database from before 0014 can hold Claude-plan profiles. Migration 0014
// replaces the format CHECK, so it must keep allowing them.
func TestClaudePlanProfileSurvivesMigration0014(t *testing.T) {
	dsn := scratchDSN(t, "claude_plan_0014")
	pre0014 := fstest.MapFS{}
	entries, err := fs.ReadDir(migrationsFS(), ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || e.Name() >= "0014_" {
			continue
		}
		data, err := fs.ReadFile(migrationsFS(), e.Name())
		if err != nil {
			t.Fatal(err)
		}
		pre0014[e.Name()] = &fstest.MapFile{Data: data}
	}
	d, err := openWithMigrations(dsn, pre0014)
	if err != nil {
		t.Fatalf("open pre-0014: %v", err)
	}
	insert := `INSERT INTO llm_profiles(name, format, model) VALUES ($1, 'claude-plan', 'sonnet')`
	if _, err := d.Exec(insert, "plan-before"); err != nil {
		d.Close()
		t.Fatal(err)
	}
	d.Close()

	d, err = Open(dsn)
	if err != nil {
		t.Fatalf("upgrade with a Claude-plan profile: %v", err)
	}
	defer d.Close()
	if _, err := d.Exec(insert, "plan-after"); err != nil {
		t.Fatalf("new Claude-plan profile after the upgrade: %v", err)
	}
}
