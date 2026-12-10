package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pmezard/go-difflib/difflib"
	"gopkg.in/yaml.v3"
)

type Server struct {
	cfg      AppConfig
	auth     *Auth
	settings *SettingsStore
	repo     *Repo
	drafts   *DraftStore
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

func (s *Server) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/state", s.handleState)
	mux.HandleFunc("GET /api/doc", s.handleGetDoc)
	mux.HandleFunc("PUT /api/doc", s.handlePutDoc)
	mux.HandleFunc("PUT /api/raw", s.handlePutRaw)
	mux.HandleFunc("POST /api/rulefile", s.handleNewRuleFile)
	mux.HandleFunc("GET /api/draft", s.handleGetDraft)
	mux.HandleFunc("DELETE /api/draft", s.handleDiscard)
	mux.HandleFunc("POST /api/validate", s.handleValidate)
	mux.HandleFunc("POST /api/commit", s.handleCommit)
	mux.HandleFunc("GET /api/history", s.handleHistory)
	mux.HandleFunc("POST /api/sync", s.handleSync)
	mux.HandleFunc("GET /api/settings", s.handleGetSettings)
	mux.HandleFunc("PUT /api/settings", s.handlePutSettings)
	mux.HandleFunc("POST /api/settings/test", s.handleTestSettings)
}

// effective returns the user's view of a file: their draft if any, else the repo version.
func (s *Server) effective(uid, p string) (content []byte, exists, fromDraft bool, err error) {
	if d, ok := s.drafts.Get(uid, p); ok {
		return []byte(d.Content), true, true, nil
	}
	b, ok, err := s.repo.ReadFile(p)
	return b, ok, false, err
}

type fileRef struct {
	Path    string `json:"path"`
	Pattern string `json:"pattern"`
	Exists  bool   `json:"exists"`
}

// toRepoPattern maps a path from the Prometheus config (relative to the
// config file, or absolute under the mount path) to a repo-relative pattern.
func toRepoPattern(st Settings, p string) (string, bool) {
	cfgDir := path.Dir(st.ConfigPath)
	if path.IsAbs(p) {
		mp := strings.TrimSuffix(st.MountPath, "/")
		if mp != "" && strings.HasPrefix(p, mp+"/") {
			return path.Join(cfgDir, strings.TrimPrefix(p, mp+"/")), true
		}
		return "", false
	}
	return path.Join(cfgDir, p), true
}

func hasMeta(p string) bool { return strings.ContainsAny(p, "*?[") }

// resolveFiles finds rule files and file_sd files referenced by prometheus.yml.
func (s *Server) resolveFiles(uid string) (rules, sd []fileRef) {
	st := s.settings.Get()
	content, ok, _, _ := s.effective(uid, st.ConfigPath)
	if !ok {
		return nil, nil
	}
	var pc struct {
		RuleFiles     []string `yaml:"rule_files"`
		ScrapeConfigs []struct {
			FileSD []struct {
				Files []string `yaml:"files"`
			} `yaml:"file_sd_configs"`
		} `yaml:"scrape_configs"`
	}
	_ = yaml.Unmarshal(content, &pc)

	all := map[string]bool{}
	for _, f := range s.repo.ListFiles() {
		all[f] = true
	}
	for _, f := range s.drafts.Paths(uid) {
		all[f] = true
	}
	resolve := func(patterns []string) []fileRef {
		var out []fileRef
		seen := map[string]bool{}
		for _, raw := range patterns {
			pat, ok := toRepoPattern(st, raw)
			if !ok {
				continue
			}
			if !hasMeta(pat) {
				if !seen[pat] {
					seen[pat] = true
					out = append(out, fileRef{Path: pat, Pattern: raw, Exists: all[pat]})
				}
				continue
			}
			var matches []string
			for f := range all {
				if m, _ := path.Match(pat, f); m && !seen[f] {
					matches = append(matches, f)
				}
			}
			sort.Strings(matches)
			for _, f := range matches {
				seen[f] = true
				out = append(out, fileRef{Path: f, Pattern: raw, Exists: true})
			}
		}
		return out
	}
	rules = resolve(pc.RuleFiles)
	var sdPatterns []string
	for _, sc := range pc.ScrapeConfigs {
		for _, f := range sc.FileSD {
			sdPatterns = append(sdPatterns, f.Files...)
		}
	}
	sd = resolve(sdPatterns)
	return rules, sd
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	st := s.settings.Get()
	rules, sd := s.resolveFiles(u.Sub)
	_, err := exec.LookPath(s.cfg.PromtoolPath)
	writeJSON(w, map[string]any{
		"user":      u,
		"isAdmin":   s.auth.IsAdmin(u),
		"authMode":  s.cfg.AuthMode,
		"settings":  st.Public(),
		"repo":      s.repo.Status(),
		"ruleFiles": rules,
		"sdFiles":   sd,
		"drafts":    s.drafts.Paths(u.Sub),
		"promtool":  err == nil,
	})
}

