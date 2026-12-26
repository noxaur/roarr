package transcode

import (
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestSummaryOrderAndProgress(t *testing.T) {
	dir := t.TempDir()
	m := New(nil, testTools, dir)
	m.now = func() time.Time { return at(0, 12, 0) }
	m.SetOptions(Options{Enabled: true, Concurrency: 2, Schedule: []Window{{From: 22 * 60, To: 7 * 60}}})
	m.enc, m.saved = EncSVT, 450
	early, late := at(0, 8, 0), at(0, 10, 0)
	skip := Job{ID: "skip", State: Skipped, FinishedAt: late, Message: "already AV1"}
	done := Job{ID: "done", State: Done, FinishedAt: late, SrcBytes: 1000, OutBytes: 550, SavedBytes: 450}
	fail := Job{ID: "fail", State: Failed, FinishedAt: early, Message: "ffmpeg failed"}
	last := Job{ID: "last", State: Queued, QueuedAt: late}
	first := Job{ID: "first", State: Queued, QueuedAt: early}
	second := Job{ID: "second", State: Queued, QueuedAt: early}
	run := Job{ID: "run", State: Running, QueuedAt: early, Paused: true, Percent: 41.5, Speed: "1.2x"}
	recent := Job{ID: "recent", State: Failed, FinishedAt: late}
	m.jobs = []*Job{&skip, &done, &fail, &last, &first, &second}
	for range 20 {
		m.jobs = append(m.jobs, &Job{State: Skipped, FinishedAt: early})
	}
	m.jobs = append(m.jobs, &run, &recent)
	original := slices.Clone(m.jobs)
	full, summary := m.Status(), m.Summary()
	if !slices.Equal(m.jobs, original) {
		t.Fatal("reading status reordered the queue")
	}
	if len(full.Jobs) != 28 || !slices.Equal(full.Jobs[:8], []Job{run, first, second, last, skip, done, recent, fail}) {
		t.Fatalf("full status order: %+v", full.Jobs)
	}
	want := full
	want.Jobs = append([]Job{run, first, second, last, recent, fail, done, skip}, full.Jobs[8:20]...)
	if !reflect.DeepEqual(summary, want) {
		t.Fatalf("summary = %+v, want %+v", summary, want)
	}
	m.update(&run, func(j *Job) { j.Percent = 75 })
	if summary.Jobs[0].Percent != 41.5 || m.Summary().Jobs[0].Percent != 75 {
		t.Fatal("progress must be live on the next poll and stable in earlier snapshots")
	}
	m.SetPaused(true)
	again := New(nil, testTools, dir).Summary()
	if !again.Paused || again.Counts.Running != 0 || again.Counts.Queued != 4 || again.BytesSaved != 450 ||
		again.Jobs[2].ID != "run" || again.Jobs[2].Percent != 0 || again.Jobs[2].Paused {
		t.Fatalf("restarted queue: %+v", again)
	}
}
