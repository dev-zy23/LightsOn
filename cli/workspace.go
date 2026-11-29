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
	"sync"
	"syscall"
)

const WorkspaceFilename = "Workspace.json"
const workspaceVersion = 1

type workspacePreferences struct {
	Version int      `json:"version"`
	Roots   []string `json:"roots"`
}

// WorkspaceStore remembers the chosen locations, not their contents. Saving a
// selection never changes, creates or deletes a watched directory.
type WorkspaceStore struct {
	writeMu sync.Mutex
	mu      sync.RWMutex
	base    string
	limits  Settings
	roots   []string
}

func workspaceBaseDirectory(options Options, settings Settings) (string, error) {
	options.Roots = nil
	path, err := StateDirectory(options, settings)
	if err != nil {
		return "", err
	}
	base := filepath.Dir(path)
	// Resolve the existing ancestor even when the final state directory has not
	// been created. All per-root watchers exclude this same canonical base.
	for ancestor := base; ; ancestor = filepath.Dir(ancestor) {
		resolved, resolveErr := filepath.EvalSymlinks(ancestor)
		if resolveErr == nil {
			relative, relativeErr := filepath.Rel(ancestor, base)
			if relativeErr != nil {
				return "", relativeErr
			}
			return filepath.Join(resolved, relative), nil
		}
		if !errors.Is(resolveErr, os.ErrNotExist) || filepath.Dir(ancestor) == ancestor {
			return "", resolveErr
		}
	}
}

func OpenWorkspace(options Options, settings Settings) (*WorkspaceStore, error) {
	if settings.WatchRootLimit <= 0 || settings.PreferenceByteLimit <= 0 || settings.PreferenceByteLimit == int(^uint(0)>>1) {
		return nil, errors.New("监听目录数量和设置容量上限必须为有效正数")
	}
	base, err := workspaceBaseDirectory(options, settings)
	if err != nil {
		return nil, err
	}
	store := &WorkspaceStore{base: base, limits: settings, roots: []string{}}
	file, err := os.OpenFile(filepath.Join(base, WorkspaceFilename), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取监听设置：%w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > int64(settings.PreferenceByteLimit) {
		return nil, fmt.Errorf("监听设置必须是普通文件，且不超过 %d 字节", settings.PreferenceByteLimit)
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(settings.PreferenceByteLimit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > settings.PreferenceByteLimit {
		return nil, errors.New("监听设置文件超过容量上限")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var state *workspacePreferences
	if err = decoder.Decode(&state); err != nil {
		return nil, fmt.Errorf("监听设置 JSON 无效：%w", err)
	}
	if state == nil {
		return nil, errors.New("监听设置 JSON 必须是对象")
	}
	if err = decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("监听设置 JSON 后包含多余内容")
	}
	if state.Version != workspaceVersion {
		return nil, fmt.Errorf("不支持的监听设置版本：%d", state.Version)
	}
	store.roots, err = validateWorkspaceRoots(state.Roots, settings.WatchRootLimit)
	if err != nil {
		return nil, err
	}
	return store, nil
}

func (s *WorkspaceStore) BaseDirectory() string { return s.base }
func (s *WorkspaceStore) PreferencesPath() string {
	return filepath.Join(s.base, VisibilityPreferencesFilename)
}
func (s *WorkspaceStore) Roots() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.roots)
}

// SaveRoots accepts canonical absolute paths, including unavailable saved disks.
// Existence and permission checks belong to WatchSession so old offline choices
// can still be shown and removed after restarting the application.
func (s *WorkspaceStore) SaveRoots(paths []string) error {
	roots, err := validateWorkspaceRoots(paths, s.limits.WatchRootLimit)
	if err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.RLock()
	same := slices.Equal(s.roots, roots)
	s.mu.RUnlock()
	if same {
		return nil
	}
	data, err := json.MarshalIndent(workspacePreferences{Version: workspaceVersion, Roots: roots}, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > s.limits.PreferenceByteLimit {
		return fmt.Errorf("监听设置超过容量上限（%d 字节）", s.limits.PreferenceByteLimit)
	}
	if err = os.MkdirAll(s.base, 0700); err != nil {
		return err
	}
	if err = visibilityDirectory(s.base, false); err != nil {
		return err
	}
	path := filepath.Join(s.base, WorkspaceFilename)
	if info, statErr := os.Lstat(path); statErr == nil && !info.Mode().IsRegular() {
		return errors.New("监听设置不能是符号链接或特殊文件")
	} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	file, err := os.CreateTemp(s.base, ".Workspace-*.tmp")
	if err != nil {
		return err
	}
	defer file.Close()
	defer os.Remove(file.Name())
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
	if err = os.Rename(file.Name(), path); err != nil {
		return fmt.Errorf("保存监听设置：%w", err)
	}
	s.mu.Lock()
	s.roots = roots
	s.mu.Unlock()
	return nil
}

func validateWorkspaceRoots(paths []string, limit int) ([]string, error) {
	roots := make([]string, 0, len(paths))
	seen := make(map[string]bool)
	for _, path := range paths {
		path, err := visibilityPath(path)
		if err != nil {
			return nil, fmt.Errorf("监听目录设置无效：%w", err)
		}
		if !seen[path] {
			seen[path] = true
			roots = append(roots, path)
		}
	}
	if len(roots) > limit {
		return nil, fmt.Errorf("监听目录超过上限（%d 个）", limit)
	}
	return roots, nil
}
