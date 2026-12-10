package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type CommitInfo struct {
	SHA           string `json:"sha"`
	AuthorName    string `json:"authorName"`
	AuthorEmail   string `json:"authorEmail"`
	CommitterName string `json:"committerName"`
	Date          string `json:"date"`
	Subject       string `json:"subject"`
	URL           string `json:"url,omitempty"`
}

type Repo struct {
	mu       sync.RWMutex
	dir      string
	settings *SettingsStore

	stMu     sync.RWMutex
	lastSync time.Time
	lastErr  string
	head     *CommitInfo
}

func NewRepo(dir string, settings *SettingsStore) *Repo {
	return &Repo{dir: dir, settings: settings}
}

// gitCmd runs git. Credentials are passed via GIT_CONFIG_* env vars, so the
// token never shows up in the process list or in .git/config.
func (r *Repo) gitCmd(ctx context.Context, s Settings, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.quotepath=off"}, args...)...)
	cmd.Dir = dir
	envs := append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=true", "LC_ALL=C")
	if s.Token != "" {
		user := s.Username
		if user == "" {
			user = "promgui"
		}
		auth := base64.StdEncoding.EncodeToString([]byte(user + ":" + s.Token))
		envs = append(envs, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader",
			"GIT_CONFIG_VALUE_0=Authorization: Basic "+auth)
	}
	cmd.Env = envs
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		return out.String(), fmt.Errorf("git %s: %s", args[0], redact(msg, s.Token))
	}
	return out.String(), nil
}

func redact(s, token string) string {
	if token != "" {
		s = strings.ReplaceAll(s, token, "***")
	}
	return s
}

// Sync makes the working copy identical to origin/<branch> (clones if needed).
func (r *Repo) Sync(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	err := r.syncLocked(ctx)
	r.stMu.Lock()
	r.lastSync = time.Now()
	if err != nil {
		r.lastErr = err.Error()
	} else {
		r.lastErr = ""
	}
	r.stMu.Unlock()
	return err
}

func (r *Repo) syncLocked(ctx context.Context) error {
	s := r.settings.Get()
	if !s.Configured() {
		return errors.New("Git-Repository ist noch nicht konfiguriert")
	}
	needClone := true
	if _, err := os.Stat(filepath.Join(r.dir, ".git")); err == nil {
		if u, err := r.gitCmd(ctx, s, r.dir, "remote", "get-url", "origin"); err == nil && strings.TrimSpace(u) == s.RepoURL {
			needClone = false
		}
	}
	if needClone {
		_ = os.RemoveAll(r.dir)
		if err := os.MkdirAll(filepath.Dir(r.dir), 0o755); err != nil {
			return err
		}
		if _, err := r.gitCmd(ctx, s, filepath.Dir(r.dir), "clone", "--no-checkout", s.RepoURL, r.dir); err != nil {
			return err
		}
	}
	ref := "refs/remotes/origin/" + s.Branch
	if _, err := r.gitCmd(ctx, s, r.dir, "fetch", "--prune", "origin", "+refs/heads/"+s.Branch+":"+ref); err != nil {
		return err
	}
	if _, err := r.gitCmd(ctx, s, r.dir, "checkout", "-f", "-B", s.Branch, ref); err != nil {
		return err
	}
	if _, err := r.gitCmd(ctx, s, r.dir, "reset", "--hard", ref); err != nil {
		return err
	}
	if _, err := r.gitCmd(ctx, s, r.dir, "clean", "-fdx"); err != nil {
		return err
	}
	info, err := r.logLocked(ctx, s, 1, "")
	if err == nil && len(info) > 0 {
		r.stMu.Lock()
		r.head = &info[0]
		r.stMu.Unlock()
	}
	return nil
}

type RepoStatus struct {
	Ready     bool
	LastError string
	LastSync  time.Time
	Head      *CommitInfo
}

func (r *Repo) Status() RepoStatus {
	r.stMu.RLock()
	defer r.stMu.RUnlock()
	_, err := os.Stat(filepath.Join(r.dir, ".git"))
	return RepoStatus{Ready: err == nil && r.head != nil, LastError: r.lastErr, LastSync: r.lastSync, Head: r.head}
}

// TestConnection checks whether the remote and branch are reachable with the given settings.
func (r *Repo) TestConnection(ctx context.Context, s Settings) (string, error) {
	out, err := r.gitCmd(ctx, s, os.TempDir(), "ls-remote", "--heads", s.RepoURL, s.Branch)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(out) == "" {
		return "", fmt.Errorf("Repository erreichbar, aber Branch %q existiert nicht", s.Branch)
	}
	return strings.Fields(out)[0], nil
}

