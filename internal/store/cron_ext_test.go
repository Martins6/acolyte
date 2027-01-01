package store

import (
	"errors"
	"testing"
	"time"

	"github.com/martins6/acolyte/internal/store/orch"
)

func timePtr(t time.Time) *time.Time { return &t }

func TestAddCronJobStrictDuplicate(t *testing.T) {
	s, _ := openTest(t)
	job := orch.CronJob{Title: "hello", Kind: "shell", Spec: "@every 1h", Enabled: true}
	if err := s.Orch().AddCronJob(job); err != nil {
		t.Fatalf("AddCronJob() error: %v", err)
	}
	if err := s.Orch().AddCronJob(job); !errors.Is(err, orch.ErrJobExists) {
		t.Fatalf("AddCronJob(duplicate) error = %v, want ErrJobExists", err)
	}

	inserted, err := s.Orch().AddCronJobIfMissing(orch.CronJob{
		Title: "hello", Kind: "shell", Spec: "@every 2h", Enabled: true,
	})
	if err != nil {
		t.Fatalf("AddCronJobIfMissing() error: %v", err)
	}
	if inserted {
		t.Fatal("AddCronJobIfMissing(duplicate) inserted = true, want false")
	}
}

func TestDeleteAndEnableCronJob(t *testing.T) {
	s, _ := openTest(t)
	job := orch.CronJob{Title: "hello", Kind: "shell", Spec: "@every 1h", Enabled: true}
	if err := s.Orch().AddCronJob(job); err != nil {
		t.Fatalf("AddCronJob() error: %v", err)
	}

	if err := s.Orch().SetCronJobEnabled("hello", false); err != nil {
		t.Fatalf("SetCronJobEnabled() error: %v", err)
	}
	got, err := s.Orch().GetCronJobByTitle("hello")
	if err != nil {
		t.Fatalf("GetCronJobByTitle() error: %v", err)
	}
	if got.Enabled {
		t.Error("job enabled = true, want false")
	}

	if err := s.Orch().DeleteCronJob("hello"); err != nil {
		t.Fatalf("DeleteCronJob() error: %v", err)
	}
	if _, err := s.Orch().GetCronJobByTitle("hello"); !errors.Is(err, orch.ErrJobNotFound) {
		t.Fatalf("GetCronJobByTitle() error = %v, want ErrJobNotFound", err)
	}
	if err := s.Orch().DeleteCronJob("hello"); !errors.Is(err, orch.ErrJobNotFound) {
		t.Fatalf("DeleteCronJob(missing) error = %v, want ErrJobNotFound", err)
	}
	if err := s.Orch().SetCronJobEnabled("missing", true); !errors.Is(err, orch.ErrJobNotFound) {
		t.Fatalf("SetCronJobEnabled(missing) error = %v, want ErrJobNotFound", err)
	}
}

func TestDueCronJobsAndClaim(t *testing.T) {
	s, _ := openTest(t)
	now := time.Now().UTC()
	past := now.Add(-time.Hour)
	future := now.Add(time.Hour)

	due := orch.CronJob{Title: "due", Kind: "shell", Spec: "@every 1h", Enabled: true, NextRunAt: &past}
	futureJob := orch.CronJob{Title: "future", Kind: "shell", Spec: "@every 1h", Enabled: true, NextRunAt: &future}
	disabled := orch.CronJob{Title: "disabled", Kind: "shell", Spec: "@every 1h", Enabled: false, NextRunAt: &past}
	for _, job := range []orch.CronJob{due, futureJob, disabled} {
		if err := s.Orch().AddCronJob(job); err != nil {
			t.Fatalf("AddCronJob(%s) error: %v", job.Title, err)
		}
	}

	jobs, err := s.Orch().DueCronJobs(now)
	if err != nil {
		t.Fatalf("DueCronJobs() error: %v", err)
	}
	if len(jobs) != 1 || jobs[0].Title != "due" {
		t.Fatalf("due jobs = %+v, want due only", jobs)
	}

	next := now.Add(time.Hour)
	claimed, err := s.Orch().ClaimCronJob(jobs[0].ID, jobs[0].NextRunAt, next)
	if err != nil {
		t.Fatalf("ClaimCronJob() error: %v", err)
	}
	if !claimed {
		t.Fatal("ClaimCronJob() = false, want true")
	}
	claimed, err = s.Orch().ClaimCronJob(jobs[0].ID, jobs[0].NextRunAt, next.Add(time.Hour))
	if err != nil {
		t.Fatalf("ClaimCronJob(second) error: %v", err)
	}
	if claimed {
		t.Fatal("ClaimCronJob(second) = true, want false")
	}

	updated, err := s.Orch().GetCronJobByTitle("due")
	if err != nil {
		t.Fatalf("GetCronJobByTitle() error: %v", err)
	}
	if updated.NextRunAt == nil || !updated.NextRunAt.Equal(next) {
		t.Errorf("next run = %v, want %v", updated.NextRunAt, next)
	}

	if err := s.Orch().MarkCronJobRun(updated.ID, now); err != nil {
		t.Fatalf("MarkCronJobRun() error: %v", err)
	}
	updated, err = s.Orch().GetCronJobByTitle("due")
	if err != nil {
		t.Fatalf("GetCronJobByTitle() error: %v", err)
	}
	if updated.LastRunAt == nil || !updated.LastRunAt.Equal(now) {
		t.Errorf("last run = %v, want %v", updated.LastRunAt, now)
	}
}

