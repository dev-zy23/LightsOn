//go:build darwin

package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const ControlSocketEnvironment = "LIGHTSON_CONTROL_SOCKET"
const controlVersion = 1

type controlRequest struct {
	Version int      `json:"version"`
	Action  string   `json:"action"`
	Paths   []string `json:"paths"`
}

type controlResponse struct {
	Version int      `json:"version"`
	Roots   []string `json:"roots"`
	Error   string   `json:"error,omitempty"`
}

// ControlServer accepts only scope-management requests from this user. It does
// not evaluate shell text, run commands, or open a TCP listener.
type ControlServer struct {
	ctx      context.Context
	cancel   context.CancelFunc
	listener *net.UnixListener
	lock     *os.File
	path     string
	identity os.FileInfo
	settings Settings
	manage   func(context.Context, string, []string) ([]string, error)
	mu       sync.Mutex
	active   *net.UnixConn
	stopOnce sync.Once
	done     chan struct{}
	closeErr error
}

// ControlSocketPath returns the normal endpoint for a workspace. Only clients
// consult LIGHTSON_CONTROL_SOCKET; a server always binds its own workspace.
func ControlSocketPath(options Options, settings Settings) (string, error) {
	base, err := workspaceBaseDirectory(options, settings)
	if err != nil {
		return "", err
	}
	directory, err := filepath.Abs(expandHome(settings.ControlDirectory))
	if err != nil {
		return "", err
	}
	if _, err = visibilityPath(directory); err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(base))
	path := filepath.Join(directory, "lightson-"+strconv.Itoa(os.Getuid()), hex.EncodeToString(digest[:])+".sock")
	if err = validateSocketPath(path); err != nil {
		return "", err
	}
	return path, nil
}

func validateSocketPath(path string) error {
	if _, err := visibilityPath(path); err != nil {
		return fmt.Errorf("控制接口路径无效：%w", err)
	}
	var address unix.RawSockaddrUnix
	if len(path) >= len(address.Path) {
		return fmt.Errorf("控制接口路径过长；请把 controlDirectory 设置为较短的本地路径（例如 /tmp）")
	}
	return nil
}

func controlSettings(settings Settings) error {
	if settings.ControlDirectory == "" || settings.ControlTimeoutSeconds <= 0 || math.IsNaN(settings.ControlTimeoutSeconds) ||
		math.IsInf(settings.ControlTimeoutSeconds, 0) || settings.CommandInputByteLimit <= 0 || settings.CommandOutputByteLimit <= 0 ||
		settings.CommandInputByteLimit == int(^uint(0)>>1) || settings.CommandOutputByteLimit == int(^uint(0)>>1) {
		return errors.New("控制接口的目录、超时和输入输出上限无效")
	}
	return nil
}

func checkControlFile(path string, mode os.FileMode, permissions os.FileMode) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	var stat unix.Stat_t
	if err = unix.Lstat(path, &stat); err != nil {
		return nil, err
	}
	if stat.Uid != uint32(os.Getuid()) || info.Mode()&os.ModeType != mode || info.Mode().Perm() != permissions {
		return nil, fmt.Errorf("控制接口位置的所有者、类型或权限不正确：%s", CleanText(path))
	}
	return info, nil
}

