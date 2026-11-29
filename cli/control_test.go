//go:build darwin && cgo

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func controlFixture(t *testing.T) (Options, Settings) {
	t.Helper()
	settings := watchSettings(t)
	// macOS's Unix socket path limit includes the whole endpoint. Keep the
	// test's private parent short instead of using the long macOS TempDir path.
	directory, err := os.MkdirTemp("/tmp", "lc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(directory) })
	settings.ControlDirectory = directory
	settings.ControlTimeoutSeconds = 1
	return Options{DataDirectory: watchFixture(t)}, settings
}

func testControlServer(t *testing.T, options Options, settings Settings, manage func(context.Context, string, []string) ([]string, error)) *ControlServer {
	t.Helper()
	server, err := StartControlServer(context.Background(), options, settings, manage)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
	})
	return server
}

func TestControlCommandsUseLiveSessionAndKeepFiles(t *testing.T) {
	options, settings := controlFixture(t)
	var mu sync.Mutex
	var roots []string
	manage := func(_ context.Context, action string, paths []string) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		switch action {
		case "add":
			roots = append(roots, paths...)
		case "remove":
			roots = slices.DeleteFunc(roots, func(root string) bool { return slices.Contains(paths, root) })
		}
		return slices.Clone(roots), nil
	}
	server := testControlServer(t, options, settings, manage)
	if _, err := checkControlFile(server.SocketPath(), os.ModeSocket, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := checkControlFile(filepath.Dir(server.SocketPath()), os.ModeDir, 0700); err != nil {
		t.Fatal(err)
	}
	working := watchFixture(t)
	directory := filepath.Join(working, "folder with spaces")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(working)
	t.Setenv(ControlSocketEnvironment, server.SocketPath())
	var output bytes.Buffer
	if err := RunControlCommand(context.Background(), Options{Mode: "add", Roots: []string{"folder with spaces"}}, settings, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), directory) {
		t.Fatalf("client did not return canonical selected path: %s", output.String())
	}
	if _, err := os.Stat(directory); err != nil {
		t.Fatal("adding a watch unexpectedly changed the directory")
	}
	if err := os.Remove(directory); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := RunControlCommand(context.Background(), Options{Mode: "remove", Roots: []string{directory}}, settings, &output); err != nil {
		t.Fatal("removing an unavailable path should still work:", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(roots) != 0 {
		t.Fatalf("not removed from live scope: %v", roots)
	}
}

func TestControlExplicitDataDirectoryOverridesInheritedEndpoint(t *testing.T) {
	a, settings := controlFixture(t)
	b := Options{DataDirectory: watchFixture(t)}
	rootA, rootB := watchFixture(t), watchFixture(t)
	serverA := testControlServer(t, a, settings, func(context.Context, string, []string) ([]string, error) { return []string{rootA}, nil })
	_ = testControlServer(t, b, settings, func(context.Context, string, []string) ([]string, error) { return []string{rootB}, nil })
	t.Setenv(ControlSocketEnvironment, serverA.SocketPath())
	b.Mode = "roots"
	var output bytes.Buffer
	if err := RunControlCommand(context.Background(), b, settings, &output); err != nil || !strings.Contains(output.String(), rootB) || strings.Contains(output.String(), rootA) {
		t.Fatalf("explicit workspace incorrectly targeted inherited session: %s %v", output.String(), err)
	}
	output.Reset()
	if err := RunControlCommand(context.Background(), Options{Mode: "roots", JSON: true}, settings, &output); err != nil {
		t.Fatal(err)
	}
	var response controlResponse
	if err := json.Unmarshal(output.Bytes(), &response); err != nil || !slices.Equal(response.Roots, []string{rootA}) {
		t.Fatalf("inherited live session not used: %s %v", output.String(), err)
	}
}

func TestControlActiveOwnerAndStaleSocketSafety(t *testing.T) {
	options, settings := controlFixture(t)
	manage := func(context.Context, string, []string) ([]string, error) { return []string{}, nil }
	server := testControlServer(t, options, settings, manage)
	if other, err := StartControlServer(context.Background(), options, settings, manage); err == nil {
		other.Close()
		t.Fatal("second instance acquired active owner lock")
	}
	var output bytes.Buffer
	options.Mode = "roots"
	if err := RunControlCommand(context.Background(), options, settings, &output); err != nil {
		t.Fatal("active endpoint damaged by second instance:", err)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	path := server.SocketPath()
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: path})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err = os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	listener.Close()
	_ = testControlServer(t, options, settings, manage)
}

