// Package service instala el runner para que arranque con la máquina: systemd en Linux, launchd en macOS y una tarea
// programada al iniciar en Windows (corre como SYSTEM). Sin dependencias externas.
package service

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"text/template"
)

// Name del servicio.
const Name = "gantlog-runner"

// Options del servicio.
type Options struct {
	Binary string // ruta del ejecutable
	Config string // ruta de config.toml
	User   string // usuario de Linux que lo corre (vacío = root)
}

// Install escribe y activa el servicio. Devuelve lo que hizo, para mostrarlo.
func Install(o Options) (string, error) {
	if o.Binary == "" {
		bin, err := os.Executable()
		if err != nil {
			return "", err
		}
		o.Binary = bin
	}
	abs, err := filepath.Abs(o.Config)
	if err != nil {
		return "", err
	}
	o.Config = abs
	switch runtime.GOOS {
	case "linux":
		return installSystemd(o)
	case "darwin":
		return installLaunchd(o)
	case "windows":
		return installWindows(o)
	}
	return "", fmt.Errorf("%s is not supported: run «gantlog-runner run» with your own supervisor", runtime.GOOS)
}

// Uninstall detiene y quita el servicio.
func Uninstall() (string, error) {
	switch runtime.GOOS {
	case "linux":
		run("systemctl", "disable", "--now", Name)
		if err := os.Remove(systemdPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		run("systemctl", "daemon-reload")
		return "removed " + systemdPath, nil
	case "darwin":
		path := launchdPath()
		run("launchctl", "unload", "-w", path)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		return "removed " + path, nil
	case "windows":
		run("schtasks", "/End", "/TN", Name)
		if out, err := run("schtasks", "/Delete", "/F", "/TN", Name); err != nil {
			return "", fmt.Errorf("schtasks: %v %s", err, out)
		}
		return "removed scheduled task " + Name, nil
	}
	return "", fmt.Errorf("%s is not supported", runtime.GOOS)
}

// Status dice si el servicio está instalado y corriendo.
func Status() string {
	switch runtime.GOOS {
	case "linux":
		out, _ := run("systemctl", "is-active", Name)
		return strings.TrimSpace(out)
	case "darwin":
		out, err := run("launchctl", "list", "com.gantlog.runner")
		if err != nil {
			return "not installed"
		}
		if strings.Contains(out, `"PID"`) {
			return "running"
		}
		return "installed, not running"
	case "windows":
		out, err := run("schtasks", "/Query", "/TN", Name, "/FO", "LIST")
		if err != nil {
			return "not installed"
		}
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "Status:") {
				return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "Status:"))
			}
		}
		return "installed"
	}
	return "unknown"
}

const systemdPath = "/etc/systemd/system/gantlog-runner.service"

var systemdUnit = template.Must(template.New("unit").Parse(`[Unit]
Description=Gantlog CI/CD runner
After=network-online.target docker.service
Wants=network-online.target

[Service]
ExecStart={{.Binary}} run --config {{.Config}}
Restart=always
RestartSec=5
{{if .User}}User={{.User}}
{{end}}NoNewPrivileges=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
`))

func installSystemd(o Options) (string, error) {
	if os.Geteuid() != 0 {
		return "", errors.New("run «sudo gantlog-runner install» to install the systemd service")
	}
	var b bytes.Buffer
	if err := systemdUnit.Execute(&b, o); err != nil {
		return "", err
	}
	if err := os.WriteFile(systemdPath, b.Bytes(), 0o644); err != nil {
		return "", err
	}
	if out, err := run("systemctl", "daemon-reload"); err != nil {
		return "", fmt.Errorf("systemctl: %v %s", err, out)
	}
	if out, err := run("systemctl", "enable", "--now", Name); err != nil {
		return "", fmt.Errorf("systemctl: %v %s", err, out)
	}
	return "installed and started " + systemdPath, nil
}

func launchdPath() string {
	if os.Geteuid() == 0 {
		return "/Library/LaunchDaemons/com.gantlog.runner.plist"
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", "com.gantlog.runner.plist")
}

var plist = template.Must(template.New("plist").Parse(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.gantlog.runner</string>
  <key>ProgramArguments</key>
  <array>
    <string>{{.Binary}}</string><string>run</string><string>--config</string><string>{{.Config}}</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>EnvironmentVariables</key>
  <dict><key>PATH</key><string>/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin</string></dict>
  <key>StandardOutPath</key><string>{{.Log}}</string>
  <key>StandardErrorPath</key><string>{{.Log}}</string>
</dict>
</plist>
`))

func installLaunchd(o Options) (string, error) {
	path := launchdPath()
	logFile := filepath.Join(filepath.Dir(o.Config), "gantlog-runner.log")
	var b bytes.Buffer
	data := struct{ Binary, Config, Log string }{xmlEscape(o.Binary), xmlEscape(o.Config), xmlEscape(logFile)}
	if err := plist.Execute(&b, data); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		return "", err
	}
	run("launchctl", "unload", path)
	if out, err := run("launchctl", "load", "-w", path); err != nil {
		return "", fmt.Errorf("launchctl: %v %s", err, out)
	}
	return "installed and started " + path + " (log: " + logFile + ")", nil
}

func installWindows(o Options) (string, error) {
	command := fmt.Sprintf(`"%s" run --config "%s"`, o.Binary, o.Config)
	if out, err := run("schtasks", "/Create", "/F", "/TN", Name, "/SC", "ONSTART", "/RU", "SYSTEM", "/RL", "HIGHEST",
		"/TR", command); err != nil {
		return "", fmt.Errorf("schtasks (run as administrator): %v %s", err, out)
	}
	run("schtasks", "/Run", "/TN", Name)
	return "installed and started the scheduled task " + Name + " (runs at startup as SYSTEM)", nil
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xmlEscapeTo(&b, s)
	return b.String()
}

func xmlEscapeTo(b *bytes.Buffer, s string) error {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	_, err := b.WriteString(r.Replace(s))
	return err
}

func run(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return string(out), err
}
