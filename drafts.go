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

type userDraft struct {
	Files map[string]*DraftFile `json:"files"`
	Log   []string              `json:"log"` // human readable actions, used for the commit message
}

// DraftStore keeps every user's uncommitted changes, persisted per user on disk.
type DraftStore struct {
	mu  sync.Mutex
	dir string
	m   map[string]*userDraft
}

func NewDraftStore(dir string) *DraftStore {
	_ = os.MkdirAll(dir, 0o700)
	return &DraftStore{dir: dir, m: map[string]*userDraft{}}
}

func (d *DraftStore) file(uid string) string {
	return filepath.Join(d.dir, hashContent([]byte(uid))[:24]+".json")
}

func (d *DraftStore) load(uid string) *userDraft {
	if u, ok := d.m[uid]; ok {
		return u
	}
	u := &userDraft{}
	if b, err := os.ReadFile(d.file(uid)); err == nil {
		_ = json.Unmarshal(b, u)
	}
	if u.Files == nil {
		u.Files = map[string]*DraftFile{}
	}
	d.m[uid] = u
	return u
}

func (d *DraftStore) persist(uid string) {
	u := d.m[uid]
	if len(u.Files) == 0 && len(u.Log) == 0 {
		_ = os.Remove(d.file(uid))
		return
	}
	b, _ := json.MarshalIndent(u, "", " ")
	_ = os.WriteFile(d.file(uid), b, 0o600)
}

func (d *DraftStore) Get(uid, p string) (*DraftFile, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f, ok := d.load(uid).Files[p]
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
	for k, v := range d.load(uid).Files {
		out[k] = *v
	}
	return out
}

func (d *DraftStore) Paths(uid string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := []string{}
	for k := range d.load(uid).Files {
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
	u := d.load(uid)
	if repoExists && string(repoContent) == content {
		delete(u.Files, p)
		if len(u.Files) == 0 {
			u.Log = nil
		}
		d.persist(uid)
		return
	}
	f, ok := u.Files[p]
	if !ok {
		f = &DraftFile{}
		if repoExists {
			f.BaseHash = hashContent(repoContent)
		}
		u.Files[p] = f
	}
	f.Content = content
	f.Updated = time.Now()
	d.persist(uid)
}

func (d *DraftStore) AddLog(uid, msg string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	u := d.load(uid)
	for _, l := range u.Log {
		if l == msg {
			return
		}
	}
	u.Log = append(u.Log, msg)
	d.persist(uid)
}

func (d *DraftStore) Log(uid string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.load(uid).Log...)
}

// Discard drops the draft of one file, or everything when p is empty.
func (d *DraftStore) Discard(uid, p string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	u := d.load(uid)
	if p == "" {
		u.Files = map[string]*DraftFile{}
	} else {
		delete(u.Files, p)
	}
	if len(u.Files) == 0 {
		u.Log = nil
	}
	d.persist(uid)
}
