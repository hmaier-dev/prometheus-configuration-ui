package main

import (
	"errors"
	"fmt"
	"net/http"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Scrape jobs live in the main config (scrape_configs) and in the files
// referenced by scrape_config_files, which also have a top-level
// scrape_configs list. A job is addressed by its file and its index there.

const newFileOption = "__new__"

type jobEntry struct {
	File  string
	Index int
	Node  *yaml.Node
}

func (s *Server) configRoot(uid string) (*yaml.Node, bool, error) {
	doc, exists, err := s.loadDoc(uid, s.settings.Get().ConfigPath)
	if err != nil {
		return nil, exists, err
	}
	return docRoot(doc, yaml.MappingNode), exists, nil
}

// jobFiles are the files that may contain jobs: the main config first,
// then the existing files matched by scrape_config_files.
func (s *Server) jobFiles(uid string) []string {
	files := []string{s.settings.Get().ConfigPath}
	for _, f := range s.resolveFiles(uid).Scrape {
		if f.Exists && !slices.Contains(files, f.Path) {
			files = append(files, f.Path)
		}
	}
	return files
}

// loadJobs returns all jobs of all job files; parse errors are per file.
func (s *Server) loadJobs(uid string) (jobs []jobEntry, errs map[string]string) {
	errs = map[string]string{}
	for _, f := range s.jobFiles(uid) {
		doc, _, err := s.loadDoc(uid, f)
		if err != nil {
			errs[f] = err.Error()
			continue
		}
		if sc := mapGet(docRoot(doc, yaml.MappingNode), "scrape_configs"); sc != nil {
			for i, j := range sc.Content {
				jobs = append(jobs, jobEntry{File: f, Index: i, Node: j})
			}
		}
	}
	return jobs, errs
}

// jobSeq returns the scrape_configs list of a document, creating it if needed.
func jobSeq(doc *yaml.Node) *yaml.Node {
	root := docRoot(doc, yaml.MappingNode)
	sc := mapGet(root, "scrape_configs")
	if sc == nil || sc.Kind != yaml.SequenceNode {
		mapSet(root, "scrape_configs", seqNode())
		sc = mapGet(root, "scrape_configs")
	}
	return sc
}

// scrapeDir is the directory (relative to the config) where new scrape
// config files go: the one of the first scrape_config_files entry, else "scrape".
func (s *Server) scrapeDir(uid string) string {
	st := s.settings.Get()
	cfgDir := path.Dir(st.ConfigPath)
	root, _, err := s.configRoot(uid)
	if err == nil {
		for _, raw := range mapList(root, "scrape_config_files") {
			if p, ok := toRepoPattern(st, cfgDir, raw); ok {
				if rel, ok := relTo(cfgDir, path.Dir(p)); ok {
					return rel
				}
			}
		}
	}
	return "scrape"
}

func relTo(dir, p string) (string, bool) {
	if dir == "." {
		return p, true
	}
	if p == dir {
		return ".", true
	}
	if strings.HasPrefix(p, dir+"/") {
		return strings.TrimPrefix(p, dir+"/"), true
	}
	return "", false
}

// createScrapeFile creates an empty scrape config file and adds it to
// scrape_config_files unless an existing entry already matches it.
func (s *Server) createScrapeFile(uid, name string) (string, error) {
	st := s.settings.Get()
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("Bitte einen Dateinamen für die neue Datei angeben")
	}
	if ext := strings.ToLower(path.Ext(name)); ext != ".yml" && ext != ".yaml" {
		name += ".yml"
	}
	if !strings.Contains(name, "/") {
		name = path.Join(s.scrapeDir(uid), name)
	}
	rel := strings.TrimPrefix(path.Clean("/"+name), "/")
	p, err := safeRepoPath(path.Join(path.Dir(st.ConfigPath), rel))
	if err != nil {
		return "", err
	}
	if _, exists, _, _ := s.effective(uid, p); exists {
		return "", fmt.Errorf("Datei %s existiert bereits", p)
	}
	if err := s.storeDraft(uid, p, []byte("scrape_configs: []\n")); err != nil {
		return "", err
	}
	for _, f := range s.resolveFiles(uid).Scrape {
		if f.Path == p {
			return p, nil
		}
	}
	return p, s.editDoc(uid, st.ConfigPath, func(doc *yaml.Node) error {
		root := docRoot(doc, yaml.MappingNode)
		item := scalarNode(rel)
		if sf := mapGet(root, "scrape_config_files"); sf != nil && sf.Kind == yaml.SequenceNode {
			sf.Content = append(sf.Content, item)
			sf.Style = 0
		} else {
			mapSet(root, "scrape_config_files", seqNode(item))
		}
		return nil
	})
}

