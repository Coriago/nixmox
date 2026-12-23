// Package gitrepo keeps a local copy of each tracked repository. Transport uses
// the git command, so host credentials and SSH configuration apply; content is
// read with go-git. Nothing here ever changes an existing checkout.
package gitrepo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	git "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/object"

	"nixmox/internal/records"
	"nixmox/internal/sysexec"
)

type Store struct {
	Dir  string
	Exec sysexec.Runner
	mu   sync.Mutex
	lock map[string]*sync.Mutex
}

func New(dir string, exec sysexec.Runner) *Store {
	return &Store{Dir: dir, Exec: exec, lock: map[string]*sync.Mutex{}}
}

var (
	shaPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	refPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]*$`)
	scpPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*@[A-Za-z0-9.-]+:[^\s-][^\s]*$`)
)

func ValidSHA(s string) bool { return shaPattern.MatchString(s) }

// ValidateRepo checks everything that later reaches a git command line.
func ValidateRepo(r records.Repo) error {
	if !scpPattern.MatchString(r.URL) {
		u, err := url.Parse(r.URL)
		if err != nil || u.Host == "" && u.Scheme != "file" || !strings.Contains(" https http ssh git file ", " "+u.Scheme+" ") {
			return fmt.Errorf("repository url %q must be https, http, ssh, git or file", r.URL)
		}
		if _, hasPassword := u.User.Password(); hasPassword {
			return errors.New("repository url must not contain a password")
		}
	}
	if !refPattern.MatchString(r.Ref) || strings.Contains(r.Ref, "..") {
		return fmt.Errorf("invalid ref %q", r.Ref)
	}
	if !filepath.IsLocal(r.RootDir) {
		return fmt.Errorf("rootDir %q must stay inside the repository", r.RootDir)
	}
	return nil
}

func (s *Store) path(id string) string { return filepath.Join(s.Dir, id) }

func (s *Store) guard(id string) func() {
	s.mu.Lock()
	l := s.lock[id]
	if l == nil {
		l = &sync.Mutex{}
		s.lock[id] = l
	}
	s.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (s *Store) git(ctx context.Context, id string, stdin io.Reader, env []string, args ...string) (string, error) {
	var out bytes.Buffer
	err := s.Exec.Run(ctx, sysexec.Cmd{Name: "git", Args: append([]string{"-C", s.path(id)}, args...), Stdin: stdin, Stdout: &out,
		Env: append([]string{"GIT_TERMINAL_PROMPT=0", "GIT_SSH_COMMAND=ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new"}, env...)})
	return strings.TrimSpace(out.String()), err
}

func (s *Store) init(ctx context.Context, r records.Repo) error {
	if _, err := os.Stat(filepath.Join(s.path(r.ID), ".git")); err == nil {
		_, err := s.git(ctx, r.ID, nil, nil, "remote", "set-url", "origin", r.URL)
		return err
	}
	if err := os.MkdirAll(s.path(r.ID), 0o755); err != nil {
		return err
	}
	if _, err := s.git(ctx, r.ID, nil, nil, "init", "-q"); err != nil {
		return err
	}
	_, err := s.git(ctx, r.ID, nil, nil, "remote", "add", "origin", r.URL)
	return err
}

// Fetch updates the local copy and returns the commit the tracked ref names.
func (s *Store) Fetch(ctx context.Context, r records.Repo) (string, error) {
	if err := ValidateRepo(r); err != nil {
		return "", err
	}
	defer s.guard(r.ID)()
	if err := s.init(ctx, r); err != nil {
		return "", err
	}
	if _, err := s.git(ctx, r.ID, nil, nil, "fetch", "-q", "--prune", "--tags", "--force", "origin", "+refs/heads/*:refs/remotes/origin/*"); err != nil {
		return "", err
	}
	repo, err := git.PlainOpen(s.path(r.ID))
	if err != nil {
		return "", err
	}
	defer repo.Close()
	for _, rev := range []string{"refs/remotes/origin/" + r.Ref, "refs/tags/" + r.Ref, r.Ref} {
		if h, err := repo.ResolveRevision(plumbing.Revision(rev)); err == nil {
			return h.String(), nil
		}
	}
	return "", fmt.Errorf("ref %q not found in %s", r.Ref, r.URL)
}

// Ensure makes one exact commit available locally, or fails. It never
// substitutes a newer commit.
func (s *Store) Ensure(ctx context.Context, r records.Repo, sha string) error {
	if !ValidSHA(sha) {
		return fmt.Errorf("pin %q is not a full commit id", sha)
	}
	defer s.guard(r.ID)()
	if s.has(r.ID, sha) {
		return nil
	}
	if err := ValidateRepo(r); err != nil {
		return err
	}
	if err := s.init(ctx, r); err != nil {
		return err
	}
	_, err := s.git(ctx, r.ID, nil, nil, "fetch", "-q", "--tags", "--force", "origin", "+refs/heads/*:refs/remotes/origin/*")
	if err == nil && s.has(r.ID, sha) {
		return nil
	}
	if _, serr := s.git(ctx, r.ID, nil, nil, "fetch", "-q", "origin", sha); serr != nil {
		return fmt.Errorf("commit %s is not available: %w", sha, errors.Join(err, serr))
	}
	_, err = s.git(ctx, r.ID, nil, nil, "update-ref", "refs/nixmox/pins/"+sha, sha)
	return err
}

func (s *Store) has(id, sha string) bool {
	repo, err := git.PlainOpen(s.path(id))
	if err != nil {
		return false
	}
	defer repo.Close()
	_, err = repo.CommitObject(plumbing.NewHash(sha))
	return err == nil
}

func (s *Store) tree(id, sha string) (*git.Repository, *object.Tree, error) {
	repo, err := git.PlainOpen(s.path(id))
	if err != nil {
		return nil, nil, err
	}
	c, err := repo.CommitObject(plumbing.NewHash(sha))
	if err != nil {
		repo.Close()
		return nil, nil, fmt.Errorf("commit %s: %w", sha, err)
	}
	t, err := c.Tree()
	if err != nil {
		repo.Close()
		return nil, nil, err
	}
	return repo, t, nil
}

// ErrNoFile means the path does not exist in the commit.
var ErrNoFile = errors.New("file not found in repository")

// ReadFile returns a regular file from a commit. Symlinks are not followed.
func (s *Store) ReadFile(id, sha, name string) (string, error) {
	name = path.Clean(name)
	if !filepath.IsLocal(name) {
		return "", fmt.Errorf("path %q leaves the repository", name)
	}
	repo, tree, err := s.tree(id, sha)
	if err != nil {
		return "", err
	}
	defer repo.Close()
	f, err := tree.File(name)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, ErrNoFile)
	}
	if f.Mode != filemode.Regular && f.Mode != filemode.Executable {
		return "", fmt.Errorf("%s is not a regular file", name)
	}
	return f.Contents()
}

