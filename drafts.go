package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// DraftFile is a pending, not yet committed change of one file by one user.
type DraftFile struct {
	Content  string    `json:"content"`
	BaseHash string    `json:"baseHash"` // sha256 of the repo file when editing started; "" = new file
	Updated  time.Time `json:"updated"`
}

// DraftStore keeps every user's uncommitted changes, persisted per user on disk.
type DraftStore struct {
	mu  sync.Mutex
	dir string
	m   map[string]map[string]*DraftFile
}

func NewDraftStore(dir string) *DraftStore {
	_ = os.MkdirAll(dir, 0o700)
	return &DraftStore{dir: dir, m: map[string]map[string]*DraftFile{}}
}

func (d *DraftStore) file(uid string) string {
	return filepath.Join(d.dir, hashContent([]byte(uid))[:24]+".json")
}

func (d *DraftStore) load(uid string) map[string]*DraftFile {
	if m, ok := d.m[uid]; ok {
		return m
	}
	m := map[string]*DraftFile{}
	if b, err := os.ReadFile(d.file(uid)); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	d.m[uid] = m
	return m
}

func (d *DraftStore) persist(uid string) {
	m := d.m[uid]
	if len(m) == 0 {
		_ = os.Remove(d.file(uid))
		return
	}
	b, _ := json.MarshalIndent(m, "", " ")
	_ = os.WriteFile(d.file(uid), b, 0o600)
}

func (d *DraftStore) Get(uid, p string) (*DraftFile, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f, ok := d.load(uid)[p]
	if !ok {
		return nil, false
	}
	c := *f
	return &c, true
}

func (d *DraftStore) All(uid string) map[string]DraftFile {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := map[string]DraftFile{}
	for k, v := range d.load(uid) {
		out[k] = *v
	}
	return out
}

func (d *DraftStore) Paths(uid string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := []string{}
	for k := range d.load(uid) {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Set stores new content. repoContent/repoExists describe the current repo
// version; if the new content equals it, the draft entry is dropped.
func (d *DraftStore) Set(uid, p, content string, repoContent []byte, repoExists bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m := d.load(uid)
	if repoExists && string(repoContent) == content {
		delete(m, p)
		d.persist(uid)
		return
	}
	f, ok := m[p]
	if !ok {
		f = &DraftFile{}
		if repoExists {
			f.BaseHash = hashContent(repoContent)
		}
		m[p] = f
	}
	f.Content = content
	f.Updated = time.Now()
	d.persist(uid)
}

func (d *DraftStore) Discard(uid, p string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m := d.load(uid)
	if p == "" {
		for k := range m {
			delete(m, k)
		}
	} else {
		delete(m, p)
	}
	d.persist(uid)
}
