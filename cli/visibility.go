package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"
)

const VisibilityPreferencesFilename = "Preferences.json"

const (
	VisibilityFile      = "file"
	VisibilityDirectory = "directory"
	visibilityVersion   = 1
)

type VisibilityLimits struct {
	RuleLimit int
	ByteLimit int
}

type VisibilityRule struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

type visibilityPreferences struct {
	Version    int              `json:"version"`
	ShowHidden bool             `json:"showHidden"`
	Rules      []VisibilityRule `json:"rules"`
}

// VisibilityStore filters presentation only. It never reads, changes or deletes
// a rule's target. The caller supplies Preferences.json in its own state folder,
// not in a watched directory. Rules match lexical absolute paths, not symlink targets.
type VisibilityStore struct {
	writeMu sync.Mutex
	mu      sync.RWMutex
	path    string
	limits  VisibilityLimits
	state   visibilityPreferences
	files   map[string]struct{}
	dirs    map[string]struct{}
}

func OpenVisibilityStore(path string, limits VisibilityLimits) (*VisibilityStore, error) {
	path, err := visibilityPath(path)
	if err != nil {
		return nil, fmt.Errorf("偏好文件路径：%w", err)
	}
	if limits.RuleLimit <= 0 || limits.ByteLimit <= 0 || limits.ByteLimit == int(^uint(0)>>1) {
		return nil, errors.New("隐藏规则数量和偏好文件容量上限必须为有效正数")
	}
	store := &VisibilityStore{path: path, limits: limits}
	state := visibilityPreferences{Version: visibilityVersion, Rules: []VisibilityRule{}}
	if err = store.load(&state); err != nil {
		return nil, err
	}
	if err = store.validate(&state); err != nil {
		return nil, err
	}
	store.commit(state)
	return store, nil
}

// IsHidden does no disk I/O. Directory lookup walks path components, so hiding
// /work/demo cannot accidentally hide its sibling /work/demo-old.
// ShowHidden is independent: the UI can display a hidden item without removing its rule.
func (s *VisibilityStore) IsHidden(path string) bool {
	path, err := visibilityPath(path)
	if err != nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, found := s.files[path]; found {
		return true
	}
	for {
		if _, found := s.dirs[path]; found {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

func (s *VisibilityStore) Rules() []VisibilityRule {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.state.Rules)
}

func (s *VisibilityStore) ShowHidden() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state.ShowHidden
}

func (s *VisibilityStore) SetShowHidden(show bool) error {
	return s.update(func(state *visibilityPreferences) error { state.ShowHidden = show; return nil })
}

func (s *VisibilityStore) HideFile(path string) error {
	return s.hide(path, VisibilityFile)
}

func (s *VisibilityStore) HideDirectory(path string) error {
	return s.hide(path, VisibilityDirectory)
}

func (s *VisibilityStore) hide(path, kind string) error {
	path, err := visibilityPath(path)
	if err != nil {
		return err
	}
	return s.update(func(state *visibilityPreferences) error {
		for index, rule := range state.Rules {
			if rule.Path != path {
				continue
			}
			if rule.Kind == kind || rule.Kind == VisibilityDirectory {
				return nil
			}
			// A directory rule includes the exact path, so a same-path file
			// rule would only make restoring that item needlessly confusing.
			state.Rules[index].Kind = VisibilityDirectory
			return nil
		}
		state.Rules = append(state.Rules, VisibilityRule{Path: path, Kind: kind})
		return nil
	})
}

func (s *VisibilityStore) Remove(rule VisibilityRule) error {
	path, err := visibilityPath(rule.Path)
	if err != nil {
		return err
	}
	if rule.Kind != VisibilityFile && rule.Kind != VisibilityDirectory {
		return errors.New("隐藏规则类型必须是 file 或 directory")
	}
	rule.Path = path
	return s.update(func(state *visibilityPreferences) error {
		state.Rules = slices.DeleteFunc(state.Rules, func(existing VisibilityRule) bool { return existing == rule })
		return nil
	})
}

func (s *VisibilityStore) Clear() error {
	return s.update(func(state *visibilityPreferences) error { state.Rules = []VisibilityRule{}; return nil })
}

// Import old selected-scope rules only before a global preference exists. Once
// the user saves or clears global rules, an old scope must not re-hide paths.
func (s *VisibilityStore) importLegacy(paths []string) error {
	return s.update(func(state *visibilityPreferences) error {
		if _, err := os.Lstat(s.path); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		for _, path := range paths {
			if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return err
			}
			legacy, err := OpenVisibilityStore(path, s.limits)
			if err != nil {
				return fmt.Errorf("读取旧隐藏规则：%w", err)
			}
			state.Rules = append(state.Rules, legacy.Rules()...)
			state.ShowHidden = state.ShowHidden || legacy.ShowHidden()
		}
		return nil
	})
}

