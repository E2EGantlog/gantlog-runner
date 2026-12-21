package runner

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/E2EGantlog/gantlog-runner/internal/client"
)

func write(t *testing.T, root, rel, text string, mode os.FileMode) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func rels(files []fileEntry) []string {
	out := []string{}
	for _, f := range files {
		out = append(out, f.rel)
	}
	return out
}

func TestCollectGlobs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	dir := t.TempDir()
	outside := t.TempDir()
	write(t, outside, "secreto.txt", "no", 0o644)
	write(t, dir, "dist/a.jar", "a", 0o644)
	write(t, dir, "dist/b.jar", "b", 0o644)
	write(t, dir, "dist/c.txt", "c", 0o644)
	write(t, dir, "build/x/y.txt", "y", 0o644)
	os.Symlink(outside, filepath.Join(dir, "fuera"))
	os.Symlink(filepath.Join(dir, "dist/a.jar"), filepath.Join(dir, "build/enlace.jar"))

	files, err := collect(dir, []string{"dist/*.jar", "build/", "nada/*", "../*", "/etc/passwd", "fuera", "fuera/*", "dist/a.jar"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"build/x/y.txt", "dist/a.jar", "dist/b.jar"}
	if got := rels(files); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestZipRoundTrip(t *testing.T) {
	src := t.TempDir()
	write(t, src, "hola.txt", "hola\n", 0o644)
	write(t, src, "bin/run.sh", "#!/bin/sh\necho hi\n", 0o755)
	files, err := collect(src, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := writeZip(&buf, files); err != nil {
		t.Fatal(err)
	}
	zr, _ := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	names := []string{}
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	if !reflect.DeepEqual(names, []string{"bin/run.sh", "hola.txt"}) {
		t.Fatalf("names %v", names)
	}
	zipPath := filepath.Join(t.TempDir(), "a.zip")
	os.WriteFile(zipPath, buf.Bytes(), 0o600)
	dst := t.TempDir()
	if err := unzip(zipPath, dst, 1<<20); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "hola.txt")); string(b) != "hola\n" {
		t.Fatalf("hola.txt %q", b)
	}
	info, err := os.Stat(filepath.Join(dst, "bin", "run.sh"))
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm()&0o100 == 0) {
		t.Fatalf("run.sh %v %v", info, err)
	}
	// Tope de lo descomprimido.
	if err := unzip(zipPath, t.TempDir(), 3); err == nil {
		t.Fatal("expected size limit error")
	}
}

func zipWith(t *testing.T, entries map[string]string, symlink string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		w, _ := zw.Create(name)
		io.WriteString(w, body)
	}
	if symlink != "" {
		h := &zip.FileHeader{Name: symlink}
		h.SetMode(os.ModeSymlink | 0o777)
		w, _ := zw.CreateHeader(h)
		io.WriteString(w, "/etc/passwd")
	}
	zw.Close()
	p := filepath.Join(t.TempDir(), "x.zip")
	os.WriteFile(p, buf.Bytes(), 0o600)
	return p
}

func TestUnzipRejectsZipSlip(t *testing.T) {
	for _, name := range []string{"../fuera.txt", "a/../../fuera.txt", "/abs.txt", `..\fuera.txt`, "C:/x.txt"} {
		dst := filepath.Join(t.TempDir(), "clon")
		os.MkdirAll(dst, 0o755)
		if err := unzip(zipWith(t, map[string]string{name: "x"}, ""), dst, 1<<20); err == nil {
			t.Errorf("%q accepted", name)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(dst), "fuera.txt")); err == nil {
			t.Errorf("%q escaped", name)
		}
	}
	// Los enlaces simbólicos del zip no se crean.
	dst := t.TempDir()
	if err := unzip(zipWith(t, map[string]string{"ok.txt": "ok"}, "enlace"), dst, 1<<20); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "enlace")); err == nil {
		t.Fatal("symlink created")
	}
	if runtime.GOOS == "windows" {
		return
	}
	// Un enlace del clon no lleva la escritura fuera.
	outside := t.TempDir()
	os.Symlink(outside, filepath.Join(dst, "out"))
	if err := unzip(zipWith(t, map[string]string{"out/x.txt": "x"}, ""), dst, 1<<20); err == nil {
		t.Fatal("wrote through a symlink")
	}
	if _, err := os.Stat(filepath.Join(outside, "x.txt")); err == nil {
		t.Fatal("escaped through a symlink")
	}
}