// ======================================================================= page

type JobRow struct {
	File                         string
	Index                        int
	Name, Scheme, Path, Interval string
	Targets                      []string
	StaticCount                  int
	SD                           []string
	Auth                         bool
	Relabel                      int
}

type JobFileGroup struct {
	File       string
	Main       bool
	ParseError string
	Total      int
	Jobs       []JobRow
}

type JobsData struct {
	ConfigPath string
	Exists     bool
	Query      string
	File       string // filter
	Files      []string
	Groups     []JobFileGroup
	Total      int
	Shown      int
	Problems   []string
}

func (s *Server) pageJobs(w http.ResponseWriter, r *http.Request) {
	s.renderJobs(w, r, "", "")
}

func jobRow(file string, i int, j *yaml.Node, globalInterval string) JobRow {
	row := JobRow{File: file, Index: i, Name: mapStr(j, "job_name"), Scheme: mapStr(j, "scheme"), Path: mapStr(j, "metrics_path"),
		Interval: mapStr(j, "scrape_interval"), Auth: mapGet(j, "basic_auth") != nil || mapGet(j, "authorization") != nil}
	row.Scheme = cmpOr(row.Scheme, "http")
	row.Path = cmpOr(row.Path, "/metrics")
	row.Interval = cmpOr(row.Interval, globalInterval, "1m")
	if sc := mapGet(j, "static_configs"); sc != nil {
		for _, g := range sc.Content {
			row.Targets = append(row.Targets, mapList(g, "targets")...)
		}
	}
	row.StaticCount = len(row.Targets)
	if len(row.Targets) > 6 {
		row.Targets = row.Targets[:6]
	}
	for _, k := range mapKeys(j) {
		if strings.HasSuffix(k, "_sd_configs") {
			row.SD = append(row.SD, strings.TrimSuffix(k, "_sd_configs"))
		}
	}
	if rl := mapGet(j, "relabel_configs"); rl != nil {
		row.Relabel = len(rl.Content)
	}
	return row
}

