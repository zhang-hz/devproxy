package main

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func freeAddr(t *testing.T) string {
	t.Helper()
	for i := 0; i < 20; i++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		ln.Close()
		return addr
	}
	t.Fatal("no free address")
	return ""
}

func buildBinary(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "devproxy")
	build := exec.Command("go", "build", "-trimpath", "-o", bin, "./cmd/devproxy")
	build.Dir = root
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build failed: %v\n%s", err, out)
	}
	return bin
}

func waitStatus(t *testing.T, client *http.Client, url string, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == want {
				return
			}
			last = resp.Status
		} else {
			last = err.Error()
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%s did not reach %d: %s", url, want, last)
}

func getStatus(t *testing.T, client *http.Client, url string) int {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

func TestProcessLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("process-level test skipped in short mode")
	}
	bin := buildBinary(t)

	var fileAddr, registryAddr string
	for i := 0; i < 20; i++ {
		fileAddr = freeAddr(t)
		registryAddr = freeAddr(t)
		if fileAddr != registryAddr {
			break
		}
	}
	token := "dp-33333333333333333333333333333333"
	common := fmt.Sprintf(`
file_listen = %q
registry_listen = %q
registry_public_url = "https://ghcr.example.com"

[[rules]]
name = "ghcr"
host = "ghcr.io"
path = "/v2/**"

[[rules]]
name = "raw"
host = "raw.githubusercontent.com"
path = "/**"
`, fileAddr, registryAddr)
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	withToken := common + fmt.Sprintf(`
[[tokens]]
name = "main"
secret = %q
`, token)
	if err := os.WriteFile(cfgPath, []byte(withToken), 0o600); err != nil {
		t.Fatal(err)
	}
	withoutToken := common
	if err := os.WriteFile(cfgPath+".notoken", []byte(withoutToken), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr lockedBuffer
	proc := exec.Command(bin, "run", "-config", cfgPath)
	proc.Stdout = &stdout
	proc.Stderr = &stderr
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if proc.ProcessState == nil {
			_ = proc.Process.Kill()
			_, _ = proc.Process.Wait()
		}
		if t.Failed() {
			t.Logf("process stdout:\n%s\nprocess stderr:\n%s", stdout.String(), stderr.String())
		}
	}()

	client := &http.Client{Timeout: time.Second}
	fileHealth := "http://" + fileAddr + "/healthz"
	registryPing := "http://" + registryAddr + "/v2/"
	waitStatus(t, client, fileHealth, http.StatusOK)
	waitStatus(t, client, registryPing, http.StatusOK)

	if got := getStatus(t, client, "http://"+fileAddr+"/v2/"); got != http.StatusNotFound {
		t.Fatalf("file entry /v2/ = %d", got)
	}
	if got := getStatus(t, client, "http://"+registryAddr+"/"+token+"/https://raw.githubusercontent.com/"); got != http.StatusNotFound {
		t.Fatalf("registry entry file path = %d", got)
	}
	if got := getStatus(t, client, "http://"+fileAddr+"/bad/https://raw.githubusercontent.com/"); got != http.StatusUnauthorized {
		t.Fatalf("bad token = %d", got)
	}
	ghcrPath := "http://" + fileAddr + "/" + token + "/https://ghcr.io/v2/"
	if got := getStatus(t, client, ghcrPath); got != http.StatusForbidden {
		t.Fatalf("file ghcr block = %d", got)
	}

	if err := os.WriteFile(cfgPath, []byte(withoutToken), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := proc.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, client, ghcrPath, http.StatusUnauthorized)
	registryPath := "http://" + registryAddr + "/v2/" + token + "/owner/image/manifests/latest"
	waitStatus(t, client, registryPath, http.StatusUnauthorized)

	if err := proc.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- proc.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("graceful shutdown failed: %v\n%s", err, stderr.String())
		}
	case <-time.After(15 * time.Second):
		_ = proc.Process.Kill()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		t.Fatalf("process did not exit after SIGTERM\n%s", stderr.String())
	}
}

func TestProcessInvalidConfig(t *testing.T) {
	if testing.Short() {
		t.Skip("process-level test skipped in short mode")
	}
	bin := buildBinary(t)
	cfg := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfg, []byte("file_listen = \"127.0.0.1:8080\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(bin, "run", "-config", cfg).CombinedOutput()
	if err == nil {
		t.Fatalf("invalid config started: %s", out)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
		t.Fatalf("exit error = %v, output=%s", err, out)
	}
	if !strings.Contains(string(out), "config error") {
		t.Fatalf("missing config error: %s", out)
	}
}

func TestProcessPortConflict(t *testing.T) {
	if testing.Short() {
		t.Skip("process-level test skipped in short mode")
	}
	bin := buildBinary(t)
	fileAddr := freeAddr(t)
	registryAddr := freeAddr(t)
	ln, err := net.Listen("tcp", fileAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cfg := filepath.Join(t.TempDir(), "config.toml")
	text := fmt.Sprintf(`
file_listen = %q
registry_listen = %q
registry_public_url = "https://ghcr.example.com"
`, fileAddr, registryAddr)
	if err := os.WriteFile(cfg, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(bin, "run", "-config", cfg).CombinedOutput()
	if err == nil {
		t.Fatalf("process started despite occupied port: %s", out)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
		t.Fatalf("exit error = %v, output=%s", err, out)
	}
	if !strings.Contains(string(out), "file listener failed") {
		t.Fatalf("missing bind error: %s", out)
	}
}

func waitFileContains(t *testing.T, path, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(path)
		if strings.Contains(string(data), want) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	data, _ := os.ReadFile(path)
	t.Fatalf("log did not contain %q:\n%s", want, data)
}

func TestProcessInvalidReloadKeepsOld(t *testing.T) {
	if testing.Short() {
		t.Skip("process-level test skipped in short mode")
	}
	bin := buildBinary(t)
	fileAddr := freeAddr(t)
	registryAddr := freeAddr(t)
	token := "dp-44444444444444444444444444444444"
	valid := fmt.Sprintf(`
file_listen = %q
registry_listen = %q
registry_public_url = "https://ghcr.example.com"

[[tokens]]
name = "main"
secret = %q
`, fileAddr, registryAddr, token)
	cfg := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfg, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "process.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	proc := exec.Command(bin, "run", "-config", cfg)
	proc.Stdout = logFile
	proc.Stderr = logFile
	if err := proc.Start(); err != nil {
		logFile.Close()
		t.Fatal(err)
	}
	defer func() {
		if proc.ProcessState == nil {
			_ = proc.Process.Kill()
			_, _ = proc.Process.Wait()
		}
		logFile.Close()
		if t.Failed() {
			data, _ := os.ReadFile(logPath)
			t.Logf("process log:\n%s", data)
		}
	}()
	client := &http.Client{Timeout: time.Second}
	waitStatus(t, client, "http://"+fileAddr+"/healthz", http.StatusOK)
	target := "http://" + fileAddr + "/" + token + "/https://ghcr.io/v2/"
	if got := getStatus(t, client, target); got != http.StatusForbidden {
		t.Fatalf("before reload = %d", got)
	}

	invalid := fmt.Sprintf("file_listen = %q\nregistry_listen = %q\n", fileAddr, registryAddr)
	if err := os.WriteFile(cfg, []byte(invalid), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := proc.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	waitFileContains(t, logPath, "config reload failed")
	if got := getStatus(t, client, target); got != http.StatusForbidden {
		t.Fatalf("old config not preserved = %d", got)
	}
	if err := proc.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := proc.Wait(); err != nil {
		t.Fatalf("shutdown = %v", err)
	}
}
