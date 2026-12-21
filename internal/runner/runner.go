// Package runner pide trabajos a Gantlog y los corre: clona el commit con el token corto del trabajo, corre
// before_script + script y después after_script (con el ejecutor docker o shell), manda el log enmascarado, avisa que
// sigue vivo cada 15 s, corta al cancelar o al pasar el tiempo máximo e informa cómo terminó.
package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/E2EGantlog/gantlog-runner/internal/client"
	"github.com/E2EGantlog/gantlog-runner/internal/config"
	"github.com/E2EGantlog/gantlog-runner/internal/mask"
)

// API es lo que el runner usa de Gantlog.
type API interface {
	Request(ctx context.Context) (*client.Job, error)
	Beat(ctx context.Context, jobID string) (bool, error)
	Log(ctx context.Context, jobID string, seq int, text string) (bool, error)
	Finish(ctx context.Context, jobID string, result client.Result) error
	CreateArtifact(ctx context.Context, jobID string, sizeBytes int64, sha256 string) (*client.ArtifactUpload, error)
	ArtifactDone(ctx context.Context, jobID, artifactID string) error
}

// Runner corre hasta que se cancela el contexto.
type Runner struct {
	Config   *config.Config
	API      API
	Logger   *log.Logger
	Beat     time.Duration // 15 s
	afterRun func(job *client.Job, result client.Result)
}

// Run arranca Concurrency trabajadores; vuelve cuando el contexto se cancela y terminan los trabajos en curso, o con
// un error que obliga a parar (token rechazado).
func (r *Runner) Run(ctx context.Context) error {
	if r.Beat == 0 {
		r.Beat = 15 * time.Second
	}
	if r.Logger == nil {
		r.Logger = log.New(os.Stderr, "", log.LstdFlags)
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var wg sync.WaitGroup
	for i := 0; i < r.Config.Concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := r.worker(ctx); err != nil {
				stop(err)
			}
		}()
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

func (r *Runner) worker(ctx context.Context) error {
	wait := time.Duration(0)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		job, err := r.API.Request(ctx)
		var upgrade *client.UpgradeError
		switch {
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, client.ErrUnauthorized):
			return err
		case errors.As(err, &upgrade):
			r.Logger.Print(err)
			wait = 10 * time.Minute
			continue
		case err != nil:
			r.Logger.Printf("could not ask Gantlog for jobs: %v", err)
			wait = min(max(wait*2, 5*time.Second), time.Minute)
			continue
		}
		wait = 0
		if job == nil {
			continue
		}
		r.Logger.Printf("job %s «%s» (pipeline #%d) started", job.ID, job.Name, job.PipelineNumber)
		result := r.execute(ctx, job)
		r.Logger.Printf("job %s finished: %s", job.ID, result.State)
		if r.afterRun != nil {
			r.afterRun(job, result)
		}
	}
}