func cmpOr(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func (s *Server) renderJobs(w http.ResponseWriter, r *http.Request, flash, flashErr string) {
	u := userFrom(r)
	p := s.newPage(r, "jobs", "Scrape-Jobs")
	p.Flash, p.FlashErr = flash, flashErr
	// filters only from the URL: the job form posts its own "file" field
	qs := r.URL.Query()
	d := &JobsData{ConfigPath: p.Settings.ConfigPath, Query: strings.TrimSpace(qs.Get("q")), File: qs.Get("file")}
	_, d.Exists, _, _ = s.effective(u.Sub, d.ConfigPath)
	gi := ""
	if root, _, err := s.configRoot(u.Sub); err == nil {
		gi = mapStr(mapGet(root, "global"), "scrape_interval")
	}
	jobs, errs := s.loadJobs(u.Sub)
	d.Files = s.jobFiles(u.Sub)
	for _, pr := range s.resolveFiles(u.Sub).Problems {
		if strings.HasPrefix(pr, "scrape_config_files") {
			d.Problems = append(d.Problems, pr)
		}
	}
	q := strings.ToLower(d.Query)
	for _, f := range d.Files {
		if d.File != "" && f != d.File {
			continue
		}
		g := JobFileGroup{File: f, Main: f == d.ConfigPath, ParseError: errs[f]}
		for _, j := range jobs {
			if j.File != f {
				continue
			}
			g.Total++
			if q != "" && !strings.Contains(strings.ToLower(nodeYAML(j.Node)), q) {
				continue
			}
			g.Jobs = append(g.Jobs, jobRow(f, j.Index, j.Node, gi))
		}
		d.Total += g.Total
		d.Shown += len(g.Jobs)
		// hide an empty main config when the jobs live in scrape files
		if g.Main && g.Total == 0 && g.ParseError == "" && len(d.Files) > 1 {
			continue
		}
		if q != "" && len(g.Jobs) == 0 {
			continue
		}
		d.Groups = append(d.Groups, g)
	}
	p.Data = d
	s.render(w, p)
}

// ======================================================================= edit

func (s *Server) prepJobForm(uid string, f *JobForm) *JobForm {
	if root, _, err := s.configRoot(uid); err == nil {
		g := mapGet(root, "global")
		f.GlobalInterval, f.GlobalTimeout = mapStr(g, "scrape_interval"), mapStr(g, "scrape_timeout")
	}
	f.Actions = relabelActions
	for _, sn := range jobSnippets {
		f.Snippets = append(f.Snippets, sn.Name)
	}
	f.Files = s.jobFiles(uid)
	f.ConfigPath = s.settings.Get().ConfigPath
	f.ScrapeDir = path.Join(path.Dir(f.ConfigPath), s.scrapeDir(uid))
	f.SuggestedSDFile = "targets/" + cmpOr(safeName(f.JobName), "job") + ".yml"
	jobFile := f.File
	if !slices.Contains(f.Files, jobFile) {
		jobFile = f.ConfigPath
	}
	for i := range f.FileSD {
		f.FileSD[i].Info = s.sdFileInfo(uid, path.Dir(jobFile), f.FileSD[i].Files)
	}
	return f
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || r == '.' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, strings.TrimSpace(s))
}

// sdFileInfo resolves the files of a file_sd entry (relative to the job's file).
func (s *Server) sdFileInfo(uid, base, files string) []SDFileInfo {
	st := s.settings.Get()
	var out []SDFileInfo
	for _, raw := range splitItems(files) {
		in := SDFileInfo{Raw: raw}
		rp, ok := toRepoPattern(st, base, raw)
		if !ok {
			out = append(out, in)
			continue
		}
		in.Path = rp
		if hasMeta(rp) {
			in.Glob = true
			for _, f := range slices.Concat(s.repo.ListFiles(), s.drafts.Paths(uid)) {
				if m, _ := path.Match(rp, f); m {
					in.Matches++
				}
			}
		} else if b, exists, _, _ := s.effective(uid, rp); exists {
			in.Exists = true
			var groups []struct {
				Targets []string `yaml:"targets"`
			}
			_ = yaml.Unmarshal(b, &groups)
			for _, g := range groups {
				in.Count += len(g.Targets)
			}
		}
		out = append(out, in)
	}
	return out
}

// relPath is p relative to dir (both repo paths), as used in file_sd_configs.
func relPath(dir, p string) string {
	if r, err := filepath.Rel(filepath.FromSlash(dir), filepath.FromSlash(p)); err == nil {
		return filepath.ToSlash(r)
	}
	return p
}

// moveStaticToFileSD writes the static target groups of the form into a new
// file_sd file and replaces them in the form by a reference to it.
func (s *Server) moveStaticToFileSD(uid string, f *JobForm) (string, error) {
	cfgDir := path.Dir(s.settings.Get().ConfigPath)
	name := cmpOr(f.ToFileSDName, "targets/"+cmpOr(safeName(f.JobName), "job")+".yml")
	if ext := strings.ToLower(path.Ext(name)); ext != ".yml" && ext != ".yaml" {
		name += ".yml"
	}
	p, err := safeRepoPath(path.Join(cfgDir, strings.TrimPrefix(path.Clean("/"+name), "/")))
	if err != nil {
		return "", err
	}
	if _, exists, _, _ := s.effective(uid, p); exists {
		return "", fmt.Errorf("Target-Datei %s existiert bereits. Anderen Namen wählen oder die Datei oben unter „Target-Dateien“ eintragen", p)
	}
	sd := &SDForm{File: p, Groups: f.Static}
	seq, err := sd.toNode()
	if err != nil {
		return "", err
	}
	if len(seq.Content) == 0 {
		return "", errors.New("Keine statischen Targets zum Auslagern vorhanden")
	}
	out, err := encodeYAML(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{seq}})
	if err != nil {
		return "", err
	}
	if err := s.storeDraft(uid, p, out); err != nil {
		return "", err
	}
	f.Static = nil
	f.FileSD = append([]FileSDForm{{ID: newID(), Files: relPath(path.Dir(f.File), p)}}, f.FileSD...)
	f.ToFileSD, f.ToFileSDName = false, ""
	return p, nil
}

