// Package client habla el protocolo del runner con Gantlog (ADR-0085): solo HTTPS de salida, con el token del runner
// en Authorization y la versión en Gantlog-Runner-Version. Nunca pone un token en una URL.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/E2EGantlog/gantlog-runner/internal/version"
)

// VersionHeader lleva la versión del runner en cada petición.
const VersionHeader = "Gantlog-Runner-Version"

// ErrUnauthorized: el token del runner ya no sirve (lo borraron en Gantlog).
var ErrUnauthorized = errors.New("gantlog rejected the runner token (was the runner removed?): register it again")

// UpgradeError: Gantlog pide una versión más nueva.
type UpgradeError struct{ Minimum, Recommended string }

func (e *UpgradeError) Error() string {
	return fmt.Sprintf("this runner (%s) is older than the minimum Gantlog accepts (%s): install %s", version.Version,
		e.Minimum, e.Recommended)
}

// Client es un cliente para una empresa.
type Client struct {
	base  string // https://app.gantlog.com/api/v1/git-ci/<empresa>
	token string
	http  *http.Client
	poll  *http.Client
}

// New arma el cliente; base = URL de Gantlog, tenant = slug de la empresa.
func New(base, tenant, token string) *Client {
	return &Client{
		base:  strings.TrimRight(base, "/") + "/api/v1/git-ci/" + url.PathEscape(tenant),
		token: token,
		http:  &http.Client{Timeout: 30 * time.Second},
		poll:  &http.Client{Timeout: 60 * time.Second},
	}
}

// RegisterRequest es lo que manda «register».
type RegisterRequest struct {
	Token       string   `json:"token"`
	Name        string   `json:"name"`
	Tags        []string `json:"tags"`
	RunUntagged bool     `json:"runUntagged"`
	Executor    string   `json:"executor"`
	OS          string   `json:"os"`
	Arch        string   `json:"arch"`
	Concurrency int      `json:"concurrency"`
}

// Registered: el id y el token del runner (se muestra una sola vez).
type Registered struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

// Variable de un trabajo.
type Variable struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Masked bool   `json:"masked"`
}

// Git dice cómo clonar: el token va en una cabecera, nunca en la URL.
type Git struct {
	URL      string `json:"url"`
	Username string `json:"username"`
	Token    string `json:"token"`
	Ref      string `json:"ref"`
	RefKind  string `json:"refKind"`
	SHA      string `json:"sha"`
}

// Job es un trabajo asignado.
type Job struct {
	ID             string     `json:"id"`
	PipelineID     string     `json:"pipelineId"`
	PipelineNumber int        `json:"pipelineNumber"`
	Name           string     `json:"name"`
	Stage          string     `json:"stage"`
	Image          string     `json:"image"`
	Script         []string   `json:"script"`
	BeforeScript   []string   `json:"beforeScript"`
	AfterScript    []string   `json:"afterScript"`
	Variables      []Variable `json:"variables"`
	TimeoutMinutes int        `json:"timeoutMinutes"`
	Git            Git        `json:"git"`
	RepoPath       string     `json:"repoPath"`
	RepoID         string     `json:"repoId"`
	// Cache, Artifacts y Dependencies llegan desde la 0.2.0 (HU-266); pueden faltar.
	Cache        *Cache       `json:"cache"`
	Artifacts    *Artifacts   `json:"artifacts"`
	Dependencies []Dependency `json:"dependencies"`
}

// Cache de un trabajo: la clave ya viene expandida por Gantlog y las rutas son relativas y revisadas.
type Cache struct {
	Key    string   `json:"key"`
	Paths  []string `json:"paths"`
	Policy string   `json:"policy"` // pull-push, pull o push
}

// Artifacts: rutas relativas (con comodines de filepath.Match) que se suben al terminar según When.
type Artifacts struct {
	Paths []string `json:"paths"`
	When  string   `json:"when"` // on_success, on_failure o always
}

// Dependency es un artefacto de un trabajo anterior (needs/dependencies) que se baja antes de correr el script.
type Dependency struct {
	Job        string `json:"job"`
	ArtifactID string `json:"artifactId"`
	URL        string `json:"url"` // GET prefirmado
	SizeBytes  int64  `json:"sizeBytes"`
	SHA256     string `json:"sha256"`
}

// ArtifactUpload dice dónde subir el zip de artefactos (URL prefirmada del almacenamiento).
type ArtifactUpload struct {
	ArtifactID string            `json:"artifactId"`
	URL        string            `json:"url"`
	Method     string            `json:"method"`
	Headers    map[string]string `json:"headers"`
	ExpiresAt  string            `json:"expiresAt"`
}

// Result es cómo terminó un trabajo.
type Result struct {
	State         string `json:"state"` // success, failed o canceled
	ExitCode      *int   `json:"exitCode,omitempty"`
	FailureReason string `json:"failureReason,omitempty"`
}

type reply struct {
	Cancel bool `json:"cancel"`
}

