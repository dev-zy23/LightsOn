package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
)

func runInteractive(ctx context.Context, cancel context.CancelFunc, options Options, settings Settings) error {
	updates := make(chan WatchUpdate, settings.ScanBatchDirectories)
	metrics := make(chan MetricsSnapshot, 1)
	requests := make(chan PerformanceRequest, 1)
	workspace, workspaceErr := OpenWorkspace(options, settings)
	roots := slices.Clone(options.Roots)
	if options.Mode == "watch" && len(roots) == 0 && workspace != nil {
		roots = workspace.Roots()
	}
	warning := ""
	if workspaceErr != nil {
		warning = "监听设置不可用或未保存：" + workspaceErr.Error()
	}
	base, err := workspaceBaseDirectory(options, settings)
	if err != nil {
		return err
	}
	visibility, err := OpenVisibilityStore(filepath.Join(base, VisibilityPreferencesFilename), VisibilityLimits{
		RuleLimit: settings.VisibilityRuleLimit, ByteLimit: settings.PreferenceByteLimit,
	})
	if err != nil {
		warning += " 隐藏设置不可用：" + err.Error()
	}
	emit := func(update WatchUpdate) {
		select {
		case updates <- update:
		case <-ctx.Done():
		}
	}
	socket, err := ControlSocketPath(options, settings)
	if err != nil {
		return err
	}
	watchSettings := settings
	watchSettings.TraversalExcludedPaths = append(slices.Clone(settings.TraversalExcludedPaths), filepath.Dir(socket))
	session := NewWatchSession(ctx, options, watchSettings, emit)
	restored := make(chan struct{})
	mutations := make(chan struct{}, 1)
	// Both the settings UI and actual CLI subcommands use this same backend.
	// It must not wait for the UI thread, which may be lending the TTY to a shell.
	manage := func(requestCtx context.Context, action string, paths []string) ([]string, error) {
		select {
		case <-restored:
		case <-requestCtx.Done():
			return session.Roots(), requestCtx.Err()
		case <-ctx.Done():
			return session.Roots(), ctx.Err()
		}
		select {
		case mutations <- struct{}{}:
			defer func() { <-mutations }()
		case <-requestCtx.Done():
			return session.Roots(), requestCtx.Err()
		case <-ctx.Done():
			return session.Roots(), ctx.Err()
		}
		next := session.Roots()
		switch action {
		case "roots":
			return next, nil
		case "add":
			added, err := NormalizeRoots(paths)
			if err != nil {
				return next, err
			}
			next = append(next, added...)
		case "remove":
			for _, path := range paths {
				if resolved, err := filepath.EvalSymlinks(path); err == nil {
					path = resolved
				}
				if !slices.Contains(next, path) {
					return session.Roots(), fmt.Errorf("此目录未单独监听：%s；lightson roots 可查看设置", path)
				}
				next = slices.DeleteFunc(next, func(existing string) bool { return existing == path })
			}
		default:
			return next, fmt.Errorf("不支持的监听操作：%s", action)
		}
		actual, applyErr := session.ApplyRoots(requestCtx, next)
		if visibility != nil && ctx.Err() == nil {
			applyErr = errors.Join(applyErr, importScopeVisibility(visibility, options, settings, next))
		}
		if workspace == nil {
			return actual, errors.Join(applyErr, fmt.Errorf("当前监听选择无法保存：%w", workspaceErr))
		}
		if saveErr := workspace.SaveRoots(actual); saveErr != nil {
			return actual, errors.Join(applyErr, fmt.Errorf("当前监听选择未保存：%w", saveErr))
		}
		return actual, applyErr
	}
	control, err := StartControlServer(ctx, options, settings, manage)
	if err != nil {
		return errors.Join(err, session.Close())
	}
	var workers sync.WaitGroup
	startMetricWorker(ctx, settings, len(roots) == 0, metrics, requests, &workers)
	workers.Add(1)
	go func() {
		defer workers.Done()
		defer close(restored)
		actual, restoreErr := session.RestoreRoots(ctx, roots)
		if visibility != nil && ctx.Err() == nil {
			if err := importScopeVisibility(visibility, options, settings, roots); err != nil {
				emit(WatchUpdate{Notice: "旧隐藏规则未迁移：" + err.Error()})
			} else {
				emit(WatchUpdate{Roots: actual, RootsChanged: true})
			}
		}
		if workspace != nil && options.Mode == "watch" && (restoreErr == nil || len(actual) > 0) && ctx.Err() == nil {
			if err := workspace.SaveRoots(actual); err != nil {
				emit(WatchUpdate{Notice: "监听目录已应用，但设置未保存：" + err.Error()})
			}
		}
	}()
	err = RunUI(ctx, UIOptions{Roots: roots, Settings: settings, Version: Version(), NoColor: options.NoColor, ASCII: options.ASCII,
		Visibility: visibility, VisibilityError: warning, ManageRoots: manage, ControlSocket: control.SocketPath()}, updates, metrics, requests, cancel)
	cancel()
	workers.Wait()
	return errors.Join(err, control.Close(), session.Close())
}

func importScopeVisibility(store *VisibilityStore, options Options, settings Settings, roots []string) error {
	if len(roots) == 0 {
		return nil
	}
	var paths []string
	groups := [][]string{roots}
	for _, root := range roots {
		groups = append(groups, []string{root})
	}
	for _, group := range groups {
		options.Roots = group
		directory, err := StateDirectory(options, settings)
		if err != nil {
			return err
		}
		paths = append(paths, filepath.Join(directory, VisibilityPreferencesFilename))
	}
	return store.importLegacy(paths)
}