func (s *Server) handleGetDoc(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	p, err := safeRepoPath(r.URL.Query().Get("file"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	content, exists, fromDraft, err := s.effective(u.Sub, p)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	resp := map[string]any{"path": p, "exists": exists, "fromDraft": fromDraft, "raw": string(content), "data": nil}
	if doc, err := parseYAMLDoc(content); err != nil {
		resp["parseError"] = err.Error()
	} else if js, err := docToJSON(doc); err == nil {
		resp["data"] = js
	}
	writeJSON(w, resp)
}

// storeDraft writes content as the user's draft for p.
func (s *Server) storeDraft(uid, p string, content []byte) error {
	repoContent, repoExists, err := s.repo.ReadFile(p)
	if err != nil {
		return err
	}
	s.drafts.Set(uid, p, string(content), repoContent, repoExists)
	return nil
}

// handlePutDoc sets one top-level key (or the whole document if key is empty)
// to the JSON body, merging it into the existing YAML.
func (s *Server) handlePutDoc(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	p, err := safeRepoPath(r.URL.Query().Get("file"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	key := r.URL.Query().Get("key")
	body, err := io.ReadAll(io.LimitReader(r.Body, 10<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var out []byte
	if strings.EqualFold(path.Ext(p), ".json") && key == "" {
		var v any
		if err := json.Unmarshal(body, &v); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		out, _ = json.MarshalIndent(v, "", "  ")
		out = append(out, '\n')
	} else {
		content, _, _, err := s.effective(u.Sub, p)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		doc, err := parseYAMLDoc(content)
		if err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("bestehende Datei ist kein gültiges YAML: %w", err))
			return
		}
		val, err := jsonToNode(body)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if key == "" {
			root := docRoot(doc, val.Kind)
			mergeNode(root, val)
		} else {
			root := docRoot(doc, yaml.MappingNode)
			if root.Kind != yaml.MappingNode {
				writeErr(w, http.StatusBadRequest, errors.New("Dokument ist kein Mapping"))
				return
			}
			mapSet(root, key, val)
		}
		if out, err = encodeYAML(doc); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		out = restoreBlankLines(content, out)
	}
	if err := s.storeDraft(u.Sub, p, out); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.handleGetDoc(w, r)
}

func (s *Server) handlePutRaw(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	p, err := safeRepoPath(r.URL.Query().Get("file"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 10<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var tmp yaml.Node
	if err := yaml.Unmarshal(body, &tmp); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("YAML-Fehler: %w", err))
		return
	}
	if err := s.storeDraft(u.Sub, p, body); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.handleGetDoc(w, r)
}

// handleNewRuleFile creates a rule file and references it in rule_files.
func (s *Server) handleNewRuleFile(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var req struct {
		Name string `json:"name"` // relative to the config dir
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	st := s.settings.Get()
	rel := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(req.Name)), "/")
	p, err := safeRepoPath(path.Join(path.Dir(st.ConfigPath), rel))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if _, exists, _, _ := s.effective(u.Sub, p); exists {
		writeErr(w, http.StatusConflict, fmt.Errorf("Datei %s existiert bereits", p))
		return
	}
	if err := s.storeDraft(u.Sub, p, []byte("groups: []\n")); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	rules, _ := s.resolveFiles(u.Sub)
	referenced := false
	for _, f := range rules {
		referenced = referenced || f.Path == p
	}
	if !referenced {
		content, _, _, _ := s.effective(u.Sub, st.ConfigPath)
		doc, err := parseYAMLDoc(content)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		root := docRoot(doc, yaml.MappingNode)
		rf := mapGet(root, "rule_files")
		item := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: rel}
		if rf == nil || rf.Kind != yaml.SequenceNode {
			mapSet(root, "rule_files", &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{item}})
		} else {
			rf.Content = append(rf.Content, item)
			rf.Style = 0
		}
		out, err := encodeYAML(doc)
		out = restoreBlankLines(content, out)
		if err == nil {
			err = s.storeDraft(u.Sub, st.ConfigPath, out)
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
	}
	writeJSON(w, map[string]string{"path": p})
}

func (s *Server) handleGetDraft(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	type entry struct {
		Path            string `json:"path"`
		New             bool   `json:"new"`
		Diff            string `json:"diff"`
		UpstreamChanged bool   `json:"upstreamChanged"`
		Updated         string `json:"updated"`
	}
	var out []entry
	for p, d := range s.drafts.All(u.Sub) {
		repo, exists, _ := s.repo.ReadFile(p)
		cur := ""
		if exists {
			cur = hashContent(repo)
		}
		diff, _ := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
			A: difflib.SplitLines(string(repo)), B: difflib.SplitLines(d.Content),
			FromFile: "a/" + p, ToFile: "b/" + p, Context: 3,
		})
		out = append(out, entry{Path: p, New: d.BaseHash == "", Diff: diff, UpstreamChanged: cur != d.BaseHash,
			Updated: d.Updated.Format(time.RFC3339)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	writeJSON(w, map[string]any{"files": out})
}

func (s *Server) handleDiscard(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	s.drafts.Discard(u.Sub, r.URL.Query().Get("file"))
	writeJSON(w, map[string]bool{"ok": true})
}

type ValidationResult struct {
	OK       bool     `json:"ok"`
	Promtool bool     `json:"promtool"`
	Output   string   `json:"output"`
	Checked  []string `json:"checked"`
}

// validate applies the user's drafts to a copy of the repo and runs promtool.
func (s *Server) validate(ctx context.Context, uid string) (*ValidationResult, error) {
	tmp, err := os.MkdirTemp("", "promgui-validate-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	if err := s.repo.Snapshot(tmp); err != nil {
		return nil, err
	}
	res := &ValidationResult{OK: true}
	var out strings.Builder
	for p, d := range s.drafts.All(uid) {
		full := filepath.Join(tmp, filepath.FromSlash(p))
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(d.Content), 0o644); err != nil {
			return nil, err
		}
		var n yaml.Node
		if err := yaml.Unmarshal([]byte(d.Content), &n); err != nil {
			res.OK = false
			fmt.Fprintf(&out, "%s: YAML-Fehler: %v\n", p, err)
		}
	}
	st := s.settings.Get()
	rules, _ := s.resolveFiles(uid)
	promtool, err := exec.LookPath(s.cfg.PromtoolPath)
	res.Promtool = err == nil
	if !res.Promtool {
		out.WriteString("promtool nicht gefunden – es wurde nur die YAML-Syntax geprüft.\n")
		res.Output = out.String()
		return res, nil
	}
	run := func(args ...string) {
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cctx, promtool, args...)
		cmd.Dir = tmp
		b, err := cmd.CombinedOutput()
		fmt.Fprintf(&out, "$ promtool %s\n%s\n", strings.Join(args, " "), strings.TrimSpace(string(b)))
		if err != nil {
			res.OK = false
		}
	}
	if _, err := os.Stat(filepath.Join(tmp, st.ConfigPath)); err == nil {
		run("check", "config", "--syntax-only", "--lint=none", st.ConfigPath)
		res.Checked = append(res.Checked, st.ConfigPath)
	}
	var ruleFiles []string
	for _, f := range rules {
		if _, err := os.Stat(filepath.Join(tmp, f.Path)); err == nil {
			ruleFiles = append(ruleFiles, f.Path)
		} else {
			res.OK = false
			fmt.Fprintf(&out, "Regeldatei %s (aus rule_files: %s) existiert nicht\n", f.Path, f.Pattern)
		}
	}
	if len(ruleFiles) > 0 {
		run(append([]string{"check", "rules", "--lint=none"}, ruleFiles...)...)
		res.Checked = append(res.Checked, ruleFiles...)
	}
	res.Output = out.String()
	return res, nil
}

func (s *Server) handleValidate(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	res, err := s.validate(r.Context(), u.Sub)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, res)
}

