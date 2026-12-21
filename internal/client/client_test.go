package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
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
