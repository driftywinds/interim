package server

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRuntimeOrphanSweepIsOptIn(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	result := env.upload(t, "", "known.bin", []byte("known bytes"))
	if result.Status != 201 {
		t.Fatalf("upload status = %d: %s", result.Status, result.Body)
	}
	orphanKey := "files/objects/" + strings.Repeat("a", 22)
	env.fake.putObject(orphanKey, []byte("orphan"), time.Now().Add(-time.Hour))

	deleted, err := env.server.deepSweep(context.Background(), false)
	if err != nil || deleted != 0 {
		t.Fatalf("default runtime sweep = %d / %v, want disabled", deleted, err)
	}
	if !env.fake.exists(orphanKey) {
		t.Fatal("runtime sweep ran without an explicit opt-in")
	}

	env.server.cfg.SweepOrphans = true
	deleted, err = env.server.deepSweep(context.Background(), false)
	if err != nil || deleted != 1 {
		t.Fatalf("opted-in runtime sweep = %d / %v, want one deletion", deleted, err)
	}
	if env.fake.exists(orphanKey) {
		t.Fatal("opted-in runtime sweep did not delete owned orphan")
	}
}

func TestSweepOnStartupOptInAlsoKeepsRuntimeSweepEnabled(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	if env.upload(t, "", "known.bin", []byte("known bytes")).Status != 201 {
		t.Fatal("upload failed")
	}
	orphanKey := "files/objects/" + strings.Repeat("a", 22)
	env.fake.putObject(orphanKey, []byte("orphan"), time.Now().Add(-time.Hour))
	env.server.cfg.SweepOnStartup = true

	deleted, err := env.server.deepSweep(context.Background(), false)
	if err != nil || deleted != 1 {
		t.Fatalf("SweepOnStartup runtime sweep = %d / %v, want one deletion", deleted, err)
	}
	if env.fake.exists(orphanKey) {
		t.Fatal("SweepOnStartup did not enable the opted-in runtime sweep")
	}
}

func TestDeepSweepLeavesForeignKeysAndDeletesOwnedOrphan(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	if env.upload(t, "", "known.bin", []byte("known bytes")).Status != 201 {
		t.Fatal("upload failed")
	}
	foreignKeys := []string{
		"files/foreign-object",
		"files/objects/foreign",
		"files/objects/" + strings.Repeat("c", 22) + "/nested",
		"files/uploads/not-owned",
	}
	for _, key := range foreignKeys {
		env.fake.putObject(key, []byte("foreign"), time.Now().Add(-time.Hour))
	}
	orphanKey := "files/objects/" + strings.Repeat("a", 22)
	env.fake.putObject(orphanKey, []byte("orphan"), time.Now().Add(-time.Hour))
	env.server.cfg.SweepOrphans = true

	deleted, err := env.server.deepSweep(context.Background(), false)
	if err != nil || deleted != 1 {
		t.Fatalf("owned runtime sweep = %d / %v, want one deletion", deleted, err)
	}
	if env.fake.exists(orphanKey) {
		t.Fatal("owned orphan was not deleted")
	}
	for _, key := range foreignKeys {
		if !env.fake.exists(key) {
			t.Fatalf("deep sweep deleted foreign key %q", key)
		}
	}
}

func TestDeepSweepRatioUsesListedKnownObjects(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	result := env.upload(t, "", "known.bin", []byte("known bytes"))
	if result.Status != 201 {
		t.Fatalf("upload status = %d: %s", result.Status, result.Body)
	}
	file, err := env.store.FileByID(context.Background(), result.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.fake.Delete(context.Background(), file.ObjectKey); err != nil {
		t.Fatal(err)
	}
	orphans := []string{
		"files/objects/" + strings.Repeat("a", 22),
		"files/objects/" + strings.Repeat("b", 22),
	}
	for _, key := range orphans {
		env.fake.putObject(key, []byte("orphan"), time.Now().Add(-time.Hour))
	}
	env.server.cfg.SweepOnStartup = true

	deleted, err := env.server.deepSweep(context.Background(), true)
	if err == nil || deleted != 0 {
		t.Fatalf("sweep with missing known objects = %d / %v, want refusal", deleted, err)
	}
	for _, key := range orphans {
		if !env.fake.exists(key) {
			t.Fatalf("ratio guard deleted %q despite no listed known object", key)
		}
	}
}