func (s *Server) handleCommit(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var req struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(req.Message) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("Commit-Nachricht fehlt"))
		return
	}
	drafts := s.drafts.All(u.Sub)
	if len(drafts) == 0 {
		writeErr(w, http.StatusBadRequest, errors.New("keine Änderungen vorhanden"))
		return
	}
	if err := s.repo.Sync(r.Context()); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	val, err := s.validate(r.Context(), u.Sub)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !val.OK {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "Validierung fehlgeschlagen – es wurde nichts committet.", "validation": val})
		return
	}
	creq := CommitRequest{AuthorName: u.Name, AuthorEmail: u.Email, Message: req.Message,
		Files: map[string][]byte{}, BaseHashes: map[string]string{}}
	for p, d := range drafts {
		creq.Files[p] = []byte(d.Content)
		creq.BaseHashes[p] = d.BaseHash
	}
	res, err := s.repo.Commit(r.Context(), creq)
	if err != nil {
		code := http.StatusBadGateway
		var ce *ConflictError
		if errors.As(err, &ce) {
			code = http.StatusConflict
		}
		writeErr(w, code, err)
		return
	}
	s.drafts.Discard(u.Sub, "")
	writeJSON(w, map[string]any{"result": res, "validation": val})
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	file := r.URL.Query().Get("file")
	if file != "" {
		var err error
		if file, err = safeRepoPath(file); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	log, err := s.repo.Log(r.Context(), 100, file)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]any{"commits": log})
}

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	if err := s.repo.Sync(r.Context()); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, s.repo.Status())
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.settings.Get().Public())
}

