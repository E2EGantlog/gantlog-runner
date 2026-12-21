// Package config lee y escribe config.toml del runner: un subconjunto pequeño de TOML (claves de texto, números,
// verdadero/falso y listas de texto en una tabla [runner]), sin dependencias. El archivo guarda el token del runner y
// se escribe siempre con permisos 0600.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// Config es lo que guarda «gantlog-runner register».
type Config struct {
	URL         string   // https://app.gantlog.com
	Tenant      string   // slug de la empresa
	Token       string   // grn_…
	ID          string   // id del runner en Gantlog
	Name        string   // nombre que se ve en Gantlog
	Executor    string   // docker o shell
	Tags        []string // etiquetas
	RunUntagged bool     // toma trabajos sin etiquetas
	Concurrency int      // trabajos a la vez (1-16)
	DockerImage string   // imagen por defecto para trabajos sin image
	WorkDir     string   // carpeta de trabajo (clones)
	Shell       string   // shell del ejecutor shell: bash, sh o powershell
}

// DefaultPath es /etc/gantlog-runner/config.toml (root), ~/.gantlog-runner/config.toml o
// %ProgramData%\gantlog-runner\config.toml.
func DefaultPath() string {
	if p := os.Getenv("GANTLOG_RUNNER_CONFIG"); p != "" {
		return p
	}
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("ProgramData")
		if base == "" {
			base = `C:\ProgramData`
		}
		return filepath.Join(base, "gantlog-runner", "config.toml")
	default:
		if os.Geteuid() == 0 {
			return "/etc/gantlog-runner/config.toml"
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return "config.toml"
		}
		return filepath.Join(home, ".gantlog-runner", "config.toml")
	}
}

// Validate revisa lo mínimo para correr.
func (c *Config) Validate() error {
	switch {
	case c.URL == "" || !(strings.HasPrefix(c.URL, "https://") || strings.HasPrefix(c.URL, "http://localhost") || strings.HasPrefix(c.URL, "http://127.0.0.1")):
		return errors.New("url must be https:// (http only for localhost)")
	case c.Tenant == "":
		return errors.New("tenant is missing")
	case !strings.HasPrefix(c.Token, "grn_"):
		return errors.New("runner token is missing: run «gantlog-runner register» first")
	case c.Executor != "docker" && c.Executor != "shell":
		return errors.New("executor must be docker or shell")
	case c.Concurrency < 1 || c.Concurrency > 16:
		return errors.New("concurrency must be between 1 and 16")
	}
	return nil
}

// Load lee el archivo. Si sus permisos dejan leer a otros (Unix), avisa con un error.
func Load(path string) (*Config, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s can be read by other users (mode %o): run chmod 600 %s", path, info.Mode().Perm(), path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	values, err := parse(bufio.NewScanner(f))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c := &Config{Concurrency: 1, Executor: "docker", RunUntagged: true}
	for key, v := range values {
		switch key {
		case "url":
			c.URL, err = v.text()
		case "tenant":
			c.Tenant, err = v.text()
		case "token":
			c.Token, err = v.text()
		case "id":
			c.ID, err = v.text()
		case "name":
			c.Name, err = v.text()
		case "executor":
			c.Executor, err = v.text()
		case "tags":
			c.Tags, err = v.list()
		case "run_untagged":
			c.RunUntagged, err = v.boolean()
		case "concurrency":
			c.Concurrency, err = v.number()
		case "docker_image":
			c.DockerImage, err = v.text()
		case "work_dir":
			c.WorkDir, err = v.text()
		case "shell":
			c.Shell, err = v.text()
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", path, key, err)
		}
	}
	return c, nil
}

// Save escribe el archivo con permisos 0600 (la carpeta, 0700), reemplazándolo de una vez.
func Save(path string, c *Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("# gantlog-runner: keep this file private (it holds the runner token)\n[runner]\n")
	line := func(k, v string) { fmt.Fprintf(&b, "%s = %s\n", k, v) }
	line("url", quote(c.URL))
	line("tenant", quote(c.Tenant))
	line("token", quote(c.Token))
	line("id", quote(c.ID))
	line("name", quote(c.Name))
	line("executor", quote(c.Executor))
	tags := make([]string, len(c.Tags))
	for i, t := range c.Tags {
		tags[i] = quote(t)
	}
	line("tags", "["+strings.Join(tags, ", ")+"]")
	line("run_untagged", strconv.FormatBool(c.RunUntagged))
	line("concurrency", strconv.Itoa(c.Concurrency))
	if c.DockerImage != "" {
		line("docker_image", quote(c.DockerImage))
	}
	if c.WorkDir != "" {
		line("work_dir", quote(c.WorkDir))
	}
	if c.Shell != "" {
		line("shell", quote(c.Shell))
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.toml")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(b.String()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

type value struct{ raw string }

func (v value) text() (string, error) {
	return unquote(v.raw)
}

func (v value) number() (int, error) {
	return strconv.Atoi(v.raw)
}

func (v value) boolean() (bool, error) {
	return strconv.ParseBool(v.raw)
}

func (v value) list() ([]string, error) {
	s := strings.TrimSpace(v.raw)
	if !strings.HasPrefix(s, "[") || !strings.HasSuffix(s, "]") {
		return nil, errors.New("expected a list")
	}
	s = strings.TrimSpace(s[1 : len(s)-1])
	out := []string{}
	for s != "" {
		if s[0] != '"' {
			return nil, errors.New("expected a quoted text")
		}
		end := closing(s)
		if end < 0 {
			return nil, errors.New("unterminated text")
		}
		t, err := unquote(s[:end+1])
		if err != nil {
			return nil, err
		}
		out = append(out, t)
		s = strings.TrimSpace(s[end+1:])
		s = strings.TrimSpace(strings.TrimPrefix(s, ","))
	}
	return out, nil
}

// parse lee «clave = valor» dentro de [runner]; ignora comentarios y otras tablas.
func parse(sc *bufio.Scanner) (map[string]value, error) {
	out := map[string]value{}
	table := ""
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			table = strings.Trim(line, "[] ")
			continue
		}
		if table != "runner" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("line %d: expected key = value", n)
		}
		v = strings.TrimSpace(v)
		if !strings.HasPrefix(v, "\"") && !strings.HasPrefix(v, "[") {
			if i := strings.Index(v, "#"); i >= 0 {
				v = strings.TrimSpace(v[:i])
			}
		}
		out[strings.TrimSpace(k)] = value{v}
	}
	return out, sc.Err()
}

func closing(s string) int {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return -1
}

func quote(s string) string {
	return strconv.Quote(s)
}

func unquote(s string) (string, error) {
	s = strings.TrimSpace(s)
	if end := closing(s); strings.HasPrefix(s, "\"") && end > 0 {
		s = s[:end+1]
	}
	return strconv.Unquote(s)
}

// Keys da las claves conocidas, para la ayuda.
func Keys() []string {
	k := []string{"url", "tenant", "token", "id", "name", "executor", "tags", "run_untagged", "concurrency",
		"docker_image", "work_dir", "shell"}
	sort.Strings(k)
	return k
}