func (s *VisibilityStore) update(change func(*visibilityPreferences) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.RLock()
	previous := s.state
	next := previous
	next.Rules = slices.Clone(previous.Rules)
	s.mu.RUnlock()
	if err := change(&next); err != nil {
		return err
	}
	if err := s.validate(&next); err != nil {
		return err
	}
	if previous.ShowHidden == next.ShowHidden && slices.Equal(previous.Rules, next.Rules) {
		return nil
	}
	// No state lock is held while encoding, writing or syncing the file.
	if err := s.save(next); err != nil {
		return err
	}
	s.commit(next)
	return nil
}

func (s *VisibilityStore) commit(state visibilityPreferences) {
	files, dirs := make(map[string]struct{}), make(map[string]struct{})
	for _, rule := range state.Rules {
		if rule.Kind == VisibilityDirectory {
			dirs[rule.Path] = struct{}{}
		} else {
			files[rule.Path] = struct{}{}
		}
	}
	s.mu.Lock()
	s.state, s.files, s.dirs = state, files, dirs
	s.mu.Unlock()
}

func visibilityPath(path string) (string, error) {
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) || !utf8.ValidString(path) {
		return "", errors.New("路径必须是无 NUL 字符的有效绝对路径")
	}
	return filepath.Clean(path), nil
}

func (s *VisibilityStore) validate(state *visibilityPreferences) error {
	if state.Version != visibilityVersion {
		return fmt.Errorf("不支持的偏好文件版本：%d", state.Version)
	}
	unique := make(map[string]string)
	for _, rule := range state.Rules {
		path, err := visibilityPath(rule.Path)
		if err != nil {
			return fmt.Errorf("无效隐藏规则：%w", err)
		}
		if rule.Kind != VisibilityFile && rule.Kind != VisibilityDirectory {
			return fmt.Errorf("无效隐藏规则类型：%q", rule.Kind)
		}
		if unique[path] != VisibilityDirectory {
			unique[path] = rule.Kind
		}
	}
	if len(unique) > s.limits.RuleLimit {
		return fmt.Errorf("隐藏规则超过上限（%d 条）", s.limits.RuleLimit)
	}
	state.Rules = make([]VisibilityRule, 0, len(unique))
	for path, kind := range unique {
		state.Rules = append(state.Rules, VisibilityRule{Path: path, Kind: kind})
	}
	sort.Slice(state.Rules, func(i, j int) bool { return state.Rules[i].Path < state.Rules[j].Path })
	return nil
}

func (s *VisibilityStore) load(state *visibilityPreferences) error {
	if err := visibilityDirectory(filepath.Dir(s.path), false); err != nil {
		return err
	}
	// O_NOFOLLOW prevents a preference-file symlink from reading an unrelated file.
	file, err := os.OpenFile(s.path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取隐藏偏好：%w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > int64(s.limits.ByteLimit) {
		return fmt.Errorf("偏好必须是普通文件，且不超过 %d 字节", s.limits.ByteLimit)
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(s.limits.ByteLimit)+1))
	if err != nil {
		return err
	}
	if len(data) > s.limits.ByteLimit {
		return fmt.Errorf("偏好文件超过上限（%d 字节）", s.limits.ByteLimit)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var loaded *visibilityPreferences
	if err := decoder.Decode(&loaded); err != nil {
		return fmt.Errorf("偏好 JSON 无效：%w", err)
	}
	if loaded == nil {
		return errors.New("偏好 JSON 必须是对象")
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("偏好 JSON 后包含多余内容")
	}
	*state = *loaded
	return nil
}

func (s *VisibilityStore) save(state visibilityPreferences) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > s.limits.ByteLimit {
		return fmt.Errorf("偏好文件超过上限（%d 字节）", s.limits.ByteLimit)
	}
	directory := filepath.Dir(s.path)
	if err = visibilityDirectory(directory, true); err != nil {
		return err
	}
	if info, err := os.Lstat(s.path); err == nil && !info.Mode().IsRegular() {
		return errors.New("偏好文件不能是符号链接或特殊文件")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.CreateTemp(directory, ".Preferences-*.tmp")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	defer file.Close()
	if err = file.Chmod(0600); err != nil {
		return err
	}
	if _, err = file.Write(data); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	// Same-directory rename gives atomic replacement to concurrent readers.
	if err = os.Rename(temporary, s.path); err != nil {
		return fmt.Errorf("保存隐藏偏好：%w", err)
	}
	return nil
}

func visibilityDirectory(path string, create bool) error {
	if create {
		if err := os.MkdirAll(path, 0700); err != nil {
			return err
		}
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && !create {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("偏好目录必须是真实目录，不能是符号链接")
	}
	if create {
		return os.Chmod(path, 0700)
	}
	return nil
}
