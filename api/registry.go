package api

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/kronael/hive/auth"
)

const (
	repoName   = `([a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*)`
	digestExpr = `[A-Za-z][A-Za-z0-9]*(?:[-_+.][A-Za-z][A-Za-z0-9]*)*:[0-9a-fA-F]{32,}`
	tagExpr    = `[\w][\w.-]{0,127}`
	uuidExpr   = `[a-zA-Z0-9=_-]+`
)

var registryRoute = regexp.MustCompile(`^/v2/` + repoName + `/(?:` +
	`tags/list` +
	`|manifests/(?:` + tagExpr + `|` + digestExpr + `)` +
	`|blobs/(?:` + digestExpr + `|uploads/(?:` + uuidExpr + `)?)` +
	`)$`)

// the route is anchored on its fixed tail, so the leftmost-first match
// captures the name as distribution's router does
var registryName = regexp.MustCompile(`^/v2/` + repoName + `/(?:tags/|manifests/|blobs/)`)

func registryVerdict(v *auth.Verifier) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, token, ok := r.BasicAuth()
		if !ok {
			challenge(w)
			return
		}
		caller, err := v.Verify(r.Context(), token)
		if err != nil {
			if errors.Is(err, auth.ErrNoOwner) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			challenge(w)
			return
		}
		if !auth.HasScope(caller.Scope, "images", "write") || !registryAllows(r, caller.Owner) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}

func challenge(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="hive"`)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

func registryAllows(r *http.Request, owner string) bool {
	u, err := url.ParseRequestURI(r.Header.Get("X-Forwarded-Uri"))
	if err != nil || strings.Contains(u.EscapedPath(), "%") {
		return false
	}
	switch r.Header.Get("X-Forwarded-Method") {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
		ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
		switch strings.ToLower(strings.TrimSpace(ct)) {
		case "application/x-www-form-urlencoded", "multipart/form-data":
			return false
		}
	}
	for _, from := range u.Query()["from"] {
		if !auth.Owns(owner, from) {
			return false
		}
	}
	if u.Path == "/v2/" {
		return true
	}
	if !registryRoute.MatchString(u.Path) {
		return false
	}
	return auth.Owns(owner, registryName.FindStringSubmatch(u.Path)[1])
}
