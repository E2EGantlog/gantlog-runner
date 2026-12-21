package config

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestSaveAndLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.toml")
	in := &Config{URL: "https://app.gantlog.com", Tenant: "nortia", Token: "grn_abc\"x", ID: "1", Name: "mac de Ana",
		Executor: "shell", Tags: []string{"linux", "docker"}, RunUntagged: false, Concurrency: 2, Shell: "bash"}
	if err := Save(path, in); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		info, _ := os.Stat(path)
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("mode %o", info.Mode().Perm())
		}
	}
	out, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("got %+v want %+v", out, in)
	}
	if err := out.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestLoadRejectsReadableByOthers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip()
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	os.WriteFile(path, []byte("[runner]\ntoken = \"grn_x\"\n"), 0o644)
	if _, err := Load(path); err == nil {
		t.Fatal("expected an error")
	}
}

func TestValidate(t *testing.T) {
	c := &Config{URL: "http://gantlog.com", Tenant: "x", Token: "grn_x", Executor: "shell", Concurrency: 1}
	if c.Validate() == nil {
		t.Fatal("plain http must be rejected")
	}
	c.URL = "http://localhost:8080"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Executor = "kubernetes"
	if c.Validate() == nil {
		t.Fatal("unknown executor")
	}
}
