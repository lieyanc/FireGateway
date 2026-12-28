package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestGenerateReleaseNotesHistory(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		output, err := git(dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return output
	}
	run("init")
	run("config", "user.name", "Release Test")
	run("config", "user.email", "test@example.com")
	run("config", "commit.gpgsign", "false")
	run("config", "tag.gpgsign", "false")
	run("commit", "--allow-empty", "-m", "chore: previous release")
	previous := run("rev-parse", "HEAD")
	run("tag", "dev")
	run("tag", "v1.0.0")
	run("commit", "--allow-empty", "-m", "feat(ota): show [notes] <script> &copy;")
	run("commit", "--allow-empty", "-m", "fix: preserve `commit` links")
	run("commit", "--allow-empty", "-m", "perf(proxy): reduce allocations")
	head := run("rev-parse", "HEAD")

	generateNotes := func(channel, version, base string) string {
		t.Helper()
		notes, err := generate(dir, "lieyanc/FireGateway", channel, version, "HEAD", base, "2026-11-15T01:02:03Z")
		if err != nil {
			t.Fatal(err)
		}
		return notes
	}

	notes := generateNotes("dev", "dev-0001-20261115-"+head[:7], "refs/tags/dev")
	for _, want := range []string{
		"## Development build",
		"### ✨ Features",
		"### 🐛 Fixes",
		"### ⚡ Improvements",
		"**ota:** show \\[notes\\] \\<script\\> &amp;copy;",
		"preserve \\`commit\\` links",
		"**proxy:** reduce allocations",
		"/commit/" + head,
		"/compare/" + previous + "..." + head,
		"Built 2026-11-15 01:02 UTC",
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("dev notes missing %q:\n%s", want, notes)
		}
	}
	if strings.Contains(notes, "previous release") {
		t.Fatal("included a commit from the previous release")
	}

	stable := generateNotes("stable", "v1.1.0", "v1.0.0")
	for _, want := range []string{
		"## Release v1.1.0",
		"Changes since the previous release.",
		"### ✨ Features",
		"/compare/" + previous + "..." + head,
	} {
		if !strings.Contains(stable, want) {
			t.Errorf("stable notes missing %q:\n%s", want, stable)
		}
	}

	if first := generateNotes("dev", "dev-test", "refs/tags/missing"); !strings.Contains(first, "Recent commits") || !strings.Contains(first, "previous release") {
		t.Fatalf("first release must fall back to recent history: %s", first)
	}
	if rebuild := generateNotes("dev", "dev-test", "HEAD"); !strings.Contains(rebuild, "Rebuild") || strings.Contains(rebuild, "### ✨ Features") {
		t.Fatalf("a rebuild must show only its current commit: %s", rebuild)
	}

	// Rewritten dev history must not produce an invalid comparison range.
	run("checkout", "--orphan", "rewritten")
	run("commit", "--allow-empty", "-m", "feat!: new history")
	if rewritten := generateNotes("dev", "dev-test", "refs/tags/dev"); !strings.Contains(rewritten, "Recent commits") || strings.Contains(rewritten, "/compare/") {
		t.Fatalf("non-ancestor baseline must fall back to history: %s", rewritten)
	}
	for range maxCommits {
		run("commit", "--allow-empty", "-m", "fix: "+strings.Repeat("&", 300))
	}
	bounded := generateNotes("dev", "dev-test", "refs/tags/dev")
	if !strings.Contains(bounded, "Showing the latest 30 commits") || strings.Contains(bounded, "new history") {
		t.Fatal("long history was not capped")
	}
	payload, err := json.Marshal(map[string]string{"release_notes": bounded})
	if err != nil || len(payload) > 60<<10 {
		t.Fatalf("notes leave insufficient room for metadata in the 64 KiB manifest: %d bytes, %v", len(payload), err)
	}
}