func safeRepoPath(p string) (string, error) {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	c := path.Clean("/" + p)[1:]
	if c == "" || c != strings.TrimPrefix(p, "./") || strings.HasPrefix(c, ".git/") || c == ".git" {
		return "", fmt.Errorf("ungültiger Pfad: %q", p)
	}
	switch strings.ToLower(path.Ext(c)) {
	case ".yml", ".yaml", ".json":
	default:
		return "", fmt.Errorf("nur .yml/.yaml/.json Dateien sind erlaubt: %q", p)
	}
	return c, nil
}

func (r *Repo) ReadFile(p string) ([]byte, bool, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	b, err := os.ReadFile(filepath.Join(r.dir, filepath.FromSlash(p)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return b, err == nil, err
}

// ListFiles returns all repo-relative file paths (excluding .git).
func (r *Repo) ListFiles() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var files []string
	_ = filepath.WalkDir(r.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(r.dir, p)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	return files
}

// Snapshot copies the working tree (without .git) to dst.
func (r *Repo) Snapshot(dst string) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return filepath.WalkDir(r.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(r.dir, p)
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		src, err := os.Open(p)
		if err != nil {
			return err
		}
		defer src.Close()
		out, err := os.Create(filepath.Join(dst, rel))
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, src)
		return err
	})
}