func TestDockerArgsCacheVolume(t *testing.T) {
	j := &client.Job{ID: "j1", RepoPath: "grupo/repo", RepoID: "r-1",
		Cache:     &client.Cache{Key: "main-abc", Paths: []string{".m2/repository", "node_modules/", "../malo"}, Policy: "pull"},
		Variables: []client.Variable{{Key: "A", Value: "secreto"}}}
	args, _ := dockerArgs(j, "maven:3", "/tmp/w/j1", "n")
	joined := strings.Join(args, " ")
	sum := sha256.Sum256([]byte("r-1\nmain-abc\n.m2/repository"))
	vol := "gantlog-cache-" + hex.EncodeToString(sum[:])[:24] + ":/builds/grupo/repo/.m2/repository"
	for _, want := range []string{"-v /tmp/w/j1:/builds/grupo/repo", "-v " + vol, ":/builds/grupo/repo/node_modules -w",
		"-e A", "maven:3 -s"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args without %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "malo") || strings.Contains(joined, "secreto") {
		t.Fatalf("bad args: %s", joined)
	}
	j.Cache = nil
	args, _ = dockerArgs(j, "maven:3", "/tmp/w/j1", "n")
	if strings.Contains(strings.Join(args, " "), "gantlog-cache-") {
		t.Fatal("volume without cache")
	}
}

func TestShellCache(t *testing.T) {
	url, sha := repo(t)
	cache := func(policy string) *client.Cache {
		return &client.Cache{Key: "llave-1", Paths: []string{".cache"}, Policy: policy}
	}
	first := job("c1", url, sha, "mkdir -p .cache/sub", "echo uno > .cache/sub/v.txt")
	first.Cache = cache("pull-push")
	// Falla: no guarda «dos».
	failing := job("c2", url, sha, `test "$(cat .cache/sub/v.txt)" = uno`, "echo dos > .cache/sub/v.txt", "exit 1")
	failing.Cache = cache("pull-push")
	// Solo pull: no guarda «tres».
	pull := job("c3", url, sha, `test "$(cat .cache/sub/v.txt)" = uno`, "echo tres > .cache/sub/v.txt")
	pull.Cache = cache("pull")
	check := job("c4", url, sha, `test "$(cat .cache/sub/v.txt)" = uno`)
	check.Cache = cache("pull")
	other := job("c5", url, sha, "test ! -e .cache")
	other.Cache = &client.Cache{Key: "otra", Paths: []string{".cache"}, Policy: "pull"}
	other.RepoID = "otro-repo"
	api := newFake(first, failing, pull, check, other)
	defer startIn(t, api, t.TempDir(), 1)()
	wait(t, api, 5)

	for id, state := range map[string]string{"c1": "success", "c2": "failed", "c3": "success", "c4": "success", "c5": "success"} {
		if r := api.results[id]; r.State != state {
			t.Fatalf("%s: %+v\n%s", id, r, api.log(id))
		}
	}
	for id, want := range map[string]string{"c1": "No cache found for llave-1", "c2": "Restoring cache llave-1",
		"c4": "Restoring cache llave-1", "c5": "No cache found for otra"} {
		if !strings.Contains(api.log(id), want) {
			t.Fatalf("%s without %q:\n%s", id, want, api.log(id))
		}
	}
	if !strings.Contains(api.log("c1"), "Saving cache llave-1") || strings.Contains(api.log("c2"), "Saving cache") ||
		strings.Contains(api.log("c3"), "Saving cache") {
		t.Fatal("cache saved when it should not")
	}
}

// storage hace de almacenamiento con URLs prefirmadas.
type storage struct {
	mu    sync.Mutex
	blobs map[string][]byte
	srv   *httptest.Server
	t     *testing.T
}

