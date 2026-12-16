package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bejix/upstream-ops/backend/modeleval"
	"github.com/bejix/upstream-ops/backend/storage"
	"github.com/gin-gonic/gin"
)

func newModelEvalPreviewRouter(t *testing.T) (*gin.Engine, *storage.ModelEvals) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db := openTestDB(t)
	store := storage.NewModelEvals(db)
	runner := modeleval.NewRunner(modeleval.RunnerDeps{Store: store})
	t.Cleanup(func() { runner.Shutdown(time.Second) })
	r := gin.New()
	api := r.Group("/api")
	api.Use(func(c *gin.Context) { c.Set("authSubject", "tester"); c.Next() })
	registerModelEvals(api, &Deps{ModelEvals: store, ModelEvalRunner: runner})
	return r, store
}

func createPreviewResult(t *testing.T, store *storage.ModelEvals, output, status string, needsReview bool) *storage.ModelEvalResult {
	t.Helper()
	run := &storage.ModelEvalRun{Trigger: storage.ModelEvalTriggerManual, Status: storage.ModelEvalRunSucceeded, Total: 1, Done: 1}
	if err := store.CreateRun(run); err != nil {
		t.Fatal(err)
	}
	res := &storage.ModelEvalResult{
		RunID: run.ID, CaseKey: modeleval.PelicanCaseKey, Model: "m", Protocol: "chat",
		Status: status, NeedsReview: needsReview, OutputText: output,
	}
	if err := store.CreateResult(res); err != nil {
		t.Fatal(err)
	}
	return res
}

func TestModelEvalPreview_HeadersAndSandbox(t *testing.T) {
	r, store := newModelEvalPreviewRouter(t)
	res := createPreviewResult(t, store, "```html\n<!doctype html><html><head><title>p</title></head><body>"+
		"<script>parent.document.title='pwned'</script><svg><circle r=\"3\"/></svg></body></html>\n```",
		storage.ModelEvalResultPendingReview, true)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/model-evals/results/%d/preview", res.ID), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	h := w.Header()
	if got := h.Get("Content-Security-Policy"); got != "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; frame-ancestors 'self'" {
		t.Fatalf("CSP=%q", got)
	}
	if h.Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(h.Get("Content-Type"), "text/html") || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("headers=%v", h)
	}
	body := w.Body.String()
	if !strings.Contains(body, `<iframe sandbox="" `) || !strings.Contains(body, "srcdoc=") {
		t.Fatalf("wrapper must embed via sandbox=\"\" srcdoc:\n%s", body)
	}
	for _, bad := range []string{"allow-scripts", "allow-same-origin", "allow-forms", "allow-top-navigation", "pwned", "<script", "```"} {
		if strings.Contains(body, bad) {
			t.Fatalf("preview contains %q:\n%s", bad, body)
		}
	}
	if !strings.Contains(body, "&lt;svg") {
		t.Fatalf("model HTML should be escaped inside srcdoc:\n%s", body)
	}

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/model-evals/results/9999/preview", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing result status=%d", w.Code)
	}
}

func TestModelEvalReviewAPI(t *testing.T) {
	r, store := newModelEvalPreviewRouter(t)
	res := createPreviewResult(t, store, "<html><body style=\"x\"></body></html>", storage.ModelEvalResultPendingReview, true)
	plain := createPreviewResult(t, store, "text", storage.ModelEvalResultFail, false)

	do := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	w := do(http.MethodGet, "/api/model-evals/reviews/pending", nil)
	var list struct {
		Items []storage.ModelEvalResult `json:"items"`
		Total int64                     `json:"total"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if w.Code != http.StatusOK || list.Total != 1 || list.Items[0].ID != res.ID {
		t.Fatalf("pending list %d: %s", w.Code, w.Body.String())
	}

	if w := do(http.MethodPost, fmt.Sprintf("/api/model-evals/results/%d/review", plain.ID), map[string]any{"passed": true}); w.Code != http.StatusBadRequest {
		t.Fatalf("non-reviewable status=%d", w.Code)
	}
	if w := do(http.MethodPost, fmt.Sprintf("/api/model-evals/results/%d/review", res.ID), map[string]any{"passed": true, "score": 0}); w.Code != http.StatusBadRequest {
		t.Fatalf("score 0 status=%d", w.Code)
	}
	w = do(http.MethodPost, fmt.Sprintf("/api/model-evals/results/%d/review", res.ID), map[string]any{"passed": true, "score": 4, "note": "不错"})
	var got storage.ModelEvalResult
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != http.StatusOK || got.Status != storage.ModelEvalResultPass || got.ReviewedBy != "tester" || got.ReviewScore == nil || *got.ReviewScore != 4 {
		t.Fatalf("review %d: %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPost, fmt.Sprintf("/api/model-evals/results/%d/review", res.ID), map[string]any{"passed": false}); w.Code != http.StatusConflict {
		t.Fatalf("double review status=%d", w.Code)
	}
	if run, _ := store.FindRun(res.RunID); run.Passed != 1 || run.PendingReview != 0 {
		t.Fatalf("run recount=%+v", run)
	}
	w = do(http.MethodDelete, fmt.Sprintf("/api/model-evals/results/%d/review", res.ID), nil)
	got = storage.ModelEvalResult{}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != http.StatusOK || got.Status != storage.ModelEvalResultPendingReview || got.ReviewedBy != "" {
		t.Fatalf("undo %d: %s", w.Code, w.Body.String())
	}

	w = do(http.MethodGet, "/api/model-evals/summary", nil)
	var sum struct {
		Pending int64 `json:"pending_review_total"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &sum)
	if sum.Pending != 1 {
		t.Fatalf("summary pending=%s", w.Body.String())
	}

	w = do(http.MethodGet, "/api/model-evals/fingerprint/data", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "license_note") {
		t.Fatalf("fingerprint data %d: %s", w.Code, w.Body.String())
	}
}
