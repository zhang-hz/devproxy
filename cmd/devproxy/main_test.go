package main

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func captureOutput(t *testing.T, fn func() int) (int, string, string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = outW, errW
	code := fn()
	_ = outW.Close()
	_ = errW.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	out, _ := io.ReadAll(outR)
	errOut, _ := io.ReadAll(errR)
	_ = outR.Close()
	_ = errR.Close()
	return code, string(out), string(errOut)
}

const validConfig = `
file_listen = "127.0.0.1:18080"
registry_listen = "127.0.0.1:18081"
registry_public_url = "https://ghcr.example.com"

[[tokens]]
name = "main"
secret = "dp-00000000000000000000000000000000"

[[rules]]
name = "raw"
host = "raw.githubusercontent.com"
path = "/**"
`

func writeTempConfig(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestVersion(t *testing.T) {
	code, out, _ := captureOutput(t, func() int { return dispatch([]string{"version"}) })
	if code != 0 || !strings.Contains(out, "devproxy") {
		t.Fatalf("version = %d %q", code, out)
	}
}

func TestUnknownCommand(t *testing.T) {
	code, _, stderr := captureOutput(t, func() int { return dispatch([]string{"nope"}) })
	if code != 2 || !strings.Contains(stderr, "usage") {
		t.Fatalf("unknown = %d %q", code, stderr)
	}
}

func TestNoArgs(t *testing.T) {
	code, _, stderr := captureOutput(t, func() int { return dispatch(nil) })
	if code != 2 || !strings.Contains(stderr, "usage") {
		t.Fatalf("no args = %d %q", code, stderr)
	}
}

func TestCheck(t *testing.T) {
	path := writeTempConfig(t, validConfig)
	code, out, stderr := captureOutput(t, func() int {
		return dispatch([]string{"check", "-config", path})
	})
	if code != 0 || !strings.Contains(out, "config OK") || strings.Contains(out, "secret") || strings.Contains(stderr, "error") {
		t.Fatalf("check = %d out=%q err=%q", code, out, stderr)
	}
}

func TestCheckInvalid(t *testing.T) {
	path := writeTempConfig(t, strings.Replace(validConfig, "registry_public_url = \"https://ghcr.example.com\"", "", 1))
	code, _, stderr := captureOutput(t, func() int {
		return dispatch([]string{"check", "-config", path})
	})
	if code != 2 || !strings.Contains(stderr, "config error") {
		t.Fatalf("invalid check = %d %q", code, stderr)
	}
}

func TestToken(t *testing.T) {
	code, out, stderr := captureOutput(t, func() int {
		return dispatch([]string{"token", "-name", "laptop"})
	})
	if code != 0 {
		t.Fatalf("token code = %d err=%q", code, stderr)
	}
	if !strings.Contains(out, "[[tokens]]") || !strings.Contains(out, `name = "laptop"`) {
		t.Fatalf("token output = %q", out)
	}
	if !regexp.MustCompile(`secret = "dp-[0-9a-f]{32}"`).MatchString(out) {
		t.Fatalf("secret format = %q", out)
	}
}

func TestTokenInvalidName(t *testing.T) {
	code, _, stderr := captureOutput(t, func() int {
		return dispatch([]string{"token", "-name", "bad name"})
	})
	if code != 2 || !strings.Contains(stderr, "invalid token name") {
		t.Fatalf("invalid name = %d %q", code, stderr)
	}
}

func TestDynamicDoer(t *testing.T) {
	d := &dynamicDoer{}
	if _, err := d.Do(nil); err == nil {
		t.Fatal("empty dynamic doer succeeded")
	}
}
