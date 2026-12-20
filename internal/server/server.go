// Package server wires the routes and the middleware.
package server

import (
	"log/slog"
	"net/http"
	"regexp"

	"commons-api/internal/auth"
	"commons-api/internal/httpx"
	"commons-api/internal/identity"
	"commons-api/internal/users"
)

// Deps are what the server needs from outside.
type Deps struct {
	Verifier     auth.Verifier
	Users        identity.Store
	EmailPattern *regexp.Regexp
	Logger       *slog.Logger
}

// New builds the HTTP handler. Add each new endpoint here, behind
// authn(auth.RequireAuth(...)), or behind auth.RequireOnboarded for every
// endpoint outside /users/me.
func New(d Deps) http.Handler {
	log := d.Logger
	if log == nil {
		log = slog.Default()
	}
	authn := auth.Authenticate(auth.Options{
		Verifier:     d.Verifier,
		Users:        d.Users,
		EmailPattern: d.EmailPattern,
		Logger:       log,
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, r, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.Handle("GET /api/v1/users/me", authn(auth.RequireAuth(http.HandlerFunc(users.GetMe))))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteProblem(w, r, httpx.NotFound, "No such endpoint.", nil)
	})

	return httpx.Chain(mux,
		httpx.RequestID,
		httpx.AccessLog(log),
		httpx.Recover(log),
	)
}
