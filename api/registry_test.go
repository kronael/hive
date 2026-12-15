package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kronael/hive/auth"
	"github.com/kronael/hive/auth/authtest"
)

const (
	digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	domain = "hive.test"
)

func TestRegistry(t *testing.T) {
	iss := authtest.NewIssuer()
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(iss.JWKS())
	}))
	t.Cleanup(jwks.Close)
	verifier, err := auth.NewVerifier(jwks.URL, domain)
	if err != nil {
		t.Fatal(err)
	}
	handler := registryVerdict(verifier)
	token := func(folder string, scope ...string) string {
		return iss.Token("user:x", folder, domain, scope, time.Hour)
	}
	push := token("acme/team", "images:write")

	cases := []struct {
		name   string
		method string
		uri    string
		ct     string
		token  string
		want   int
	}{
		{"base", "GET", "/v2/", "", push, 200},
		{"manifest", "GET", "/v2/acme/team/app/manifests/v1", "", push, 200},
		{"200 char repository", "PUT", "/v2/acme/team/" + strings.Repeat("a", 190) + "/manifests/1", "", push, 200},
		{"201 char repository", "PUT", "/v2/acme/team/" + strings.Repeat("a", 191) + "/manifests/1", "", push, 403},
		{"manifest digest", "HEAD", "/v2/acme/team/app/manifests/" + digest, "", push, 200},
		{"name holding a route word", "GET", "/v2/a/blobs/b/manifests/1", "", token("a/blobs", "images:write"), 200},
		{"name holding a route word, other owner", "GET", "/v2/a/blobs/b/manifests/1", "", push, 403},
		{"owner itself", "GET", "/v2/acme/team/manifests/v1", "", push, 403},
		{"child folder name as repository", "PUT", "/v2/acme/team/app/manifests/1", "", token("acme/team/app", "images:write"), 403},
		{"deeper repository", "GET", "/v2/acme/team/app/x/manifests/v1", "", push, 403},
		{"mount from deeper", "POST", "/v2/acme/team/a/blobs/uploads/?from=acme/team/b/c", "", push, 403},
		{"blob", "GET", "/v2/acme/team/app/blobs/" + digest, "", push, 200},
		{"upload start", "POST", "/v2/acme/team/app/blobs/uploads/", "", push, 200},
		{"upload chunk", "PATCH", "/v2/acme/team/app/blobs/uploads/0a1b-2c", "application/octet-stream", push, 200},
		{"upload finish", "PUT", "/v2/acme/team/app/blobs/uploads/0a1b?digest=" + digest, "", push, 200},
		{"tags", "GET", "/v2/acme/team/app/tags/list?n=5", "", push, 200},
		{"upper-case tag", "GET", "/v2/acme/team/app/manifests/V1", "", push, 200},
		{"mount from own", "POST", "/v2/acme/team/a/blobs/uploads/?mount=" + digest + "&from=acme/team/b", "", push, 200},
		{"no credentials", "GET", "/v2/", "", "", 401},
		{"bad token", "GET", "/v2/", "", "x.y.z", 401},
		{"wrong audience", "GET", "/v2/", "", iss.Token("u", "acme/team", "other", []string{"images:write"}, time.Hour), 401},
		{"jobs scope alone", "GET", "/v2/", "", token("acme/team", "jobs:write"), 403},
		{"no owner", "GET", "/v2/", "", token("", "images:write"), 403},
		{"other owner", "GET", "/v2/acme/other/manifests/v1", "", push, 403},
		{"parent of owner", "GET", "/v2/acme/manifests/v1", "", push, 403},
		{"prefix sibling", "GET", "/v2/acme/teammate/app/manifests/v1", "", push, 403},
		{"catalog", "GET", "/v2/_catalog", "", push, 403},
		{"unknown path", "GET", "/v2/acme/team/app/other", "", push, 403},
		{"not v2", "GET", "/health", "", push, 403},
		{"no uri", "GET", "", "", push, 403},
		{"mount from other", "POST", "/v2/acme/team/a/blobs/uploads/?mount=" + digest + "&from=acme/other", "", push, 403},
		{"mount from prefix sibling", "POST", "/v2/acme/team/a/blobs/uploads/?mount=" + digest + "&from=acme/teammate", "", push, 403},
		{"mount second from", "POST", "/v2/acme/team/a/blobs/uploads/?from=acme/team/b&from=acme/other", "", push, 403},
		{"form body", "POST", "/v2/acme/team/a/blobs/uploads/", "application/x-www-form-urlencoded", push, 403},
		{"form body parameters", "POST", "/v2/acme/team/a/blobs/uploads/", "Application/X-WWW-Form-Urlencoded; charset=utf-8", push, 403},
		{"multipart body", "POST", "/v2/acme/team/a/blobs/uploads/", "multipart/form-data; boundary=x", push, 403},
		{"dot dot", "GET", "/v2/acme/team/../other/manifests/v1", "", push, 403},
		{"dot dot to other owner", "GET", "/v2/acme/team/a/../../other/manifests/v1", "", push, 403},
		{"encoded slash", "GET", "/v2/acme%2fother/manifests/v1", "", push, 403},
		{"encoded dot dot", "GET", "/v2/acme/team/%2e%2e/other/manifests/v1", "", push, 403},
		{"upper-case repository", "GET", "/v2/acme/team/App/manifests/v1", "", push, 403},
		{"double slash", "GET", "/v2/acme/team//app/manifests/v1", "", push, 403},
		{"bad digest", "GET", "/v2/acme/team/app/blobs/sha256:zz", "", push, 403},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/internal/registry", nil)
			req.Header.Set("X-Forwarded-Method", c.method)
			req.Header.Set("X-Forwarded-Uri", c.uri)
			req.Header.Set("Content-Type", c.ct)
			if c.token != "" {
				req.SetBasicAuth("hive", c.token)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Fatalf("got %d, want %d", rec.Code, c.want)
			}
			if c.want == 401 && rec.Header().Get("WWW-Authenticate") != `Basic realm="hive"` {
				t.Fatalf("challenge %q", rec.Header().Get("WWW-Authenticate"))
			}
		})
	}
}
