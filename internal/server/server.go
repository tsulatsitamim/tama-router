package server

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"

	"github.com/tsulatsitamim/tama-router/internal/admin"
	"github.com/tsulatsitamim/tama-router/internal/proxy"
)

//go:embed all:static
var staticFS embed.FS

type Server struct {
	Admin *admin.Handler
	Proxy *proxy.Handler
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Admin API
	mux.HandleFunc("/admin/api/login", s.Admin.Login)
	mux.HandleFunc("/admin/api/logout", method("POST", s.Admin.Logout))
	mux.HandleFunc("/admin/api/status", s.Admin.Auth(s.Admin.Status))
	mux.HandleFunc("/admin/api/setup", s.Admin.Auth(s.Admin.Setup))
	mux.HandleFunc("/admin/api/accounts", s.Admin.Auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			s.Admin.ListAccounts(w, r)
			return
		}
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}))
	mux.HandleFunc("/admin/api/accounts/", s.Admin.Auth(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/admin/api/accounts/")
		if strings.HasSuffix(path, "/toggle") && r.Method == http.MethodPost {
			s.Admin.ToggleAccount(w, r)
			return
		}
		if r.Method == http.MethodPatch || r.Method == http.MethodPut {
			s.Admin.RenameAccount(w, r)
			return
		}
		if r.Method == http.MethodDelete {
			s.Admin.DeleteAccount(w, r)
			return
		}
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}))
	mux.HandleFunc("/admin/api/oauth/start", s.Admin.Auth(s.Admin.StartOAuth))
	mux.HandleFunc("/admin/api/oauth/complete", s.Admin.Auth(s.Admin.CompleteOAuth))
	mux.HandleFunc("/admin/api/quota/refresh", s.Admin.Auth(s.Admin.RefreshQuota))
	mux.HandleFunc("/admin/api/routing", s.Admin.Auth(s.Admin.RoutingSettings))
	mux.HandleFunc("/admin/api/routing/test", s.Admin.Auth(method("POST", s.Admin.TestRouting)))
	mux.HandleFunc("/admin/api/keys", s.Admin.Auth(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			s.Admin.ListKeys(w, r)
		case http.MethodPost:
			s.Admin.CreateKey(w, r)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}))
	mux.HandleFunc("/admin/api/keys/", s.Admin.Auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			s.Admin.DeleteKey(w, r)
			return
		}
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}))

	// Proxy API
	mux.HandleFunc("/v1/messages", method("POST", s.Proxy.ClaudeMessages))
	mux.HandleFunc("/v1/messages/count_tokens", method("POST", s.Proxy.ClaudeCountTokens))
	mux.HandleFunc("/v1/responses", method("POST", s.Proxy.CodexResponses))
	mux.HandleFunc("/v1/responses/compact", method("POST", s.Proxy.CodexCompact))
	mux.HandleFunc("/v1/models", method("GET", s.Proxy.Models))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	// Static UI
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err)
	}
	fileServer := http.FileServer(http.FS(sub))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/", "/index.html":
			b, err := staticFS.ReadFile("static/index.html")
			if err != nil {
				http.Error(w, "ui missing", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(b)
			return
		default:
			if strings.HasPrefix(r.URL.Path, "/admin/api") || strings.HasPrefix(r.URL.Path, "/v1/") || r.URL.Path == "/healthz" {
				http.NotFound(w, r)
				return
			}
			fileServer.ServeHTTP(w, r)
		}
	})

	return mux
}

func method(m string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != m && !(m == "GET" && r.Method == http.MethodHead) {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h(w, r)
	}
}