func TestControlRefusesUnrelatedFilesAndUnsafePrivateDirectory(t *testing.T) {
	manage := func(context.Context, string, []string) ([]string, error) { return nil, nil }
	for _, symlink := range []bool{false, true} {
		options, settings := controlFixture(t)
		path, err := ControlSocketPath(options, settings)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		target := path
		if symlink {
			target = filepath.Join(t.TempDir(), "unrelated")
		}
		if err = os.WriteFile(target, []byte("keep this file"), 0600); err != nil {
			t.Fatal(err)
		}
		if symlink {
			if err = os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}
		if server, startErr := StartControlServer(context.Background(), options, settings, manage); startErr == nil {
			server.Close()
			t.Fatal("overwrote a non-socket endpoint")
		}
		data, err := os.ReadFile(target)
		if err != nil || string(data) != "keep this file" {
			t.Fatalf("unrelated file changed: %s %v", data, err)
		}
	}
	options, settings := controlFixture(t)
	path, err := ControlSocketPath(options, settings)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if server, startErr := StartControlServer(context.Background(), options, settings, manage); startErr == nil {
		server.Close()
		t.Fatal("accepted non-private directory")
	}
	info, _ := os.Stat(filepath.Dir(path))
	if info.Mode().Perm() != 0755 {
		t.Fatal("changed unrelated directory permissions")
	}
}

func TestControlProtocolRejectsUnsupportedAndOversizedRequests(t *testing.T) {
	options, settings := controlFixture(t)
	settings.CommandInputByteLimit = 128
	settings.CommandOutputByteLimit = 1024
	calls := 0
	server := testControlServer(t, options, settings, func(context.Context, string, []string) ([]string, error) { calls++; return nil, nil })
	for _, request := range []string{
		`{"version":1,"action":"ls","paths":[]}`,
		`{"version":2,"action":"roots","paths":[]}`,
		`{"version":1,"action":"roots","paths":[],"extra":true}`,
		`{"version":1,"action":"remove","paths":["relative"]}`,
		`{"version":1,"action":"roots","paths":[]} {}`,
		strings.Repeat("x", settings.CommandInputByteLimit+1),
	} {
		connection, err := net.Dial("unix", server.SocketPath())
		if err != nil {
			t.Fatal(err)
		}
		_ = connection.SetDeadline(time.Now().Add(time.Second))
		if _, err = connection.Write([]byte(request + "\n")); err != nil {
			t.Fatal(err)
		}
		var response controlResponse
		if err = readControlMessage(connection, settings.CommandOutputByteLimit, &response); err != nil || response.Error == "" {
			t.Fatalf("invalid request not rejected: %s => %+v %v", request, response, err)
		}
		connection.Close()
	}
	if calls != 0 {
		t.Fatal("invalid request reached scope manager")
	}
}

func TestControlPartialWarningReturnsActualRootsAndClosePreservesReplacement(t *testing.T) {
	options, settings := controlFixture(t)
	root := watchFixture(t)
	server := testControlServer(t, options, settings, func(context.Context, string, []string) ([]string, error) {
		return []string{root}, errors.New("selected disk is offline")
	})
	options.Mode = "roots"
	var output bytes.Buffer
	err := RunControlCommand(context.Background(), options, settings, &output)
	if err == nil || !strings.Contains(err.Error(), "offline") || !strings.Contains(output.String(), root) {
		t.Fatalf("partial state not returned with warning: %s %v", output.String(), err)
	}
	if err = os.Remove(server.SocketPath()); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(server.SocketPath(), []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = server.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(server.SocketPath())
	if err != nil || string(data) != "replacement" {
		t.Fatalf("cleanup removed replacement: %q %v", data, err)
	}
}

func TestControlCancellationAndSocketPathLimits(t *testing.T) {
	options, settings := controlFixture(t)
	server := testControlServer(t, options, settings, func(ctx context.Context, _ string, _ []string) ([]string, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	options.Mode = "roots"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	var output bytes.Buffer
	started := time.Now()
	if err := RunControlCommand(ctx, options, settings, &output); err == nil || time.Since(started) > time.Second {
		t.Fatalf("client did not honor cancellation: %v", err)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	settings.ControlDirectory = "/" + strings.Repeat("x", 120)
	if _, err := ControlSocketPath(options, settings); err == nil {
		t.Fatal("socket path limit ignored")
	}
}
