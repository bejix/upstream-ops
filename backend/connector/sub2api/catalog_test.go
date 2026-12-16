package sub2api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bejix/upstream-ops/backend/connector"
)

func newCatalogServer(t *testing.T, settings string, routes map[string]string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/settings/public", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"message":"ok","data":` + settings + `}`))
	})
	for path, data := range routes {
		data := data
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok" {
				t.Errorf("%s: missing session auth", r.URL.Path)
			}
			_, _ = w.Write([]byte(`{"code":0,"message":"ok","data":` + data + `}`))
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func findCatalogModel(cat *connector.Catalog, name string) *connector.CatalogModel {
	for i := range cat.Models {
		if cat.Models[i].Name == name {
			return &cat.Models[i]
		}
	}
	return nil
}

func TestGetCatalogFromModelPlaza(t *testing.T) {
	srv := newCatalogServer(t, `{"model_plaza_enabled":true}`, map[string]string{
		"/api/v1/model-plaza": `{"description":"","groups":[
			{"id":1,"name":"claude-pro","platform":"anthropic","rate_multiplier":1.5,"user_rate_multiplier":0.8,"models":[
				{"name":"claude-sonnet","platform":"anthropic","pricing":{"billing_mode":"token","input_price":0.000003,"output_price":0.000015}}]},
			{"id":2,"name":"mix","platform":"composite","rate_multiplier":2,"models":[
				{"name":"claude-sonnet","platform":"anthropic"},
				{"name":"img","platform":"openai","pricing":{"per_request_price":0.04}}]},
			{"id":2,"name":"mix","platform":"composite","rate_multiplier":2,"models":[{"name":"img","platform":"openai"}]}
		]}`,
	})
	cat, err := New().GetCatalog(context.Background(), &connector.Channel{SiteURL: srv.URL}, &connector.AuthSession{AccessToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if cat.Capability != connector.CatalogCapabilityGroupModels || cat.Degrade != connector.CatalogDegradeNone {
		t.Fatalf("capability=%s degrade=%s", cat.Capability, cat.Degrade)
	}
	if len(cat.Groups) != 2 {
		t.Fatalf("groups = %+v, want deduped by id", cat.Groups)
	}
	if g := cat.Groups[0]; g.Name != "claude-pro" || g.Ratio != 0.8 || !g.HasRatio || g.ModelCount != 1 {
		t.Fatalf("group[0] = %+v, want user rate 0.8", g)
	}
	if g := cat.Groups[1]; g.Name != "mix" || g.ModelCount != 2 {
		t.Fatalf("group[1] = %+v", g)
	}
	sonnet := findCatalogModel(cat, "claude-sonnet")
	if sonnet == nil || len(sonnet.Groups) != 2 || sonnet.BillingBrief != "入 $3 · 出 $15 /M" {
		t.Fatalf("sonnet = %+v", sonnet)
	}
	if img := findCatalogModel(cat, "img"); img == nil || len(img.Groups) != 1 || img.BillingBrief != "按次 $0.04" {
		t.Fatalf("img = %+v", img)
	}
}

func TestGetCatalogFromAvailableChannels(t *testing.T) {
	srv := newCatalogServer(t, `{"available_channels_enabled":true}`, map[string]string{
		"/api/v1/channels/available": `[{"name":"c1","platforms":[
			{"platform":"openai","groups":[{"id":5,"name":"gpt","rate_multiplier":1}],"supported_models":[{"name":"gpt-5","platform":"openai"}]}]},
			{"name":"c2","platforms":[
			{"platform":"openai","groups":[{"id":5,"name":"gpt","rate_multiplier":1}],"supported_models":[{"name":"gpt-5-mini","platform":"openai"},{"name":"gpt-5","platform":"openai"}]}]}]`,
	})
	cat, err := New().GetCatalog(context.Background(), &connector.Channel{SiteURL: srv.URL}, &connector.AuthSession{AccessToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Groups) != 1 || cat.Groups[0].ModelCount != 2 || len(cat.Models) != 2 {
		t.Fatalf("catalog = %+v", cat)
	}
}

func TestGetCatalogDegradesWhenFeaturesOff(t *testing.T) {
	srv := newCatalogServer(t, `{"model_plaza_enabled":false,"available_channels_enabled":false}`, nil)
	cat, err := New().GetCatalog(context.Background(), &connector.Channel{SiteURL: srv.URL}, &connector.AuthSession{AccessToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if cat.Degrade != connector.CatalogDegradeNoPricingAPI || cat.DegradeMessage == "" {
		t.Fatalf("catalog = %+v", cat)
	}
}

func TestGetCatalogPlazaRequiresAuth(t *testing.T) {
	srv := newCatalogServer(t, `{"model_plaza_enabled":true,"model_plaza_require_auth":true}`, nil)
	cat, err := New().GetCatalog(context.Background(), &connector.Channel{SiteURL: srv.URL}, nil)
	if err == nil || cat.Degrade != connector.CatalogDegradeFetchFailed {
		t.Fatalf("cat=%+v err=%v", cat, err)
	}
}