// List returns the names of the files directly in a directory.
func (s *Store) List(id, sha, dir string) ([]string, error) {
	repo, tree, err := s.tree(id, sha)
	if err != nil {
		return nil, err
	}
	defer repo.Close()
	if dir = path.Clean(dir); dir != "." {
		if tree, err = tree.Tree(dir); err != nil {
			return nil, nil
		}
	}
	var out []string
	for _, e := range tree.Entries {
		if e.Mode.IsFile() {
			out = append(out, e.Name)
		}
	}
	return out, nil
}

// FlakeURL references a commit in the local copy for Nix.
func (s *Store) FlakeURL(id, sha, dir string) string {
	u := "git+file://" + s.path(id) + "?rev=" + sha
	if dir = path.Clean(dir); dir != "." && dir != "" {
		u += "&dir=" + url.QueryEscape(dir)
	}
	return u
}

// Commit writes files on top of base and returns the new commit. The same
// inputs give the same commit id on every host. The commit is only local.
func (s *Store) Commit(ctx context.Context, id, base string, files map[string]string, message string, when time.Time) (string, error) {
	defer s.guard(id)()
	index, err := os.CreateTemp("", "nixmox-index-*")
	if err != nil {
		return "", err
	}
	index.Close()
	os.Remove(index.Name())
	defer os.Remove(index.Name())
	date := fmt.Sprintf("%d +0000", when.Unix())
	env := []string{"GIT_INDEX_FILE=" + index.Name(),
		"GIT_AUTHOR_NAME=nixmox", "GIT_AUTHOR_EMAIL=nixmox@localhost", "GIT_AUTHOR_DATE=" + date,
		"GIT_COMMITTER_NAME=nixmox", "GIT_COMMITTER_EMAIL=nixmox@localhost", "GIT_COMMITTER_DATE=" + date}
	if _, err := s.git(ctx, id, nil, env, "read-tree", base); err != nil {
		return "", err
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		blob, err := s.git(ctx, id, strings.NewReader(files[n]), env, "hash-object", "-w", "--stdin")
		if err != nil {
			return "", err
		}
		if _, err := s.git(ctx, id, nil, env, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+n); err != nil {
			return "", err
		}
	}
	tree, err := s.git(ctx, id, nil, env, "write-tree")
	if err != nil {
		return "", err
	}
	sha, err := s.git(ctx, id, strings.NewReader(message), env, "commit-tree", tree, "-p", base)
	if err != nil {
		return "", err
	}
	_, err = s.git(ctx, id, nil, nil, "update-ref", "refs/nixmox/rendered/"+sha, sha)
	return sha, err
}

// Worktree checks a commit out into a private directory.
func (s *Store) Worktree(ctx context.Context, id, sha string) (dir string, cleanup func(), err error) {
	parent, err := os.MkdirTemp("", "nixmox-worktree-*")
	if err != nil {
		return "", nil, err
	}
	dir = filepath.Join(parent, "work")
	unlock := s.guard(id)
	_, err = s.git(ctx, id, nil, nil, "worktree", "add", "-q", "--detach", dir, sha)
	unlock()
	cleanup = func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		os.RemoveAll(parent)
		defer s.guard(id)()
		_, _ = s.git(cctx, id, nil, nil, "worktree", "prune")
	}
	if err != nil {
		cleanup()
		return "", nil, err
	}
	return dir, cleanup, nil
}

// Push publishes a commit to a remote branch. It never forces, so a branch that
// moved on refuses the commit.
func (s *Store) Push(ctx context.Context, r records.Repo, sha, branch string) error {
	if !ValidSHA(sha) || !refPattern.MatchString(branch) {
		return errors.New("invalid commit or branch")
	}
	defer s.guard(r.ID)()
	_, err := s.git(ctx, r.ID, nil, nil, "push", "-q", "origin", sha+":refs/heads/"+branch)
	return err
}

// CommitAll commits every change in a worktree and returns the new commit.
func (s *Store) CommitAll(ctx context.Context, id, dir, message string) (string, error) {
	run := func(args ...string) (string, error) {
		return sysexec.Text(ctx, s.Exec, "git", append([]string{"-C", dir, "-c", "user.name=nixmox", "-c", "user.email=nixmox@localhost"}, args...)...)
	}
	if _, err := run("add", "-A"); err != nil {
		return "", err
	}
	if _, err := run("commit", "-q", "--amend", "-m", message); err != nil {
		return "", err
	}
	return run("rev-parse", "HEAD")
}
