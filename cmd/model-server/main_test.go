package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type stubPredictor struct {
	res Result
	err error
}

func (s stubPredictor) Predict(_ context.Context, _ string) (Result, error) {
	return s.res, s.err
}

func writeTempModel(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "model.txt")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp model: %v", err)
	}
	return path
}

func TestLoadKeywordModel(t *testing.T) {
	t.Run("parses version comments blanks and keywords", func(t *testing.T) {
		path := writeTempModel(t, "# version: v2\n# comment\n\n  广告  \n返现\n")
		p, err := loadKeywordModel(path)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p.version != "v2" {
			t.Fatalf("version = %q, want %q", p.version, "v2")
		}
		want := []string{"广告", "返现"}
		if !slices.Equal(p.keywords, want) {
			t.Fatalf("keywords = %v, want %v", p.keywords, want)
		}
	})

	t.Run("defaults version to unknown", func(t *testing.T) {
		path := writeTempModel(t, "刷单\n")
		p, err := loadKeywordModel(path)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p.version != "unknown" {
			t.Fatalf("version = %q, want %q", p.version, "unknown")
		}
	})

	t.Run("rejects empty keyword list", func(t *testing.T) {
		path := writeTempModel(t, "# version: v1\n# only comments\n\n")
		if _, err := loadKeywordModel(path); err == nil {
			t.Fatal("expected error for model with no keywords, got nil")
		}
	})

	t.Run("returns error for missing file", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "does-not-exist.txt")
		if _, err := loadKeywordModel(missing); err == nil {
			t.Fatal("expected error for missing file, got nil")
		}
	})
}

func TestKeywordPredictorPredict(t *testing.T) {
	p := &keywordPredictor{
		version:  "v2",
		keywords: []string{"广告", "返现"},
	}

	cases := []struct {
		name      string
		text      string
		wantLabel string
		wantScore float64
	}{
		{name: "rejects matching keyword", text: "好评返现", wantLabel: "reject", wantScore: 1.0},
		{name: "approves clean text", text: "东西很好用", wantLabel: "approve", wantScore: 0.0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := p.Predict(context.Background(), tc.text)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			want := Result{Label: tc.wantLabel, Score: tc.wantScore, ModelVersion: "v2"}
			if got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestPredictHandler(t *testing.T) {
	const predictPath = "/predict"

	t.Run("returns prediction JSON", func(t *testing.T) {
		want := Result{Label: "reject", Score: 1.0, ModelVersion: "v2"}
		h := predictHandler(stubPredictor{res: want})

		req := httptest.NewRequest(http.MethodPost, predictPath, strings.NewReader(`{"text":"好评返现"}`))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("Content-Type = %q, want %q", ct, "application/json")
		}
		var got Result
		if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	badBodies := []struct {
		name string
		body string
	}{
		{name: "invalid JSON", body: `{bad`},
		{name: "empty text", body: `{"text":""}`},
	}
	for _, tc := range badBodies {
		t.Run(tc.name, func(t *testing.T) {
			h := predictHandler(stubPredictor{})
			req := httptest.NewRequest(http.MethodPost, predictPath, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
			}
		})
	}

	t.Run("returns 500 on predictor error", func(t *testing.T) {
		h := predictHandler(stubPredictor{err: errors.New("boom")})
		req := httptest.NewRequest(http.MethodPost, predictPath, strings.NewReader(`{"text":"hi"}`))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
		}
	})
}

func TestGetenv(t *testing.T) {
	const key = "MODEL_SERVER_TEST_KEY"
	t.Setenv(key, "custom")
	if got := getenv(key, "default"); got != "custom" {
		t.Fatalf("getenv(set) = %q, want %q", got, "custom")
	}

	t.Setenv(key, "")
	if got := getenv(key, "default"); got != "default" {
		t.Fatalf("getenv(empty) = %q, want %q", got, "default")
	}
}
