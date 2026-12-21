package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/E2EGantlog/gantlog-runner/internal/client"
)

// Caché y artefactos (HU-266).
//
// Caché: con docker, un volumen con nombre por ruta (gantlog-cache-<hash>) montado sobre la carpeta del trabajo; con
// shell, una carpeta <base>/cache/<hash> que se copia al clon antes del script y se reemplaza de una vez al terminar
// bien. Artefactos: un zip que se sube a la URL prefirmada que da Gantlog; los de trabajos anteriores se bajan,
// se revisan (tamaño y sha256) y se abren en el clon antes del script.

func hashHex(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:])
}

// cacheVolume es el nombre del volumen docker de una ruta de la caché.
func cacheVolume(job *client.Job, p string) string {
	return "gantlog-cache-" + hashHex(job.RepoID, job.Cache.Key, p)[:24]
}

// cacheDir es la carpeta de la caché (ejecutor shell).
func cacheDir(base string, job *client.Job) string {
	return filepath.Join(base, "cache", hashHex(job.RepoID, job.Cache.Key)[:32])
}

func cachePaths(job *client.Job) []string {
	if job.Cache == nil || job.Cache.Key == "" {
		return nil
	}
	var out []string
	for _, p := range job.Cache.Paths {
		if clean, ok := local(strings.TrimSuffix(p, "/")); ok {
			out = append(out, clean)
		}
	}
	return out
}

func pulls(c *client.Cache) bool {
	return c.Policy == "" || c.Policy == "pull-push" || c.Policy == "pull"
}
func pushes(c *client.Cache) bool {
	return c.Policy == "" || c.Policy == "pull-push" || c.Policy == "push"
}

// restoreCache copia la caché guardada al clon (ejecutor shell). Un fallo solo se avisa.
func restoreCache(base, dir string, job *client.Job, out *logSink) {
	paths := cachePaths(job)
	if len(paths) == 0 || !pulls(job.Cache) {
		return
	}
	src := cacheDir(base, job)
	if info, err := os.Stat(src); err != nil || !info.IsDir() {
		out.Line("No cache found for " + job.Cache.Key)
		return
	}
	out.Line("Restoring cache " + job.Cache.Key)
	for _, p := range paths {
		from := filepath.Join(src, filepath.FromSlash(p))
		if _, err := os.Lstat(from); err != nil {
			continue
		}
		if err := copyInto(dir, p, from); err != nil {
			out.Line(fmt.Sprintf("Warning: could not restore cache for %s: %v", p, err))
		}
	}
}

// copyInto copia from a root/rel sin pasar por enlaces simbólicos de root.
func copyInto(root, rel, from string) error {
	if err := mkdirParents(root, rel); err != nil {
		return err
	}
	to, err := within(root, rel)
	if err != nil {
		return err
	}
	if info, err := os.Lstat(to); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		if err := os.Remove(to); err != nil {
			return err
		}
	}
	return copyTree(from, to)
}

// saveCache guarda las rutas del clon en una carpeta nueva y la cambia por la anterior de una vez (ejecutor shell).
// Nunca hace fallar el trabajo.
func saveCache(base, dir string, job *client.Job, out *logSink) {
	paths := cachePaths(job)
	if len(paths) == 0 || !pushes(job.Cache) {
		return
	}
	out.Line("Saving cache " + job.Cache.Key)
	if err := replaceCache(base, dir, job, paths); err != nil {
		out.Line("Warning: could not save cache: " + err.Error())
	}
}

func replaceCache(base, dir string, job *client.Job, paths []string) error {
	root := filepath.Join(base, "cache")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(root, ".new-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, p := range paths {
		from, err := within(dir, p)
		if err != nil {
			continue
		}
		info, err := os.Lstat(from)
		if err != nil || info.Mode()&fs.ModeSymlink != 0 {
			continue
		}
		if err := copyInto(tmp, p, from); err != nil {
			return err
		}
	}
	final := cacheDir(base, job)
	old := final + ".old-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := os.Rename(final, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	defer os.RemoveAll(old)
	return os.Rename(tmp, final)
}

// fetchDependencies baja y abre en el clon los artefactos de los trabajos anteriores. Cualquier fallo es runner_error.
func fetchDependencies(ctx context.Context, base, dir string, job *client.Job, out *logSink) error {
	for _, dep := range job.Dependencies {
		out.Line("Downloading artifacts from " + dep.Job)
		if err := fetchDependency(ctx, base, dir, dep); err != nil {
			return errSetup{fmt.Errorf("artifacts from %s: %w", dep.Job, err)}
		}
	}
	return nil
}

func fetchDependency(ctx context.Context, base, dir string, dep client.Dependency) error {
	if err := os.MkdirAll(base, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(base, ".artifact-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := client.Download(ctx, dep.URL, io.MultiWriter(tmp, h), dep.SizeBytes)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n != dep.SizeBytes {
		return fmt.Errorf("size mismatch (%d bytes, expected %d)", n, dep.SizeBytes)
	}
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, dep.SHA256) {
		return errors.New("sha256 mismatch")
	}
	return unzip(tmp.Name(), dir, extractLimit(n))
}

// extractLimit: lo descomprimido puede ser hasta 10 veces el zip (mínimo 1 GB) y nunca más de 20 GB.
func extractLimit(zipSize int64) int64 {
	return min(max(zipSize*10, 1<<30), 20<<30)
}

// uploadArtifacts junta, comprime y sube los artefactos del trabajo.
func uploadArtifacts(ctx context.Context, api API, base, dir string, job *client.Job, out *logSink) error {
	files, err := collect(dir, job.Artifacts.Paths)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		out.Line("No files to upload as artifacts")
		return nil
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(base, ".artifacts-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	err = writeZip(io.MultiWriter(tmp, h), files)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	info, err := os.Stat(tmp.Name())
	if err != nil {
		return err
	}
	out.Line(fmt.Sprintf("Uploading artifacts (%d files, %s)", len(files), humanBytes(info.Size())))
	up, err := api.CreateArtifact(ctx, job.ID, info.Size(), hex.EncodeToString(h.Sum(nil)))
	if err != nil {
		return err
	}
	if err := client.Upload(ctx, up, tmp.Name()); err != nil {
		return err
	}
	return api.ArtifactDone(ctx, job.ID, up.ArtifactID)
}

// wantsArtifacts dice si toca subir artefactos según «when» y cómo terminó el script.
func wantsArtifacts(a *client.Artifacts, scriptOK bool) bool {
	if a == nil || len(a.Paths) == 0 {
		return false
	}
	switch a.When {
	case "always":
		return true
	case "on_failure":
		return !scriptOK
	default:
		return scriptOK
	}
}