// execute corre un trabajo y siempre informa su final (aunque el runner se esté deteniendo).
func (r *Runner) execute(parent context.Context, job *client.Job) client.Result {
	secrets := []string{job.Git.Token}
	for _, v := range job.Variables {
		if v.Masked {
			secrets = append(secrets, v.Value)
		}
	}
	timeout := time.Duration(max(job.TimeoutMinutes, 1)) * time.Minute
	// El trabajo no se corta si el runner se detiene: termina (o vence) y se informa.
	ctx, cancel := context.WithTimeoutCause(context.WithoutCancel(parent), timeout, errTimeout)
	defer cancel()
	var wasCanceled atomic.Bool
	cancelJob := func() {
		if wasCanceled.CompareAndSwap(false, true) {
			cancel()
		}
	}
	sink := newLogSink(context.Background(), r.API, job.ID, mask.New(secrets), cancelJob)
	beatDone := make(chan struct{})
	go func() {
		t := time.NewTicker(r.Beat)
		defer t.Stop()
		for {
			select {
			case <-beatDone:
				return
			case <-t.C:
				bctx, bcancel := context.WithTimeout(context.Background(), 20*time.Second)
				stop, err := r.API.Beat(bctx, job.ID)
				bcancel()
				if err == nil && stop {
					cancelJob()
				}
			}
		}
	}()

	err := r.steps(ctx, job, sink)
	close(beatDone)

	result := client.Result{State: "success"}
	switch {
	case wasCanceled.Load():
		sink.Line("Job canceled")
		result = client.Result{State: "canceled"}
	case errors.Is(context.Cause(ctx), errTimeout):
		sink.Line(fmt.Sprintf("Job timed out after %s", timeout))
		result = client.Result{State: "failed", FailureReason: "timeout"}
	case err != nil:
		var setup errSetup
		var exit *exec.ExitError
		if errors.As(err, &setup) {
			sink.Line("Runner error: " + setup.Error())
			result = client.Result{State: "failed", FailureReason: "runner_error"}
		} else if errors.As(err, &exit) {
			code := exit.ExitCode()
			sink.Line(fmt.Sprintf("Job failed: exit code %d", code))
			result = client.Result{State: "failed", FailureReason: "script_failure", ExitCode: &code}
		} else {
			sink.Line("Runner error: " + err.Error())
			result = client.Result{State: "failed", FailureReason: "runner_error"}
		}
	default:
		zero := 0
		result.ExitCode = &zero
		sink.Line("Job succeeded")
	}
	sink.Close()
	for attempt := 0; attempt < 10; attempt++ {
		fctx, fcancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := r.API.Finish(fctx, job.ID, result)
		fcancel()
		if err == nil || errors.Is(err, client.ErrUnauthorized) {
			break
		}
		r.Logger.Printf("could not report job %s, retrying: %v", job.ID, err)
		time.Sleep(time.Duration(attempt+1) * 2 * time.Second)
	}
	return result
}

var errTimeout = errors.New("job timeout")

// steps: carpeta propia, clonar, bajar los artefactos de los trabajos anteriores, restaurar la caché, before_script +
// script, siempre after_script (con su propio tope de 5 min), guardar la caché y subir los artefactos.
func (r *Runner) steps(ctx context.Context, job *client.Job, out *logSink) error {
	base := r.Config.WorkDir
	if base == "" {
		base = filepath.Join(os.TempDir(), "gantlog-runner")
	}
	dir := filepath.Join(base, job.ID)
	defer os.RemoveAll(dir)
	docker := r.Config.Executor == "docker"
	out.Line(fmt.Sprintf("Running on %s (%s executor)", r.Config.Name, r.Config.Executor))
	out.Line(fmt.Sprintf("Fetching %s at %.12s", job.Git.Ref, job.Git.SHA))
	if err := clone(ctx, job, dir, out); err != nil {
		return err
	}
	if err := fetchDependencies(ctx, base, dir, job, out); err != nil {
		return err
	}
	if docker {
		for _, p := range cachePaths(job) {
			out.Line("Using cache volume for " + p)
		}
	} else {
		restoreCache(base, dir, job, out)
	}
	run := func(c context.Context, lines []string) error {
		if docker {
			image := job.Image
			if image == "" {
				image = r.Config.DockerImage
			}
			return runDocker(c, job, image, dir, lines, out)
		}
		return runShell(c, job, r.Config.Shell, dir, lines, out)
	}
	main := append(append([]string{}, job.BeforeScript...), job.Script...)
	err := run(ctx, main)
	if len(job.AfterScript) > 0 {
		out.Line("Running after_script")
		actx, acancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		if aerr := run(actx, job.AfterScript); aerr != nil {
			out.Line("after_script failed (ignored): " + aerr.Error())
		}
		acancel()
	}
	// Cancelado: ni caché ni artefactos.
	if errors.Is(context.Cause(ctx), context.Canceled) {
		return err
	}
	if err == nil && !docker {
		saveCache(base, dir, job, out)
	}
	if wantsArtifacts(job.Artifacts, err == nil) {
		uctx, ucancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Minute)
		uerr := uploadArtifacts(uctx, r.API, base, dir, job, out)
		ucancel()
		if uerr != nil {
			if err == nil {
				return errSetup{fmt.Errorf("could not upload artifacts: %w", uerr)}
			}
			out.Line("Warning: could not upload artifacts: " + uerr.Error())
		}
	}
	return err
}

// Discard sirve para silenciar el registro en las pruebas.
var Discard = log.New(io.Discard, "", 0)
