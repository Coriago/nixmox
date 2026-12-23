package gitrepo

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nixmox/internal/records"
	"nixmox/internal/sysexec"
)

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@localhost"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, name, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRepository(t *testing.T) {
	ctx := t.Context()
	remote := t.TempDir()
	run(t, remote, "init", "-q", "-b", "main")
	write(t, filepath.Join(remote, "hosts/a.nix"), "a")
	if err := os.Symlink("/etc/passwd", filepath.Join(remote, "link")); err != nil {
		t.Fatal(err)
	}
	run(t, remote, "add", "-A")
	run(t, remote, "commit", "-qm", "one")
	first := run(t, remote, "rev-parse", "HEAD")

	repo := records.Repo{ID: "r", URL: "file://" + remote, Ref: "main", RootDir: "."}
	s := New(t.TempDir(), sysexec.Host{})
	if sha, err := s.Fetch(ctx, repo); err != nil || sha != first {
		t.Fatalf("fetch = %q, %v; want %s", sha, err, first)
	}
	if text, err := s.ReadFile("r", first, "hosts/a.nix"); err != nil || text != "a" {
		t.Fatalf("read = %q, %v", text, err)
	}
	for _, name := range []string{"../r/config", "/etc/passwd", "link"} {
		if text, err := s.ReadFile("r", first, name); err == nil {
			t.Errorf("reading %s gave %q", name, text)
		}
	}
	if _, err := s.ReadFile("r", first, "none"); !errors.Is(err, ErrNoFile) {
		t.Errorf("missing file: %v", err)
	}

	// Rendering is reproducible, so every host gets the same commit.
	files := map[string]string{"hosts/b.nix": "b", "hosts/a.nix": "changed"}
	when := time.Unix(1700000000, 0)
	one, err := s.Commit(ctx, "r", first, files, "render", when)
	if err != nil {
		t.Fatal(err)
	}
	other := New(t.TempDir(), sysexec.Host{})
	if err := other.Ensure(ctx, repo, first); err != nil {
		t.Fatal(err)
	}
	if two, err := other.Commit(ctx, "r", first, files, "render", when); err != nil || one != two {
		t.Fatalf("commits differ: %s %s %v", one, two, err)
	}
	if names, err := s.List("r", one, "hosts"); err != nil || strings.Join(names, " ") != "a.nix b.nix" {
		t.Fatalf("list = %v, %v", names, err)
	}

	// Another commit moves the branch; the pin stays usable, a push is refused.
	write(t, filepath.Join(remote, "new"), "x")
	run(t, remote, "add", "-A")
	run(t, remote, "commit", "-qm", "two")
	second := run(t, remote, "rev-parse", "HEAD")
	run(t, remote, "checkout", "-q", "--detach")
	if err := s.Push(ctx, repo, one, "main"); err == nil {
		t.Error("a push overwrote newer commits")
	}
	if err := s.Push(ctx, repo, one, "nixmox/render"); err != nil {
		t.Fatal(err)
	}
	if got := run(t, remote, "rev-parse", "nixmox/render"); got != one {
		t.Errorf("pushed %s, want %s", got, one)
	}
	if sha, err := s.Fetch(ctx, repo); err != nil || sha != second {
		t.Fatalf("second fetch = %q, %v", sha, err)
	}
	if err := s.Ensure(ctx, repo, first); err != nil {
		t.Error(err)
	}
	if err := s.Ensure(ctx, repo, strings.Repeat("0", 40)); err == nil {
		t.Error("an unknown commit was replaced by another one")
	}

	dir, cleanup, err := s.Worktree(ctx, "r", one)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "hosts/c.nix"), "c")
	sha, err := s.CommitAll(ctx, "r", dir, "more")
	if err != nil {
		t.Fatal(err)
	}
	cleanup()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("the worktree was left behind")
	}
	if text, err := s.ReadFile("r", sha, "hosts/c.nix"); err != nil || text != "c" {
		t.Errorf("committed file = %q, %v", text, err)
	}
}

func TestValidateRepo(t *testing.T) {
	good := []records.Repo{
		{URL: "https://example.org/a.git", Ref: "main", RootDir: "."},
		{URL: "git@example.org:a/b.git", Ref: "release/1.0", RootDir: "nix"},
		{URL: "file:///srv/repo", Ref: "v1", RootDir: "."},
	}
	for _, r := range good {
		if err := ValidateRepo(r); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	bad := []records.Repo{
		{URL: "ext::sh -c id", Ref: "main", RootDir: "."},
		{URL: "--upload-pack=id", Ref: "main", RootDir: "."},
		{URL: "-x@host:repo", Ref: "main", RootDir: "."},
		{URL: "https://u:secret@example.org/a", Ref: "main", RootDir: "."},
		{URL: "https://example.org/a", Ref: "--force", RootDir: "."},
		{URL: "https://example.org/a", Ref: "a..b", RootDir: "."},
		{URL: "https://example.org/a", Ref: "main", RootDir: "../x"},
	}
	for _, r := range bad {
		if ValidateRepo(r) == nil {
			t.Errorf("accepted %+v", r)
		}
	}
}