func hashContent(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func (r *Repo) Log(ctx context.Context, n int, file string) ([]CommitInfo, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.logLocked(ctx, r.settings.Get(), n, file)
}

func (r *Repo) logLocked(ctx context.Context, s Settings, n int, file string) ([]CommitInfo, error) {
	args := []string{"log", fmt.Sprintf("-n%d", n), "--format=%H%x1f%an%x1f%ae%x1f%cn%x1f%aI%x1f%s%x1e"}
	if file != "" {
		args = append(args, "--", file)
	}
	out, err := r.gitCmd(ctx, s, r.dir, args...)
	if err != nil {
		return nil, err
	}
	base, owner, repo, _ := giteaInfo(s)
	var res []CommitInfo
	for _, rec := range strings.Split(out, "\x1e") {
		f := strings.Split(strings.TrimSpace(rec), "\x1f")
		if len(f) < 6 {
			continue
		}
		ci := CommitInfo{SHA: f[0], AuthorName: f[1], AuthorEmail: f[2], CommitterName: f[3], Date: f[4], Subject: f[5]}
		if base != "" {
			ci.URL = fmt.Sprintf("%s/%s/%s/commit/%s", base, owner, repo, ci.SHA)
		}
		res = append(res, ci)
	}
	return res, nil
}

type CommitRequest struct {
	AuthorName  string
	AuthorEmail string
	Message     string
	Prefix      string            // put in front of the subject, e.g. "[Config UI]"
	Via         string            // value of the Changed-Via trailer
	Files       map[string][]byte // repo path -> new content
	BaseHashes  map[string]string // repo path -> sha256 of content the draft was based on ("" = new file)
}

type CommitResult struct {
	SHA    string `json:"sha"`
	URL    string `json:"url,omitempty"`
	Branch string `json:"branch"`
	PRURL  string `json:"prUrl,omitempty"`
}

type ConflictError struct{ Files []string }

func (e *ConflictError) Error() string {
	return "Folgende Dateien wurden zwischenzeitlich im Repository geändert: " + strings.Join(e.Files, ", ") +
		". Bitte Änderungen an diesen Dateien verwerfen und neu bearbeiten."
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func (r *Repo) Commit(ctx context.Context, req CommitRequest) (*CommitResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.settings.Get()
	if err := r.syncLocked(ctx); err != nil {
		return nil, err
	}
	// conflict detection: the file in the repo must still be what the draft was based on
	var conflicts []string
	for p, base := range req.BaseHashes {
		cur, err := os.ReadFile(filepath.Join(r.dir, filepath.FromSlash(p)))
		curHash := ""
		if err == nil {
			curHash = hashContent(cur)
		}
		if curHash != base {
			conflicts = append(conflicts, p)
		}
	}
	if len(conflicts) > 0 {
		return nil, &ConflictError{Files: conflicts}
	}
	var paths []string
	for p, content := range req.Files {
		full := filepath.Join(r.dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(full, content, 0o644); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	reset := func() { _ = r.syncLocked(context.Background()) }
	if _, err := r.gitCmd(ctx, s, r.dir, append([]string{"add", "--"}, paths...)...); err != nil {
		reset()
		return nil, err
	}
	if _, err := r.gitCmd(ctx, s, r.dir, "diff", "--cached", "--quiet"); err == nil {
		reset()
		return nil, errors.New("keine Änderungen gegenüber dem Repository")
	}
	email := req.AuthorEmail
	if email == "" {
		email = slugRe.ReplaceAllString(strings.ToLower(req.AuthorName), ".") + "@users.noreply.localhost"
	}
	msg := buildCommitMessage(req.Message, req.Prefix, req.AuthorName, req.AuthorEmail, req.Via)
	if _, err := r.gitCmd(ctx, s, r.dir,
		"-c", "user.name="+s.BotName, "-c", "user.email="+s.BotEmail,
		"commit", "--author", fmt.Sprintf("%s <%s>", req.AuthorName, email), "-m", msg); err != nil {
		reset()
		return nil, err
	}
	shaOut, err := r.gitCmd(ctx, s, r.dir, "rev-parse", "HEAD")
	if err != nil {
		reset()
		return nil, err
	}
	res := &CommitResult{SHA: strings.TrimSpace(shaOut), Branch: s.Branch}
	base, owner, repo, ginfoErr := giteaInfo(s)

	if s.CommitMode == "pr" {
		if ginfoErr != nil {
			reset()
			return nil, ginfoErr
		}
		user := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(req.AuthorName), "-"), "-")
		res.Branch = fmt.Sprintf("promgui/%s-%s", user, time.Now().Format("20060102-150405"))
		if _, err := r.gitCmd(ctx, s, r.dir, "push", "origin", "HEAD:refs/heads/"+res.Branch); err != nil {
			reset()
			return nil, err
		}
		reset()
		title := strings.SplitN(msg, "\n", 2)[0]
		body := fmt.Sprintf("%s\n\n---\nErstellt von **%s** über die Prometheus Config UI.", strings.TrimSpace(req.Message), req.AuthorName)
		prURL, err := createGiteaPR(ctx, s, base, owner, repo, res.Branch, s.Branch, title, body)
		if err != nil {
			return res, fmt.Errorf("Branch %s wurde gepusht, aber der Pull Request konnte nicht erstellt werden: %w", res.Branch, err)
		}
		res.PRURL = prURL
	} else {
		if _, err := r.gitCmd(ctx, s, r.dir, "push", "origin", "HEAD:refs/heads/"+s.Branch); err != nil {
			reset()
			return nil, fmt.Errorf("Push fehlgeschlagen (evtl. hat jemand zeitgleich committet, bitte erneut versuchen): %w", err)
		}
		reset()
	}
	if base != "" {
		res.URL = fmt.Sprintf("%s/%s/%s/commit/%s", base, owner, repo, res.SHA)
	}
	return res, nil
}

// giteaInfo derives the Gitea base URL, owner and repo name from the clone URL.
func giteaInfo(s Settings) (base, owner, repo string, err error) {
	u, err := url.Parse(s.RepoURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", "", "", errors.New("Pull-Requests benötigen eine HTTP(S)-Repository-URL")
	}
	parts := strings.Split(strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git"), "/")
	if len(parts) < 2 {
		return "", "", "", errors.New("Repository-URL muss die Form https://host/owner/repo.git haben")
	}
	owner, repo = parts[len(parts)-2], parts[len(parts)-1]
	if s.GiteaURL != "" {
		base = strings.TrimSuffix(s.GiteaURL, "/")
	} else {
		base = u.Scheme + "://" + u.Host
		if len(parts) > 2 {
			base += "/" + strings.Join(parts[:len(parts)-2], "/")
		}
	}
	return base, owner, repo, nil
}

func createGiteaPR(ctx context.Context, s Settings, base, owner, repo, head, target, title, body string) (string, error) {
	payload, _ := json.Marshal(map[string]string{"head": head, "base": target, "title": title, "body": body})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("%s/api/v1/repos/%s/%s/pulls", base, url.PathEscape(owner), url.PathEscape(repo)), bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "token "+s.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("Gitea API %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var pr struct {
		HTMLURL string `json:"html_url"`
	}
	_ = json.Unmarshal(b, &pr)
	return pr.HTMLURL, nil
}

// buildCommitMessage adds the prefix to the subject and appends a signature
// that names who made the change and that it was made with the UI. Both are
// added here, so they cannot be removed in the commit form.
func buildCommitMessage(message, prefix, name, email, via string) string {
	message = strings.TrimSpace(message)
	if prefix = strings.TrimSpace(prefix); prefix != "" && !strings.HasPrefix(message, prefix) {
		message = prefix + " " + message
	}
	return message + "\n\n" + commitSignature(name, email, via)
}

func commitSignature(name, email, via string) string {
	who := strings.TrimSpace(name)
	if email != "" {
		who += " <" + email + ">"
	}
	return "Changed-By: " + who + "\nChanged-Via: " + via
}