func TestCronRouteLifecycle(t *testing.T) {
	s, _ := openTest(t)
	now := time.Now().UTC()
	route := orch.CronRoute{
		AgentTarget: "valet", ChatID: 10, Text: "output",
		OpenCodeSessionID: "ses_x", SourceMessageID: "msg_x", CreatedAt: now,
	}
	if err := s.Orch().AddCronRoute(route); err != nil {
		t.Fatalf("AddCronRoute() error: %v", err)
	}
	due, err := s.Orch().DueCronRoutes(now, 10)
	if err != nil || len(due) != 1 || due[0].Text != "output" {
		t.Fatalf("DueCronRoutes() = %+v, %v", due, err)
	}
	next := now.Add(time.Minute)
	if err := s.Orch().MarkCronRouteRetry(due[0].ID, 1, next, "busy"); err != nil {
		t.Fatalf("MarkCronRouteRetry() error: %v", err)
	}
	if due, _ := s.Orch().DueCronRoutes(now, 10); len(due) != 0 {
		t.Errorf("DueCronRoutes(before retry) = %+v, want none", due)
	}
	if due, _ := s.Orch().DueCronRoutes(next, 10); len(due) != 1 || due[0].Attempts != 1 {
		t.Errorf("DueCronRoutes(retry) = %+v", due)
	}
	if err := s.Orch().MarkCronRouteDelivered(due[0].ID, next); err != nil {
		t.Fatalf("MarkCronRouteDelivered() error: %v", err)
	}
	if due, _ := s.Orch().DueCronRoutes(next.Add(time.Hour), 10); len(due) != 0 {
		t.Errorf("DueCronRoutes(delivered) = %+v, want none", due)
	}
}

func TestRequeueCronJob(t *testing.T) {
	s, _ := openTest(t)
	job := orch.CronJob{Title: "requeue", Kind: "shell", Spec: "@every 1h", Enabled: true}
	if err := s.Orch().AddCronJob(job); err != nil {
		t.Fatalf("AddCronJob() error: %v", err)
	}
	stored, err := s.Orch().GetCronJobByTitle("requeue")
	if err != nil {
		t.Fatalf("GetCronJobByTitle() error: %v", err)
	}
	next := time.Now().UTC().Add(30 * time.Second)
	if err := s.Orch().RequeueCronJob(stored.ID, next); err != nil {
		t.Fatalf("RequeueCronJob() error: %v", err)
	}
	stored, err = s.Orch().GetCronJobByTitle("requeue")
	if err != nil {
		t.Fatalf("GetCronJobByTitle() error: %v", err)
	}
	if stored.NextRunAt == nil || !stored.NextRunAt.Equal(next) {
		t.Errorf("next run = %v, want %v", stored.NextRunAt, next)
	}
}