// createMissingSDFiles creates the plain (non-glob) file_sd files of the job
// that do not exist yet, as empty target lists.
func (s *Server) createMissingSDFiles(uid string, f *JobForm) ([]string, error) {
	var created []string
	for _, row := range f.FileSD {
		for _, in := range s.sdFileInfo(uid, path.Dir(f.File), row.Files) {
			if in.Glob || in.Exists || in.Path == "" {
				continue
			}
			p, err := safeRepoPath(in.Path)
			if err != nil {
				return created, fmt.Errorf("Target-Datei %q: %w", in.Raw, err)
			}
			if err := s.storeDraft(uid, p, []byte("[]\n")); err != nil {
				return created, err
			}
			created = append(created, p)
		}
	}
	return created, nil
}

// defaultJobFile is where a new job goes: the requested file, else the
// last scrape config file (jobs are usually kept there), else the main config.
func (s *Server) defaultJobFile(uid, want string) string {
	files := s.jobFiles(uid)
	if slices.Contains(files, want) {
		return want
	}
	return files[len(files)-1]
}

func (s *Server) jobEdit(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	i := intParam(r, "i")
	file := r.FormValue("f")
	f := &JobForm{Index: -1, HonorTimestamps: true, Static: []TargetGroupForm{{ID: newID()}}}
	if i >= 0 {
		if !slices.Contains(s.jobFiles(u.Sub), file) {
			http.Error(w, "Datei ist keine Scrape-Konfiguration", http.StatusBadRequest)
			return
		}
		doc, _, err := s.loadDoc(u.Sub, file)
		var sc *yaml.Node
		if err == nil {
			sc = mapGet(docRoot(doc, yaml.MappingNode), "scrape_configs")
		}
		if sc == nil || i >= len(sc.Content) {
			http.Error(w, "Job nicht gefunden", http.StatusNotFound)
			return
		}
		f = jobFormFromNode(sc.Content[i])
		f.Index, f.OrigFile = i, file
		if r.FormValue("dup") != "" {
			f.Index, f.OrigFile = -1, ""
			f.JobName += "-kopie"
		}
	}
	f.File = s.defaultJobFile(u.Sub, file)
	s.fragment(w, "job_edit", s.prepJobForm(u.Sub, f))
}

func (s *Server) jobSave(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	_ = r.ParseForm()
	f := jobFormFromRequest(r)
	oldName, notes, err := s.saveJob(u.Sub, f)
	if err != nil {
		f.Error = err.Error()
		s.formError(w, "job_edit", s.prepJobForm(u.Sub, f))
		return
	}
	switch {
	case f.Index < 0:
		s.drafts.AddLog(u.Sub, "Job hinzugefügt: "+f.JobName)
	case oldName != f.JobName:
		s.drafts.AddLog(u.Sub, fmt.Sprintf("Job umbenannt: %s → %s", oldName, f.JobName))
	case f.OrigFile != f.File:
		s.drafts.AddLog(u.Sub, fmt.Sprintf("Job verschoben: %s → %s", f.JobName, path.Base(f.File)))
	default:
		s.drafts.AddLog(u.Sub, "Job geändert: "+f.JobName)
	}
	for _, n := range notes {
		s.drafts.AddLog(u.Sub, n)
	}
	msg := "Job „" + f.JobName + "“ gespeichert – noch nicht committet"
	if len(notes) > 0 {
		msg += ". " + strings.Join(notes, ". ")
	}
	s.renderJobs(w, r, msg, "")
}