func newStorage(t *testing.T) *storage {
	s := &storage{blobs: map[string][]byte{}, t: t}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("authorization sent to storage")
		}
		id := strings.TrimPrefix(r.URL.Path, "/")
		s.mu.Lock()
		defer s.mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			if strings.HasPrefix(id, "fail") {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			b, _ := io.ReadAll(r.Body)
			if r.ContentLength != int64(len(b)) || r.Header.Get("Content-Type") != "application/zip" {
				t.Errorf("bad upload: %d %d %q", r.ContentLength, len(b), r.Header.Get("Content-Type"))
			}
			s.blobs[id] = b
		case http.MethodGet:
			b, ok := s.blobs[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Write(b)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *storage) blob(id string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.blobs[id]
}

func TestArtifactsAndDependencies(t *testing.T) {
	url, sha := repo(t)
	st := newStorage(t)

	build := job("build", url, sha, "mkdir -p dist", "echo jar > dist/app.jar", "echo log > dist/build.log")
	build.Artifacts = &client.Artifacts{Paths: []string{"dist/*.jar"}, When: "on_success"}
	empty := job("vacio", url, sha, "true")
	empty.Artifacts = &client.Artifacts{Paths: []string{"nada/*"}, When: "always"}
	skipped := job("saltado", url, sha, "mkdir -p dist", "echo x > dist/a.jar", "exit 2")
	skipped.Artifacts = &client.Artifacts{Paths: []string{"dist"}, When: "on_success"}
	onFailure := job("alfallar", url, sha, "mkdir -p dist", "echo x > dist/a.jar", "exit 2")
	onFailure.Artifacts = &client.Artifacts{Paths: []string{"dist"}, When: "on_failure"}
	broken := job("fail-subida", url, sha, "mkdir -p dist", "echo x > dist/a.jar")
	broken.Artifacts = &client.Artifacts{Paths: []string{"dist"}, When: "on_success"}
	api := newFake(build, empty, skipped, onFailure, broken)
	api.uploadURL = st.srv.URL
	stop := startIn(t, api, t.TempDir(), 1)
	wait(t, api, 5)
	stop()

	if r := api.results["build"]; r.State != "success" {
		t.Fatalf("build %+v\n%s", r, api.log("build"))
	}
	blob := st.blob("build")
	sum := sha256.Sum256(blob)
	if api.created["build"] != hex.EncodeToString(sum[:]) || api.done["build"] != "art-build" {
		t.Fatalf("created %v done %v", api.created, api.done)
	}
	zr, err := zip.NewReader(bytes.NewReader(blob), int64(len(blob)))
	if err != nil || len(zr.File) != 1 || zr.File[0].Name != "dist/app.jar" {
		t.Fatalf("zip %v", err)
	}
	if !strings.Contains(api.log("build"), "Uploading artifacts (1 files, ") {
		t.Fatal(api.log("build"))
	}
	if !strings.Contains(api.log("vacio"), "No files to upload as artifacts") || api.created["vacio"] != "" {
		t.Fatal(api.log("vacio"))
	}
	if r := api.results["saltado"]; r.FailureReason != "script_failure" || api.created["saltado"] != "" {
		t.Fatalf("saltado %+v", r)
	}
	if r := api.results["alfallar"]; r.FailureReason != "script_failure" || api.done["alfallar"] == "" {
		t.Fatalf("alfallar %+v %v", r, api.done)
	}
	if r := api.results["fail-subida"]; r.FailureReason != "runner_error" ||
		!strings.Contains(api.log("fail-subida"), "could not upload artifacts") {
		t.Fatalf("fail-subida %+v\n%s", r, api.log("fail-subida"))
	}

	// Trabajos siguientes: bajan el zip de «build» y lo abren en el clon.
	dep := client.Dependency{Job: "build", ArtifactID: "art-build", URL: st.srv.URL + "/build",
		SizeBytes: int64(len(blob)), SHA256: hex.EncodeToString(sum[:])}
	use := job("usa", url, sha, `test "$(cat dist/app.jar)" = jar`, "test ! -e dist/build.log")
	use.Dependencies = []client.Dependency{dep}
	badSha := dep
	badSha.SHA256 = strings.Repeat("0", 64)
	tampered := job("alterado", url, sha, "true")
	tampered.Dependencies = []client.Dependency{badSha}
	badSize := dep
	badSize.SizeBytes = int64(len(blob)) - 1
	short := job("corto", url, sha, "true")
	short.Dependencies = []client.Dependency{badSize}
	api2 := newFake(use, tampered, short)
	defer startIn(t, api2, t.TempDir(), 1)()
	wait(t, api2, 3)
	if r := api2.results["usa"]; r.State != "success" || !strings.Contains(api2.log("usa"), "Downloading artifacts from build") {
		t.Fatalf("usa %+v\n%s", r, api2.log("usa"))
	}
	for _, id := range []string{"alterado", "corto"} {
		if r := api2.results[id]; r.FailureReason != "runner_error" {
			t.Fatalf("%s %+v\n%s", id, r, api2.log(id))
		}
	}
	if !strings.Contains(api2.log("alterado"), "sha256 mismatch") {
		t.Fatal(api2.log("alterado"))
	}
}

func TestHumanBytes(t *testing.T) {
	for n, want := range map[int64]string{10: "10 B", 2048: "2.0 KB", 5 << 20: "5.0 MB"} {
		if got := humanBytes(n); got != want {
			t.Fatalf("%d: %s", n, got)
		}
	}
}
