package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/E2EGantlog/gantlog-runner/internal/version"
)

func TestProtocol(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		if strings.Contains(r.URL.RawQuery, "grn_") || strings.Contains(r.URL.RawQuery, "grt_") {
			t.Errorf("token in URL: %s", r.URL)
		}
		if r.Header.Get(VersionHeader) != version.Version {
			t.Errorf("missing version header")
		}
		switch {
		case r.URL.Path == "/api/v1/git-ci/nortia/runner/register":
			var body RegisterRequest
			json.NewDecoder(r.Body).Decode(&body)
			if body.Token != "grt_x" || r.Header.Get("Authorization") != "" {
				t.Errorf("register: %+v", body)
			}
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"id":"r1","token":"grn_y"}`)
		case r.Header.Get("Authorization") != "Bearer grn_y":
			w.WriteHeader(http.StatusUnauthorized)
		case strings.HasSuffix(r.URL.Path, "/jobs/request"):
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"j1","name":"build","script":["ls"],"git":{"url":"https://g/x.git","token":"gjt_z","sha":"abc"}}`)
		case strings.HasSuffix(r.URL.Path, "/log"):
			b, _ := io.ReadAll(r.Body)
			if string(b) != "hola\n" || r.URL.Query().Get("seq") != "4" {
				t.Errorf("log %q %s", b, r.URL)
			}
			io.WriteString(w, `{"cancel":true}`)
		case r.Method == http.MethodPut:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	reg, err := New(srv.URL, "nortia", "").Register(ctx, RegisterRequest{Token: "grt_x", Name: "r"})
	if err != nil || reg.Token != "grn_y" {
		t.Fatal(reg, err)
	}
	c := New(srv.URL+"/", "nortia", reg.Token)
	job, err := c.Request(ctx)
	if err != nil || job.Name != "build" || job.Git.Token != "gjt_z" {
		t.Fatal(job, err)
	}
	cancel, err := c.Log(ctx, "j1", 4, "hola\n")
	if err != nil || !cancel {
		t.Fatal(cancel, err)
	}
	if err := c.Finish(ctx, "j1", Result{State: "success"}); err != nil {
		t.Fatal(err)
	}
	if _, err := New(srv.URL, "nortia", "grn_otro").Request(ctx); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
}

func TestUpgradeRequired(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUpgradeRequired)
		io.WriteString(w, `{"minimum":"0.2.0","recommended":"0.3.0"}`)
	}))
	defer srv.Close()
	_, err := New(srv.URL, "x", "grn_y").Request(context.Background())
	var up *UpgradeError
	if !errors.As(err, &up) || up.Minimum != "0.2.0" {
		t.Fatal(err)
	}
}

func TestJobCacheArtifactsFields(t *testing.T) {
	var job Job
	err := json.Unmarshal([]byte(`{"id":"j","repoId":"r1","cache":{"key":"k","paths":[".m2"],"policy":"pull"},
		"artifacts":{"paths":["dist/*.jar"],"when":"always"},
		"dependencies":[{"job":"build","artifactId":"a1","url":"https://s/x","sizeBytes":12,"sha256":"ab"}]}`), &job)
	if err != nil || job.RepoID != "r1" || job.Cache.Policy != "pull" || job.Artifacts.When != "always" ||
		job.Dependencies[0].SizeBytes != 12 || job.Dependencies[0].ArtifactID != "a1" {
		t.Fatal(job, err)
	}
	var old Job
	if err := json.Unmarshal([]byte(`{"id":"j","cache":null,"artifacts":null,"dependencies":null}`), &old); err != nil ||
		old.Cache != nil || old.Artifacts != nil || old.Dependencies != nil {
		t.Fatal(old, err)
	}
}

func TestArtifactProtocol(t *testing.T) {
	var stored []byte
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("token sent to storage")
		}
		switch r.Method {
		case http.MethodPut:
			if r.ContentLength != 5 || r.Header.Get("X-Amz-Meta-Job") != "j1" || r.URL.RawQuery != "sig=1" {
				t.Errorf("upload %d %v %s", r.ContentLength, r.Header, r.URL)
			}
			stored, _ = io.ReadAll(r.Body)
		case http.MethodGet:
			w.Write(stored)
		}
	}))
	defer storage.Close()
	var calls []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer grn_y" || r.Header.Get(VersionHeader) != version.Version {
			t.Errorf("headers %v", r.Header)
		}
		switch r.URL.Path {
		case "/api/v1/git-ci/nortia/runner/jobs/j1/artifact":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			if body["sizeBytes"] != float64(5) || body["sha256"] != "abc" {
				t.Errorf("body %v", body)
			}
			io.WriteString(w, `{"artifactId":"a1","url":"`+storage.URL+`/a1?sig=1","method":"PUT",
				"headers":{"X-Amz-Meta-Job":"j1"},"expiresAt":"2026-12-21T10:00:00Z"}`)
		case "/api/v1/git-ci/nortia/runner/jobs/j1/artifact/a1/done":
			w.WriteHeader(http.StatusNoContent)
		case "/api/v1/git-ci/nortia/runner/jobs/j2/artifact":
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			io.WriteString(w, `{"title":"Storage quota","detail":"the plan storage quota is full"}`)
		}
	}))
	defer api.Close()
	ctx := context.Background()
	c := New(api.URL, "nortia", "grn_y")
	up, err := c.CreateArtifact(ctx, "j1", 5, "abc")
	if err != nil || up.ArtifactID != "a1" || up.Method != "PUT" || up.Headers["X-Amz-Meta-Job"] != "j1" {
		t.Fatal(up, err)
	}
	file := t.TempDir() + "/a.zip"
	os.WriteFile(file, []byte("hola!"), 0o600)
	if err := Upload(ctx, up, file); err != nil || string(stored) != "hola!" {
		t.Fatal(err, string(stored))
	}
	if err := c.ArtifactDone(ctx, "j1", "a1"); err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	if n, err := Download(ctx, storage.URL+"/a1", &buf, 5); err != nil || n != 5 || buf.String() != "hola!" {
		t.Fatal(n, err)
	}
	if _, err := Download(ctx, storage.URL+"/a1", io.Discard, 4); err == nil {
		t.Fatal("expected size error")
	}
	if _, err := Download(ctx, "file:///etc/passwd", io.Discard, 4); err == nil {
		t.Fatal("expected URL error")
	}
	if _, err := c.CreateArtifact(ctx, "j2", 5, "abc"); err == nil || !strings.Contains(err.Error(), "quota is full") {
		t.Fatal(err)
	}
	if len(calls) != 3 {
		t.Fatal(calls)
	}
}
