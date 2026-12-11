package remote

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPhoneCommitUsesTheReviewedWorktree(t *testing.T) {
	b, wm, dir := newEngineBackendForTest(t)
	gitRun(t, dir, "init", "-b", "main")
	gitRun(t, dir, "config", "user.name", "Hivetty Test")
	gitRun(t, dir, "config", "user.email", "test@example.com")
	gitRun(t, dir, "commit", "--allow-empty", "-m", "baseline")
	gitRun(t, dir, "switch", "-c", "feature")
	wid := newCatWorkspace(t, wm, dir)
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("phone edit\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("note.txt")
	diff, err := b.Diff(wid)
	if err != nil || diff.Git == nil || diff.Git.Branch != "feature" || !diff.Git.CanCommit || len(diff.Files) != 1 {
		t.Fatalf("reviewed diff = %+v, %v", diff, err)
	}
	ctx := context.Background()
	gitRun(t, dir, "switch", "main")
	if _, err := b.Commit(ctx, wid, diff.Git.Target, "wrong branch"); !errors.Is(err, ErrGitTargetMoved) {
		t.Fatalf("commit after branch switch: %v", err)
	}
	gitRun(t, dir, "switch", "feature")
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("phone edit v2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Commit(ctx, wid, diff.Git.Target, "changed content"); !errors.Is(err, ErrGitTargetMoved) {
		t.Fatalf("commit after an existing changed file was edited again: %v", err)
	}
	diff, err = b.Diff(wid)
	if err != nil || diff.Git == nil {
		t.Fatalf("diff after file content changed: %+v, %v", diff, err)
	}
	write("later.txt")
	if _, err := b.Commit(ctx, wid, diff.Git.Target, "changed worktree"); !errors.Is(err, ErrGitTargetMoved) {
		t.Fatalf("commit after another file appeared: %v", err)
	}
	diff, err = b.Diff(wid)
	if err != nil || diff.Git == nil || !diff.Git.CanCommit {
		t.Fatalf("updated diff: %+v, %v", diff, err)
	}
	result, err := b.Commit(ctx, wid, diff.Git.Target, "phone commit")
	if err != nil || result.Hash == "" {
		t.Fatalf("commit = %+v, %v", result, err)
	}
	files, err := gitRead(ctx, dir, "diff-tree", "--no-commit-id", "--name-only", "-r", "HEAD")
	if err != nil || files != "later.txt\nnote.txt" {
		t.Fatalf("committed files = %q, %v", files, err)
	}
	if _, err := b.Commit(ctx, wid, diff.Git.Target, "duplicate"); !errors.Is(err, ErrGitTargetMoved) {
		t.Fatalf("retry after completed commit: %v", err)
	}
}

func TestPhonePullRequestPushesTheExplicitBranchAndUsesDraft(t *testing.T) {
	b, wm, dir := newEngineBackendForTest(t)
	gitRun(t, dir, "init", "-b", "main")
	gitRun(t, dir, "-c", "user.email=test@example.com", "-c", "user.name=Hivetty Test", "commit", "--allow-empty", "-m", "baseline")
	gitRun(t, dir, "switch", "-c", "task/phone")
	gitRun(t, dir, "-c", "user.email=test@example.com", "-c", "user.name=Hivetty Test", "commit", "--allow-empty", "-m", "phone change")
	gitRun(t, dir, "tag", "task/phone")
	bare := t.TempDir()
	gitRun(t, bare, "init", "--bare")
	gitRun(t, dir, "remote", "add", "origin", "https://github.com/example/project.git")
	wid := newCatWorkspace(t, wm, dir)
	bin := t.TempDir()
	log := filepath.Join(bin, "gh.log")
	t.Setenv("HIVETTY_TEST_GH_LOG", log)
	// Git sees the GitHub origin during inspection. Rewrite it only for the
	// push command so the integration test touches a real isolated bare repo.
	t.Setenv("HIVETTY_TEST_GIT_PUSH_DESTINATION", bare)
	actualGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HIVETTY_TEST_GIT_BINARY", actualGit)
	scripts := map[string]string{
		"git": `#!/bin/sh
if [ "$3" = push ]; then
  [ "$4" = -- ] && [ "$5" = https://github.com/example/project.git ] || exit 2
  exec "$HIVETTY_TEST_GIT_BINARY" -C "$2" push -- "$HIVETTY_TEST_GIT_PUSH_DESTINATION" "$6"
fi
exec "$HIVETTY_TEST_GIT_BINARY" "$@"
`,
		"gh": `#!/bin/sh
if [ "$2" = list ]; then
  [ "${HIVETTY_TEST_GH_LOOKUP_RESULT:-0}" = 0 ] || exit 1
  [ "$3" = --repo ] && [ "$4" = github.com/example/project ] && [ "$5" = --head=task/phone ] || exit 2
  if [ -f "$HIVETTY_TEST_GH_LOG" ] && [ "$6" = --base=main ]; then
    printf '%s\n' '[{"url":"https://github.com/example/project/pull/12","isCrossRepository":true},{"url":"https://github.com/example/project/pull/23","isCrossRepository":false}]'
  else
    printf '%s\n' '[]'
  fi
elif [ "$2" = create ]; then
  printf '%s\n' "$@" > "$HIVETTY_TEST_GH_LOG"
  printf '%s\n' 'https://github.com/example/project/pull/23'
else
  exit 1
fi
`,
	}
	for name, script := range scripts {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	diff, err := b.Diff(wid)
	if err != nil || diff.Git == nil || !diff.Git.CanPR || diff.Git.GitHub != "example/project" || diff.Git.Base != "main" {
		t.Fatalf("PR target = %+v, %v", diff.Git, err)
	}
	ctx := context.Background()
	t.Setenv("HIVETTY_TEST_GH_LOOKUP_RESULT", "1")
	if _, err := b.PullRequest(ctx, wid, diff.Git.Target, "Phone change", "Body", ""); err == nil {
		t.Fatal("PR with invalid GitHub credentials succeeded")
	}
	if _, err := gitRead(ctx, bare, "rev-parse", "--verify", "refs/heads/task/phone"); err == nil {
		t.Fatal("branch pushed despite invalid GitHub credentials")
	}
	t.Setenv("HIVETTY_TEST_GH_LOOKUP_RESULT", "0")
	result, err := b.PullRequest(ctx, wid, diff.Git.Target, "Phone change", "Body", "")
	if err != nil || result.Existing || !strings.HasSuffix(result.URL, "/23") {
		t.Fatalf("create PR = %+v, %v", result, err)
	}
	args, err := os.ReadFile(log)
	if err != nil || !strings.Contains(string(args), "--base\nmain\n--draft\n--head\ntask/phone\n--repo\ngithub.com/example/project\n") {
		t.Fatalf("gh arguments = %q, %v", args, err)
	}
	if _, err := gitRead(ctx, bare, "rev-parse", "--verify", "refs/heads/task/phone"); err != nil {
		t.Fatalf("expected remote feature branch: %v", err)
	}
	result, err = b.PullRequest(ctx, wid, diff.Git.Target, "Do not duplicate", "", "main")
	if err != nil || !result.Existing || !strings.HasSuffix(result.URL, "/23") {
		t.Fatalf("existing PR = %+v, %v", result, err)
	}
}