func StartControlServer(ctx context.Context, options Options, settings Settings, manage func(context.Context, string, []string) ([]string, error)) (*ControlServer, error) {
	if err := controlSettings(settings); err != nil {
		return nil, err
	}
	if manage == nil {
		return nil, errors.New("未提供监听目录管理服务")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := ControlSocketPath(options, settings)
	if err != nil {
		return nil, err
	}
	directory := filepath.Dir(path)
	if err = os.MkdirAll(directory, 0700); err != nil {
		return nil, err
	}
	if _, err = checkControlFile(directory, os.ModeDir, 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, fmt.Errorf("打开控制接口锁：%w", err)
	}
	fail := func(cause error) (*ControlServer, error) { lock.Close(); return nil, cause }
	if _, err = checkControlFile(lock.Name(), 0, 0600); err != nil {
		return fail(err)
	}
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fail(errors.New("这个记录目录已有开灯实例；请返回原窗口，或为另一个实例指定不同的 --data-dir"))
	}
	if _, err = os.Lstat(path); err == nil {
		stale, checkErr := checkControlFile(path, os.ModeSocket, 0600)
		if checkErr != nil {
			return fail(checkErr)
		}
		probe, probeErr := net.DialTimeout("unix", path, seconds(settings.ControlTimeoutSeconds))
		if probeErr == nil {
			probe.Close()
			return fail(errors.New("这个记录目录的开灯控制接口仍在运行"))
		}
		if !errors.Is(probeErr, unix.ECONNREFUSED) && !errors.Is(probeErr, os.ErrNotExist) {
			return fail(fmt.Errorf("无法确认旧控制接口已经停止：%w", probeErr))
		}
		current, currentErr := checkControlFile(path, os.ModeSocket, 0600)
		if currentErr != nil || !os.SameFile(stale, current) {
			return fail(errors.New("旧控制接口在检查期间发生变化，请重新打开开灯"))
		}
		if err = os.Remove(path); err != nil {
			return fail(err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fail(err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return fail(err)
	}
	listener.SetUnlinkOnClose(false)
	if err = os.Chmod(path, 0600); err != nil {
		listener.Close()
		os.Remove(path)
		return fail(err)
	}
	identity, err := checkControlFile(path, os.ModeSocket, 0600)
	if err != nil {
		listener.Close()
		return fail(err)
	}
	serverCtx, cancel := context.WithCancel(ctx)
	s := &ControlServer{ctx: serverCtx, cancel: cancel, listener: listener, lock: lock, path: path,
		identity: identity, settings: settings, manage: manage, done: make(chan struct{})}
	go s.serve()
	go func() {
		select {
		case <-serverCtx.Done():
			s.stop()
		case <-s.done:
		}
	}()
	return s, nil
}

func (s *ControlServer) SocketPath() string { return s.path }

func (s *ControlServer) serve() {
	defer func() {
		if current, err := os.Lstat(s.path); err == nil && current.Mode()&os.ModeSocket != 0 && os.SameFile(current, s.identity) {
			if err = os.Remove(s.path); err != nil {
				s.closeErr = errors.Join(s.closeErr, err)
			}
		}
		_ = unix.Flock(int(s.lock.Fd()), unix.LOCK_UN)
		s.closeErr = errors.Join(s.closeErr, s.lock.Close())
		close(s.done)
	}()
	for {
		connection, err := s.listener.AcceptUnix()
		if err != nil {
			if s.ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
				s.closeErr = err
			}
			return
		}
		s.mu.Lock()
		s.active = connection
		s.mu.Unlock()
		if s.ctx.Err() == nil {
			s.handle(connection)
		}
		connection.Close()
		s.mu.Lock()
		s.active = nil
		s.mu.Unlock()
	}
}

func controlPeer(connection *net.UnixConn) error {
	raw, err := connection.SyscallConn()
	if err != nil {
		return err
	}
	var peerErr error
	err = raw.Control(func(fd uintptr) {
		credentials, credentialErr := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		peerErr = credentialErr
		if credentialErr == nil && credentials.Uid != uint32(os.Getuid()) {
			peerErr = errors.New("控制接口只接受当前用户的连接")
		}
	})
	return errors.Join(err, peerErr)
}

func (s *ControlServer) handle(connection *net.UnixConn) {
	deadline := time.Now().Add(seconds(s.settings.ControlTimeoutSeconds))
	_ = connection.SetDeadline(deadline)
	response := controlResponse{Version: controlVersion}
	if err := controlPeer(connection); err != nil {
		response.Error = err.Error()
	} else {
		var request controlRequest
		err = readControlMessage(connection, s.settings.CommandInputByteLimit, &request)
		if err == nil && request.Version != controlVersion {
			err = errors.New("控制接口版本不兼容，请使用与开灯窗口相同的 CLI 版本")
		}
		var paths []string
		if err == nil {
			for _, path := range request.Paths {
				if _, err = visibilityPath(path); err != nil {
					break
				}
			}
		}
		if err == nil {
			paths, err = controlPaths(request.Action, request.Paths, s.settings.WatchRootLimit)
		}
		if err == nil {
			requestCtx, cancel := context.WithDeadline(s.ctx, deadline)
			response.Roots, err = s.manage(requestCtx, request.Action, paths)
			cancel()
		}
		if err != nil {
			response.Error = err.Error()
		}
	}
	data, err := controlMessage(response, s.settings.CommandOutputByteLimit)
	if err != nil {
		data, err = controlMessage(controlResponse{Version: controlVersion,
			Error: "设置请求可能已处理，但返回结果超过容量上限；请在开灯窗口核对监听目录。"}, s.settings.CommandOutputByteLimit)
	}
	if err == nil {
		_, _ = connection.Write(data)
	}
}

func (s *ControlServer) stop() {
	s.stopOnce.Do(func() {
		s.cancel()
		s.listener.Close()
		s.mu.Lock()
		connection := s.active
		s.mu.Unlock()
		if connection != nil {
			connection.Close()
		}
	})
}

func (s *ControlServer) Close() error {
	s.stop()
	timer := time.NewTimer(seconds(s.settings.ControlTimeoutSeconds))
	defer timer.Stop()
	select {
	case <-s.done:
		return s.closeErr
	case <-timer.C:
		return errors.New("控制接口仍在等待目录操作结束")
	}
}

func controlMessage(value any, limit int) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	if len(data) > limit {
		return nil, errors.New("控制接口消息超过容量上限")
	}
	return data, nil
}

func readControlMessage(reader io.Reader, limit int, value any) error {
	data, err := bufio.NewReader(io.LimitReader(reader, int64(limit)+1)).ReadBytes('\n')
	if len(data) > limit {
		return errors.New("控制接口消息超过容量上限")
	}
	if err != nil {
		return fmt.Errorf("控制接口消息不完整：%w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(value); err != nil {
		return fmt.Errorf("控制接口 JSON 无效：%w", err)
	}
	if err = decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("控制接口 JSON 后包含多余内容")
	}
	return nil
}

func controlPaths(action string, paths []string, limit int) ([]string, error) {
	if action != "add" && action != "remove" && action != "roots" {
		return nil, errors.New("控制接口只支持 add、remove 和 roots")
	}
	if action == "roots" {
		if len(paths) != 0 {
			return nil, errors.New("roots 不接收目录路径")
		}
		return nil, nil
	}
	if len(paths) == 0 || len(paths) > limit {
		return nil, fmt.Errorf("%s 需要 1 至 %d 个目录路径", action, limit)
	}
	for _, path := range paths {
		if path == "" {
			return nil, errors.New("目录路径不能为空；当前目录请使用 .")
		}
	}
	if action == "add" {
		return NormalizeRoots(paths)
	}
	result := make([]string, 0, len(paths))
	seen := make(map[string]bool)
	for _, path := range paths {
		absolute, err := filepath.Abs(expandHome(path))
		if err != nil {
			return nil, err
		}
		absolute, err = visibilityPath(absolute)
		if err != nil {
			return nil, err
		}
		if resolved, resolveErr := filepath.EvalSymlinks(absolute); resolveErr == nil {
			absolute = resolved
		}
		if !seen[absolute] {
			seen[absolute] = true
			result = append(result, absolute)
		}
	}
	return result, nil
}

func RunControlCommand(ctx context.Context, options Options, settings Settings, out io.Writer) error {
	if err := controlSettings(settings); err != nil {
		return err
	}
	paths, err := controlPaths(options.Mode, options.Roots, settings.WatchRootLimit)
	if err != nil {
		return err
	}
	path := ""
	if options.DataDirectory == "" {
		path = os.Getenv(ControlSocketEnvironment)
	}
	if path == "" {
		path, err = ControlSocketPath(options, settings)
		if err != nil {
			return err
		}
	}
	if err = validateSocketPath(path); err != nil {
		return err
	}
	if _, err = checkControlFile(filepath.Dir(path), os.ModeDir, 0700); err != nil {
		return fmt.Errorf("没有找到此会话的开灯控制接口，请先打开开灯：%s", CleanText(err.Error()))
	}
	if _, err = checkControlFile(path, os.ModeSocket, 0600); err != nil {
		return fmt.Errorf("此会话的开灯控制接口不可用，请返回开灯窗口：%s", CleanText(err.Error()))
	}
	request, err := controlMessage(controlRequest{Version: controlVersion, Action: options.Mode, Paths: paths}, settings.CommandInputByteLimit)
	if err != nil {
		return err
	}
	requestCtx, cancel := context.WithTimeout(ctx, seconds(settings.ControlTimeoutSeconds))
	defer cancel()
	dialer := net.Dialer{}
	connection, err := dialer.DialContext(requestCtx, "unix", path)
	if err != nil {
		return fmt.Errorf("无法连接此会话的开灯，请确认原窗口仍在运行：%s", CleanText(err.Error()))
	}
	defer connection.Close()
	stopCancellation := context.AfterFunc(requestCtx, func() { connection.Close() })
	defer stopCancellation()
	deadline, _ := requestCtx.Deadline()
	_ = connection.SetDeadline(deadline)
	if err = controlPeer(connection.(*net.UnixConn)); err != nil {
		return err
	}
	if _, err = connection.Write(request); err != nil {
		return fmt.Errorf("发送设置请求失败：%w", err)
	}
	var response controlResponse
	if err = readControlMessage(connection, settings.CommandOutputByteLimit, &response); err != nil {
		return fmt.Errorf("未取得设置结果，操作可能仍在进行；请用 lightson roots 或返回开灯窗口确认：%s", CleanText(err.Error()))
	}
	if response.Version != controlVersion {
		return errors.New("控制接口版本不兼容，请使用与开灯窗口相同的 CLI 版本")
	}
	if len(response.Roots) > settings.WatchRootLimit {
		return errors.New("控制接口返回的监听目录超过上限")
	}
	for _, root := range response.Roots {
		if _, err = visibilityPath(root); err != nil {
			return fmt.Errorf("控制接口返回了无效目录：%w", err)
		}
	}
	if options.JSON {
		data, encodeErr := controlMessage(response, settings.CommandOutputByteLimit)
		if encodeErr != nil {
			return encodeErr
		}
		if _, err = out.Write(data); err != nil {
			return err
		}
	} else if response.Error == "" || response.Roots != nil {
		var text bytes.Buffer
		fmt.Fprintf(&text, "监听目录（%d 个）：\n", len(response.Roots))
		for _, root := range response.Roots {
			fmt.Fprintln(&text, CleanText(root))
		}
		if text.Len() > settings.CommandOutputByteLimit {
			return errors.New("返回的监听目录超过显示上限，请在开灯窗口查看")
		}
		if _, err = out.Write(text.Bytes()); err != nil {
			return err
		}
	}
	if response.Error != "" {
		return errors.New(CleanText(response.Error))
	}
	return nil
}