func TestSessions(t *testing.T) {
	s, _ := openTest(t)
	now := time.Now().UTC()

	created, err := s.Orch().UpsertSession("cron:one", "ses_1", now)
	if err != nil {
		t.Fatalf("UpsertSession() error: %v", err)
	}
	if created.Thread != "cron:one" || created.OpenCodeSessionID != "ses_1" {
		t.Errorf("session = %+v", created)
	}

	updated, err := s.Orch().UpsertSession("cron:one", "ses_2", now.Add(time.Minute))
	if err != nil {
		t.Fatalf("UpsertSession(update) error: %v", err)
	}
	if updated.ID != created.ID || updated.OpenCodeSessionID != "ses_2" {
		t.Errorf("updated session = %+v, want same id and ses_2", updated)
	}

	latest, ok, err := s.Orch().LatestSession()
	if err != nil || !ok {
		t.Fatalf("LatestSession() = %+v, %v, %v", latest, ok, err)
	}
	if latest.OpenCodeSessionID != "ses_2" {
		t.Errorf("latest = %+v, want ses_2", latest)
	}

	if err := s.Orch().TouchSession("cron:one", now.Add(2*time.Minute)); err != nil {
		t.Fatalf("TouchSession() error: %v", err)
	}
	if err := s.Orch().TouchSession("missing", now); !errors.Is(err, orch.ErrSessionNotFound) {
		t.Fatalf("TouchSession(missing) error = %v, want ErrSessionNotFound", err)
	}
	if _, ok, err := s.Orch().GetSessionByThread("missing"); err != nil || ok {
		t.Errorf("GetSessionByThread(missing) = ok:%v err:%v, want false/nil", ok, err)
	}
	found, ok, err := s.Orch().GetSessionByOpenCodeID("ses_2")
	if err != nil || !ok || found.Thread != "cron:one" {
		t.Errorf("GetSessionByOpenCodeID(ses_2) = %+v, %v, %v", found, ok, err)
	}
	if _, ok, err := s.Orch().GetSessionByOpenCodeID("ses_missing"); err != nil || ok {
		t.Errorf("GetSessionByOpenCodeID(missing) = ok:%v err:%v, want false/nil", ok, err)
	}
}

