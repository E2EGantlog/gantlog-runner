package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/E2EGantlog/gantlog-runner/internal/client"
	"github.com/E2EGantlog/gantlog-runner/internal/config"
)

// fakeAPI hace de Gantlog en memoria.
type fakeAPI struct {
	mu       sync.Mutex
	jobs     []*client.Job
	logs     map[string]map[int]string
	results  map[string]client.Result
	cancel   map[string]bool
	finished chan string
	// Artefactos (HU-266): uploadURL es adonde se sube; created guarda el sha256 anunciado y done los terminados.
	uploadURL string
	created   map[string]string
	done      map[string]string
}

func newFake(jobs ...*client.Job) *fakeAPI {
	return &fakeAPI{jobs: jobs, logs: map[string]map[int]string{}, results: map[string]client.Result{},
		cancel: map[string]bool{}, finished: make(chan string, 10), created: map[string]string{}, done: map[string]string{}}
}

func (f *fakeAPI) CreateArtifact(ctx context.Context, id string, size int64, sha string) (*client.ArtifactUpload, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created[id] = sha
	return &client.ArtifactUpload{ArtifactID: "art-" + id, URL: f.uploadURL + "/" + id, Method: "PUT",
		Headers: map[string]string{"Content-Type": "application/zip"}}, nil
}

func (f *fakeAPI) ArtifactDone(ctx context.Context, id, artifactID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.done[id] = artifactID
	return nil
}

func (f *fakeAPI) Request(ctx context.Context) (*client.Job, error) {
	f.mu.Lock()
	if len(f.jobs) > 0 {
		j := f.jobs[0]
		f.jobs = f.jobs[1:]
		f.mu.Unlock()
		return j, nil
	}
	f.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-time.After(50 * time.Millisecond):
	}
	return nil, nil
}

func (f *fakeAPI) Beat(ctx context.Context, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cancel[id], nil
}

func (f *fakeAPI) Log(ctx context.Context, id string, seq int, text string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.logs[id] == nil {
		f.logs[id] = map[int]string{}
	}
	f.logs[id][seq] = text
	return f.cancel[id], nil
}

func (f *fakeAPI) Finish(ctx context.Context, id string, r client.Result) error {
	f.mu.Lock()
	f.results[id] = r
	f.mu.Unlock()
	f.finished <- id
	return nil
}

func (f *fakeAPI) log(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b strings.Builder
	for i := 0; i < len(f.logs[id]); i++ {
		b.WriteString(f.logs[id][i])
	}
	return b.String()
}

// repo crea un repo git local con un commit y devuelve su URL file:// y el commit.
func repo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Ana", "GIT_AUTHOR_EMAIL=ana@ejemplo.test",
			"GIT_COMMITTER_NAME=Ana", "GIT_COMMITTER_EMAIL=ana@ejemplo.test")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(dir, "hola.txt"), []byte("hola\n"), 0o644)
	git("add", ".")
	git("commit", "-q", "-m", "inicio")
	return "file://" + filepath.ToSlash(dir), git("rev-parse", "HEAD")
}

func job(id, url, sha string, script ...string) *client.Job {
	return &client.Job{ID: id, Name: id, PipelineNumber: 1, Script: script, TimeoutMinutes: 1,
		Variables: []client.Variable{{Key: "SECRETO", Value: "valor-muy-secreto", Masked: true}, {Key: "MODO", Value: "prueba"}},
		Git:       client.Git{URL: url, Username: "gantlog-ci-job", Token: "gjt_token-del-trabajo", Ref: "main", RefKind: "BRANCH", SHA: sha}}
}

func start(t *testing.T, api *fakeAPI) context.CancelFunc {
	t.Helper()
	return startIn(t, api, t.TempDir(), 2)
}

func startIn(t *testing.T, api *fakeAPI, workDir string, concurrency int) context.CancelFunc {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts")
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &Runner{Config: &config.Config{Name: "prueba", Executor: "shell", Concurrency: concurrency, WorkDir: workDir, Shell: "sh"},
		API: api, Logger: Discard, Beat: 100 * time.Millisecond}
	go r.Run(ctx)
	return cancel
}

func wait(t *testing.T, api *fakeAPI, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		select {
		case <-api.finished:
		case <-time.After(30 * time.Second):
			t.Fatal("timeout waiting for jobs")
		}
	}
}

func TestRunsJobsAndMasksSecrets(t *testing.T) {
	url, sha := repo(t)
	ok := job("ok", url, sha, "cat hola.txt", `echo "modo=$MODO secreto=$SECRETO"`)
	ok.AfterScript = []string{"echo despues"}
	bad := job("bad", url, sha, "echo antes", "exit 3", "echo nunca")
	api := newFake(ok, bad)
	defer start(t, api)()
	wait(t, api, 2)

	if r := api.results["ok"]; r.State != "success" || *r.ExitCode != 0 {
		t.Fatalf("ok: %+v", r)
	}
	text := api.log("ok")
	for _, want := range []string{"$ cat hola.txt", "hola", "modo=prueba secreto=[MASKED]", "despues", "Job succeeded"} {
		if !strings.Contains(text, want) {
			t.Fatalf("log without %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "valor-muy-secreto") || strings.Contains(text, "gjt_") {
		t.Fatalf("secret in log:\n%s", text)
	}
	if r := api.results["bad"]; r.State != "failed" || r.FailureReason != "script_failure" || *r.ExitCode != 3 {
		t.Fatalf("bad: %+v", r)
	}
	if strings.Contains(api.log("bad"), "nunca\n") {
		t.Fatal("ran after the failing command")
	}
}

func TestCancel(t *testing.T) {
	url, sha := repo(t)
	long := job("largo", url, sha, "echo empieza", "sleep 30", "echo fin")
	api := newFake(long)
	defer start(t, api)()
	time.Sleep(700 * time.Millisecond)
	api.mu.Lock()
	api.cancel["largo"] = true
	api.mu.Unlock()
	wait(t, api, 1)
	if r := api.results["largo"]; r.State != "canceled" {
		t.Fatalf("got %+v", r)
	}
}

func TestBadCloneIsRunnerError(t *testing.T) {
	api := newFake(job("sinrepo", "file:///no/existe", "0000000000000000000000000000000000000000", "true"))
	defer start(t, api)()
	wait(t, api, 1)
	if r := api.results["sinrepo"]; r.State != "failed" || r.FailureReason != "runner_error" {
		t.Fatalf("got %+v", r)
	}
}