// saveJob writes the form into its file. A changed target file moves the job.
func (s *Server) saveJob(uid string, f *JobForm) (oldName string, notes []string, err error) {
	files := s.jobFiles(uid)
	if f.Index >= 0 && !slices.Contains(files, f.OrigFile) {
		return "", nil, errors.New("Job existiert nicht mehr (wurde zwischenzeitlich geändert?)")
	}
	if f.File != newFileOption && !slices.Contains(files, f.File) {
		return "", nil, fmt.Errorf("%s ist keine Scrape-Konfiguration", f.File)
	}
	// job names must be unique across all files
	jobs, _ := s.loadJobs(uid)
	for _, j := range jobs {
		if (j.File != f.OrigFile || j.Index != f.Index) && mapStr(j.Node, "job_name") == f.JobName {
			return "", nil, fmt.Errorf("Ein Job %q existiert bereits (in %s)", f.JobName, j.File)
		}
	}
	if f.Index >= 0 {
		// check the job still is where the form came from, before anything is written
		doc, _, err := s.loadDoc(uid, f.OrigFile)
		if err != nil {
			return "", nil, err
		}
		if sc := mapGet(docRoot(doc, yaml.MappingNode), "scrape_configs"); sc == nil || f.Index >= len(sc.Content) {
			return "", nil, errors.New("Job existiert nicht mehr (wurde zwischenzeitlich geändert?)")
		}
	}
	// catch form errors before any file is created
	if _, err := f.toNode(nil); err != nil {
		return "", nil, err
	}
	if f.File == newFileOption {
		p, err := s.createScrapeFile(uid, f.NewFile)
		if err != nil {
			return "", nil, err
		}
		f.File, f.NewFile = p, ""
	}
	if f.ToFileSD {
		p, err := s.moveStaticToFileSD(uid, f)
		if err != nil {
			return "", nil, err
		}
		notes = append(notes, fmt.Sprintf("Targets von %s nach %s ausgelagert", f.JobName, p))
	}
	created, err := s.createMissingSDFiles(uid, f)
	for _, c := range created {
		notes = append(notes, "Target-Datei angelegt: "+c)
	}
	if err != nil {
		return "", notes, err
	}

	if f.Index < 0 {
		return "", notes, s.editDoc(uid, f.File, func(doc *yaml.Node) error {
			n, err := f.toNode(nil)
			if err != nil {
				return err
			}
			sc := jobSeq(doc)
			sc.Content = append(sc.Content, n)
			sc.Style = 0
			return nil
		})
	}

	var moved *yaml.Node
	err = s.editDoc(uid, f.OrigFile, func(doc *yaml.Node) error {
		sc := jobSeq(doc)
		orig := sc.Content[f.Index]
		oldName = mapStr(orig, "job_name")
		n, err := f.toNode(orig)
		if err != nil {
			return err
		}
		mergeNode(orig, n)
		if f.File != f.OrigFile {
			sc.Content = slices.Delete(sc.Content, f.Index, f.Index+1)
			moved = orig
		}
		return nil
	})
	if err != nil || moved == nil {
		return oldName, notes, err
	}
	return oldName, notes, s.editDoc(uid, f.File, func(doc *yaml.Node) error {
		sc := jobSeq(doc)
		sc.Content = append(sc.Content, moved)
		sc.Style = 0
		return nil
	})
}

func (s *Server) jobDelete(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	i := intParam(r, "i")
	file := r.FormValue("f")
	var name string
	err := errors.New("Job nicht gefunden")
	if slices.Contains(s.jobFiles(u.Sub), file) {
		err = s.editDoc(u.Sub, file, func(doc *yaml.Node) error {
			sc := mapGet(docRoot(doc, yaml.MappingNode), "scrape_configs")
			if sc == nil || i < 0 || i >= len(sc.Content) {
				return errors.New("Job nicht gefunden")
			}
			name = mapStr(sc.Content[i], "job_name")
			sc.Content = slices.Delete(sc.Content, i, i+1)
			return nil
		})
	}
	if err != nil {
		s.renderJobs(w, r, "", err.Error())
		return
	}
	s.drafts.AddLog(u.Sub, "Job gelöscht: "+name)
	s.renderJobs(w, r, "Job „"+name+"“ gelöscht – noch nicht committet", "")
}