func TestAppendLog(t *testing.T) {
	s, _ := openTest(t)
	if err := s.Orch().AppendLog("info", "cron:test", "hello", `{"x":1}`, time.Now().UTC()); err != nil {
		t.Fatalf("AppendLog() error: %v", err)
	}
	var count int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM orch_logs`).Scan(&count); err != nil {
		t.Fatalf("count logs: %v", err)
	}
	if count != 1 {
		t.Errorf("log count = %d, want 1", count)
	}
}

func TestUpsertCronJobIfMatch(t *testing.T) {
	s, _ := openTest(t)
	capability := orch.CronJob{
		Title: "digest", Owner: "memory-learn", Kind: "routine", Routine: "digest",
		RoutineArgs: `{"days":1}`, Spec: "@every 60m", Enabled: true,
	}

	// Insert when the title is free.
	matched, err := s.Orch().UpsertCronJobIfMatch(capability, "memory-learn", "routine", "digest")
	if err != nil {
		t.Fatalf("UpsertCronJobIfMatch(insert) error: %v", err)
	}
	if !matched {
		t.Fatal("UpsertCronJobIfMatch(insert) = false, want true")
	}

	// Update when the existing row keeps the capability identity.
	update := capability
	update.Spec = "@every 30m"
	update.RoutineArgs = `{"days":2}`
	matched, err = s.Orch().UpsertCronJobIfMatch(update, "memory-learn", "routine", "digest")
	if err != nil {
		t.Fatalf("UpsertCronJobIfMatch(update) error: %v", err)
	}
	if !matched {
		t.Fatal("UpsertCronJobIfMatch(update) = false, want true")
	}
	got, err := s.Orch().GetCronJobByTitle("digest")
	if err != nil {
		t.Fatalf("GetCronJobByTitle() error: %v", err)
	}
	if got.Spec != "@every 30m" {
		t.Errorf("spec = %q, want @every 30m", got.Spec)
	}

	// A user job that grabbed the title blocks the upsert: no match, row
	// untouched.
	if err := s.Orch().DeleteCronJob("digest"); err != nil {
		t.Fatalf("DeleteCronJob() error: %v", err)
	}
	userJob := orch.CronJob{Title: "digest", Owner: "user", Kind: "prompt", Prompt: "hi", Spec: "@every 1h", Enabled: true}
	if err := s.Orch().AddCronJob(userJob); err != nil {
		t.Fatalf("AddCronJob(user) error: %v", err)
	}
	matched, err = s.Orch().UpsertCronJobIfMatch(capability, "memory-learn", "routine", "digest")
	if err != nil {
		t.Fatalf("UpsertCronJobIfMatch(conflict) error: %v", err)
	}
	if matched {
		t.Error("UpsertCronJobIfMatch(conflict) = true, want false")
	}
	after, err := s.Orch().GetCronJobByTitle("digest")
	if err != nil {
		t.Fatalf("GetCronJobByTitle() error: %v", err)
	}
	if after.Owner != "user" || after.Kind != "prompt" || after.Spec != "@every 1h" {
		t.Errorf("user job was overwritten: %+v", after)
	}

	// The job identity must match the expected identity.
	if matched, err := s.Orch().UpsertCronJobIfMatch(userJob, "memory-learn", "routine", "digest"); err == nil || matched {
		t.Fatalf("UpsertCronJobIfMatch(mismatched identity) = %v, %v; want false with error", matched, err)
	}
}

func TestDeleteCronJobsByRoutine(t *testing.T) {
	s, _ := openTest(t)
	for _, job := range []orch.CronJob{
		{Title: "legacy", Owner: "heartbeat", Kind: "routine", Routine: "heartbeat", Spec: "@every 1h", Enabled: true},
		{Title: "dream", Owner: "memory-learn", Kind: "routine", Routine: "dream", Spec: "@every 72h", Enabled: true},
		{Title: "heartbeat", Owner: "user", Kind: "prompt", Prompt: "hi", Spec: "@every 1h", Enabled: true},
	} {
		if err := s.Orch().AddCronJob(job); err != nil {
			t.Fatalf("AddCronJob(%q) error: %v", job.Title, err)
		}
	}
	removed, err := s.Orch().DeleteCronJobsByRoutine("heartbeat")
	if err != nil {
		t.Fatalf("DeleteCronJobsByRoutine() error: %v", err)
	}
	if removed != 1 {
		t.Errorf("removed = %d, want 1", removed)
	}
	if _, err := s.Orch().GetCronJobByTitle("legacy"); !errors.Is(err, orch.ErrJobNotFound) {
		t.Errorf("legacy heartbeat routine job still exists: %v", err)
	}
	if _, err := s.Orch().GetCronJobByTitle("dream"); err != nil {
		t.Errorf("dream routine job was deleted: %v", err)
	}
	if _, err := s.Orch().GetCronJobByTitle("heartbeat"); err != nil {
		t.Errorf("user prompt job titled heartbeat was deleted: %v", err)
	}
}

func TestDeleteCronJobIfMatch(t *testing.T) {
	s, _ := openTest(t)
	capability := orch.CronJob{
		Title: "dream", Owner: "memory-learn", Kind: "routine", Routine: "dream",
		RoutineArgs: `{"days":3}`, Spec: "@every 72h", Enabled: true,
	}
	if err := s.Orch().AddCronJob(capability); err != nil {
		t.Fatalf("AddCronJob(capability) error: %v", err)
	}

	// Matching identity deletes.
	matched, err := s.Orch().DeleteCronJobIfMatch("dream", "memory-learn", "routine", "dream")
	if err != nil {
		t.Fatalf("DeleteCronJobIfMatch(match) error: %v", err)
	}
	if !matched {
		t.Fatal("DeleteCronJobIfMatch(match) = false, want true")
	}
	if _, err := s.Orch().GetCronJobByTitle("dream"); !errors.Is(err, orch.ErrJobNotFound) {
		t.Fatalf("GetCronJobByTitle() error = %v, want ErrJobNotFound", err)
	}

	// A user job with the same title survives a capability delete.
	userJob := orch.CronJob{Title: "dream", Owner: "user", Kind: "prompt", Prompt: "hi", Spec: "@every 1h", Enabled: true}
	if err := s.Orch().AddCronJob(userJob); err != nil {
		t.Fatalf("AddCronJob(user) error: %v", err)
	}
	matched, err = s.Orch().DeleteCronJobIfMatch("dream", "memory-learn", "routine", "dream")
	if err != nil {
		t.Fatalf("DeleteCronJobIfMatch(conflict) error: %v", err)
	}
	if matched {
		t.Error("DeleteCronJobIfMatch(conflict) = true, want false")
	}
	after, err := s.Orch().GetCronJobByTitle("dream")
	if err != nil {
		t.Fatalf("GetCronJobByTitle() error: %v", err)
	}
	if after.Owner != "user" || after.Kind != "prompt" {
		t.Errorf("user job was deleted: %+v", after)
	}

	// Missing titles report no match instead of an error.
	if matched, err := s.Orch().DeleteCronJobIfMatch("missing", "memory-learn", "routine", "dream"); err != nil || matched {
		t.Fatalf("DeleteCronJobIfMatch(missing) = %v, %v; want false, nil", matched, err)
	}
}