// Register da de alta el runner con un token de registro (grt_…), que va en el cuerpo.
func (c *Client) Register(ctx context.Context, req RegisterRequest) (*Registered, error) {
	var out Registered
	if err := c.do(ctx, c.http, http.MethodPost, "/runner/register", "", req, http.StatusCreated, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Verify revisa que el token sirva.
func (c *Client) Verify(ctx context.Context) error {
	return c.do(ctx, c.http, http.MethodGet, "/runner", c.token, nil, http.StatusOK, nil)
}

// Unregister borra el runner en Gantlog.
func (c *Client) Unregister(ctx context.Context) error {
	return c.do(ctx, c.http, http.MethodDelete, "/runner", c.token, nil, http.StatusNoContent, nil)
}

// Request pide un trabajo; Gantlog espera hasta ~25 s. Sin trabajo, nil.
func (c *Client) Request(ctx context.Context) (*Job, error) {
	var job Job
	resp, err := c.send(ctx, c.poll, http.MethodPost, "/runner/jobs/request", c.token, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNoContent:
		return nil, nil
	case http.StatusOK:
		if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&job); err != nil {
			return nil, err
		}
		return &job, nil
	default:
		return nil, c.failure(resp)
	}
}

// Beat avisa que el trabajo sigue; true = Gantlog pide cancelarlo.
func (c *Client) Beat(ctx context.Context, jobID string) (bool, error) {
	var r reply
	err := c.do(ctx, c.http, http.MethodPost, "/runner/jobs/"+url.PathEscape(jobID)+"/beat", c.token, nil, http.StatusOK, &r)
	return r.Cancel, err
}

// Log manda el trozo número seq del log; true = cancelar.
func (c *Client) Log(ctx context.Context, jobID string, seq int, text string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch,
		c.base+"/runner/jobs/"+url.PathEscape(jobID)+"/log?seq="+strconv.Itoa(seq), strings.NewReader(text))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	resp, err := c.exchange(c.http, req, c.token)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, c.failure(resp)
	}
	var r reply
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&r)
	return r.Cancel, err
}

// Finish informa cómo terminó.
func (c *Client) Finish(ctx context.Context, jobID string, result Result) error {
	return c.do(ctx, c.http, http.MethodPut, "/runner/jobs/"+url.PathEscape(jobID), c.token, result,
		http.StatusNoContent, nil)
}

// CreateArtifact anuncia el zip de artefactos del trabajo y recibe la URL prefirmada para subirlo.
func (c *Client) CreateArtifact(ctx context.Context, jobID string, sizeBytes int64, sha256 string) (*ArtifactUpload, error) {
	var out ArtifactUpload
	body := map[string]any{"sizeBytes": sizeBytes, "sha256": sha256}
	if err := c.do(ctx, c.http, http.MethodPost, "/runner/jobs/"+url.PathEscape(jobID)+"/artifact", c.token, body,
		http.StatusOK, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ArtifactDone avisa que el zip ya está subido.
func (c *Client) ArtifactDone(ctx context.Context, jobID, artifactID string) error {
	return c.do(ctx, c.http, http.MethodPost,
		"/runner/jobs/"+url.PathEscape(jobID)+"/artifact/"+url.PathEscape(artifactID)+"/done", c.token, nil,
		http.StatusNoContent, nil)
}

// storage habla con el almacenamiento (URLs prefirmadas): sin tope de tiempo propio, lo pone el contexto.
var storage = &http.Client{}

func storageURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return errors.New("gantlog sent an invalid storage URL")
	}
	return nil
}

// Upload sube el archivo a la URL prefirmada con el método y las cabeceras que dio Gantlog; nunca manda el token del
// runner (la URL ya lleva su firma).
func Upload(ctx context.Context, up *ArtifactUpload, path string) error {
	if err := storageURL(up.URL); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	method := up.Method
	if method == "" {
		method = http.MethodPut
	}
	req, err := http.NewRequestWithContext(ctx, method, up.URL, f)
	if err != nil {
		return err
	}
	req.ContentLength = info.Size()
	for k, v := range up.Headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("User-Agent", "gantlog-runner/"+version.Version)
	resp, err := storage.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("storage: upload failed with status %d", resp.StatusCode)
	}
	return nil
}

// Download baja una URL prefirmada a w, como mucho limit bytes (sin el token del runner). Devuelve cuántos bajó; si
// el archivo pasa de limit, error.
func Download(ctx context.Context, rawURL string, w io.Writer, limit int64) (int64, error) {
	if err := storageURL(rawURL); err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "gantlog-runner/"+version.Version)
	resp, err := storage.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("storage: download failed with status %d", resp.StatusCode)
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return n, err
	}
	if n > limit {
		return n, fmt.Errorf("storage: download is larger than %d bytes", limit)
	}
	return n, nil
}

func (c *Client) do(ctx context.Context, hc *http.Client, method, path, token string, body any, want int, out any) error {
	resp, err := c.send(ctx, hc, method, path, token, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		return c.failure(resp)
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
	}
	return nil
}

func (c *Client) send(ctx context.Context, hc *http.Client, method, path, token string, body any) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.exchange(hc, req, token)
}

func (c *Client) exchange(hc *http.Client, req *http.Request, token string) (*http.Response, error) {
	req.Header.Set(VersionHeader, version.Version)
	req.Header.Set("User-Agent", "gantlog-runner/"+version.Version)
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return hc.Do(req)
}

func (c *Client) failure(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return ErrUnauthorized
	case http.StatusUpgradeRequired:
		var u UpgradeError
		_ = json.Unmarshal(body, &u)
		return &u
	case http.StatusTooManyRequests:
		return fmt.Errorf("gantlog: too many failed attempts from this address, retry after %s s", resp.Header.Get("Retry-After"))
	}
	var problem struct {
		Title  string `json:"title"`
		Detail string `json:"detail"`
	}
	if json.Unmarshal(body, &problem) == nil && (problem.Detail != "" || problem.Title != "") {
		return fmt.Errorf("gantlog: %d %s %s", resp.StatusCode, problem.Title, problem.Detail)
	}
	return fmt.Errorf("gantlog: unexpected status %d", resp.StatusCode)
}