func (s *Server) settingsFromRequest(r *http.Request) (Settings, error) {
	var in Settings
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		return in, err
	}
	cur := s.settings.Get()
	if in.Token == "" {
		in.Token = cur.Token // empty = keep existing token
	}
	in.RepoURL = strings.TrimSpace(in.RepoURL)
	if in.CommitMode != "pr" {
		in.CommitMode = "direct"
	}
	if in.ConfigPath == "" {
		in.ConfigPath = "prometheus.yml"
	}
	if _, err := safeRepoPath(in.ConfigPath); err != nil {
		return in, err
	}
	if in.BotName == "" {
		in.BotName = cur.BotName
	}
	if in.BotEmail == "" {
		in.BotEmail = cur.BotEmail
	}
	return in, nil
}

func (s *Server) handleTestSettings(w http.ResponseWriter, r *http.Request) {
	if !s.auth.IsAdmin(userFrom(r)) {
		writeErr(w, http.StatusForbidden, errors.New("nur für Administratoren"))
		return
	}
	in, err := s.settingsFromRequest(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	sha, err := s.repo.TestConnection(r.Context(), in)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]string{"sha": sha})
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	if !s.auth.IsAdmin(userFrom(r)) {
		writeErr(w, http.StatusForbidden, errors.New("nur für Administratoren"))
		return
	}
	in, err := s.settingsFromRequest(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.settings.Save(in); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if err := s.repo.Sync(r.Context()); err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Errorf("gespeichert, aber Synchronisierung fehlgeschlagen: %w", err))
		return
	}
	writeJSON(w, s.repo.Status())
}
