package runner

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/E2EGantlog/gantlog-runner/internal/client"
)

// errSetup: el trabajo no llegó a correr por algo de la máquina (git, docker): runner_error.
type errSetup struct{ err error }

func (e errSetup) Error() string { return e.err.Error() }
func (e errSetup) Unwrap() error { return e.err }

// hostEnv son las variables de la máquina que pasan al trabajo con el ejecutor shell (nada más: ni tokens ni
// credenciales del usuario del servicio).
var hostEnv = []string{"PATH", "HOME", "USER", "LANG", "LC_ALL", "TMPDIR", "TEMP", "TMP", "SystemRoot", "ComSpec",
	"PATHEXT", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "ProgramData", "ProgramFiles", "windir", "SHELL"}

// clone baja el commit del trabajo a dir con el token corto del trabajo en una cabecera (por variables de entorno de
// git, así no queda en la línea de órdenes ni en .git/config) y sin ayudantes de credenciales.
func clone(ctx context.Context, job *client.Job, dir string, out io.Writer) error {
	basic := base64.StdEncoding.EncodeToString([]byte(job.Git.Username + ":" + job.Git.Token))
	env := append(baseEnv(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic "+basic,
		"GIT_CONFIG_KEY_1=credential.helper",
		"GIT_CONFIG_VALUE_1=",
	)
	run := func(args ...string) error {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = env
		cmd.Stdout = out
		cmd.Stderr = out
		return cmd.Run()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if _, err := exec.LookPath("git"); err != nil {
		return errSetup{errors.New("git is not installed on this machine")}
	}
	refspec := "+refs/heads/" + job.Git.Ref + ":refs/remotes/origin/" + job.Git.Ref
	if job.Git.RefKind == "TAG" {
		refspec = "+refs/tags/" + job.Git.Ref + ":refs/tags/" + job.Git.Ref
	}
	steps := [][]string{
		{"init", "-q"},
		{"remote", "add", "origin", job.Git.URL},
		{"fetch", "-q", "--depth", "50", "origin", refspec},
		{"checkout", "-q", "--detach", job.Git.SHA},
	}
	for _, step := range steps {
		if err := run(step...); err != nil {
			// Un commit más viejo que la profundidad: se baja la historia completa.
			if step[0] == "checkout" {
				if err2 := run("fetch", "-q", "--unshallow", "origin", refspec); err2 == nil {
					if err3 := run(step...); err3 == nil {
						continue
					}
				}
			}
			return errSetup{fmt.Errorf("git %s failed: %w", step[0], err)}
		}
	}
	return nil
}

func baseEnv() []string {
	out := []string{}
	for _, k := range hostEnv {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}
	return out
}

func jobEnv(job *client.Job, extra map[string]string) []string {
	env := baseEnv()
	for _, v := range job.Variables {
		env = append(env, v.Key+"="+v.Value)
	}
	for k, v := range extra {
		env = append(env, k+"="+v)
	}
	return env
}

// runShell corre el script en la máquina (ejecutor shell).
func runShell(ctx context.Context, job *client.Job, shell, dir string, lines []string, out io.Writer) error {
	if len(lines) == 0 {
		return nil
	}
	tmp, err := os.MkdirTemp("", "gantlog-job-")
	if err != nil {
		return errSetup{err}
	}
	defer os.RemoveAll(tmp)
	var cmd *exec.Cmd
	if shell == "" {
		shell = "bash"
		if runtime.GOOS == "windows" {
			shell = "powershell"
		} else if _, err := exec.LookPath("bash"); err != nil {
			shell = "sh"
		}
	}
	switch shell {
	case "powershell", "pwsh":
		path := filepath.Join(tmp, "script.ps1")
		if err := os.WriteFile(path, []byte(powershellScript(lines)), 0o600); err != nil {
			return errSetup{err}
		}
		cmd = exec.CommandContext(ctx, shell, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", path)
	default:
		path := filepath.Join(tmp, "script.sh")
		if err := os.WriteFile(path, []byte(shellScript(lines)), 0o600); err != nil {
			return errSetup{err}
		}
		cmd = exec.CommandContext(ctx, shell, path)
	}
	cmd.Dir = dir
	cmd.Env = jobEnv(job, map[string]string{"GANTLOG_BUILDS_DIR": dir})
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.WaitDelay = 10 * time.Second
	group(cmd)
	return cmd.Run()
}

// runDocker corre el script en un contenedor de la imagen del trabajo, con la carpeta clonada montada en
// /builds/<repo>. Los valores de las variables no van en la línea de órdenes: docker los toma del entorno del proceso
// con «-e NOMBRE».
func runDocker(ctx context.Context, job *client.Job, image, dir string, lines []string, out io.Writer) error {
	if len(lines) == 0 {
		return nil
	}
	if _, err := exec.LookPath("docker"); err != nil {
		return errSetup{errors.New("docker is not installed or not in PATH")}
	}
	if image == "" {
		image = "alpine:3"
	}
	name := "gantlog-job-" + job.ID + "-" + strconv.FormatInt(time.Now().UnixNano()%1e6, 10)
	args, extra := dockerArgs(job, image, dir, name)
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = jobEnv(job, extra)
	cmd.Stdin = strings.NewReader(shellScript(lines))
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.WaitDelay = 15 * time.Second
	cmd.Cancel = func() error {
		// Quitar el contenedor corta lo que corre dentro; después termina el docker run.
		exec.Command("docker", "rm", "-f", name).Run()
		if cmd.Process != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	return cmd.Run()
}

// dockerArgs arma los argumentos de «docker run»: la carpeta clonada en /builds/<repo> y un volumen con nombre por
// cada ruta de la caché (HU-266) encima de ella.
func dockerArgs(job *client.Job, image, dir, name string) ([]string, map[string]string) {
	work := "/builds/" + strings.Trim(job.RepoPath, "/")
	if job.RepoPath == "" {
		work = "/builds/repo"
	}
	args := []string{"run", "--rm", "--name", name, "--pull", "missing", "-i",
		"--label", "com.gantlog.job=" + job.ID,
		"-v", dir + ":" + work}
	for _, p := range cachePaths(job) {
		args = append(args, "-v", cacheVolume(job, p)+":"+work+"/"+p)
	}
	args = append(args, "-w", work, "--entrypoint", "sh")
	extra := map[string]string{"GANTLOG_BUILDS_DIR": work}
	keys := []string{}
	for _, v := range job.Variables {
		keys = append(keys, v.Key)
	}
	for k := range extra {
		keys = append(keys, k)
	}
	for _, k := range keys {
		args = append(args, "-e", k)
	}
	return append(args, image, "-s"), extra
}
