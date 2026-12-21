// Package server exposes the engine as a local JSON API and serves the
// embedded web UI.
package server

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"strconv"
	"strings"

	"github.com/zkrebbekx/overcut/internal/dataset"
	"github.com/zkrebbekx/overcut/internal/engine"
)

// Server routes HTTP requests to the engine.
type Server struct {
	engine   *engine.Engine
	dataPath string
	ui       fs.FS
}

// New returns a Server. ui is the built web app; nil disables the UI.
func New(eng *engine.Engine, dataPath string, ui fs.FS) *Server {
	return &Server{engine: eng, dataPath: dataPath, ui: ui}
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/season", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.engine.Season()) })
	mux.HandleFunc("GET /api/rules", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.engine.Rules()) })
	mux.HandleFunc("GET /api/project", s.handleProject)
	mux.HandleFunc("POST /api/optimize", s.handleOptimize)
	mux.HandleFunc("GET /api/prices", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.engine.Prices()) })
	mux.HandleFunc("GET /api/backtest", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.engine.Backtest(queryInt(r, "sims", 3000)))
	})
	mux.HandleFunc("GET /api/hindsight", s.handleHindsight)
	mux.HandleFunc("POST /api/review", s.handleReview)
	mux.HandleFunc("POST /api/sync", s.handleSync)
	if s.ui != nil {
		mux.Handle("/", spaHandler(s.ui))
	}
	return mux
}

// spaHandler serves the built app and falls back to index.html for client
// routes.
func spaHandler(ui fs.FS) http.Handler {
	server := http.FileServer(http.FS(ui))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		if path == "" {
			path = "index.html"
		}
		if _, err := fs.Stat(ui, path); err != nil {
			r.URL.Path = "/"
		}
		server.ServeHTTP(w, r)
	})
}

// writeJSON writes v as an indented JSON body. It encodes v before it
// writes the header, so an encoding failure becomes a 500 response and
// not a truncated body.
func writeJSON(w http.ResponseWriter, v any) {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeBody(w, http.StatusOK, b)
}

// errorBody is the JSON body of an error response.
type errorBody struct {
	Error string `json:"error"`
}

func writeError(w http.ResponseWriter, code int, err error) {
	b, _ := json.Marshal(errorBody{Error: err.Error()}) //nolint:errchkjson // a struct of one string cannot fail to encode.
	writeBody(w, code, b)
}

// writeBody writes a JSON body and a final newline. A write error means
// that the client went away, so it is not reported.
func writeBody(w http.ResponseWriter, code int, b []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(append(b, '\n'))
}

func queryInt(r *http.Request, name string, def int) int {
	if v, err := strconv.Atoi(r.URL.Query().Get(name)); err == nil {
		return v
	}
	return def
}

// queryUint returns a query parameter as an unsigned integer, or def when
// the parameter is absent or not a valid unsigned integer.
func queryUint(r *http.Request, name string, def uint64) uint64 {
	if v, err := strconv.ParseUint(r.URL.Query().Get(name), 10, 64); err == nil {
		return v
	}
	return def
}

func queryList(r *http.Request, name string) []string {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return nil
	}
	return strings.Split(raw, ",")
}

func (s *Server) handleProject(w http.ResponseWriter, r *http.Request) {
	view, err := s.engine.Project(engine.ProjectInput{
		Round: queryInt(r, "round", 0),
		Sims:  queryInt(r, "sims", 0),
		Seed:  queryUint(r, "seed", 0),
		Conditions: engine.Conditions{
			Quali: queryList(r, "quali"), Grid: queryList(r, "grid"),
			Back: queryList(r, "back"), FP3: queryList(r, "fp3"),
		},
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, view)
}

func (s *Server) handleOptimize(w http.ResponseWriter, r *http.Request) {
	var in engine.OptimizeInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("bad request body: %w", err))
		return
	}
	view, err := s.engine.Optimize(in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, view)
}

func (s *Server) handleHindsight(w http.ResponseWriter, r *http.Request) {
	view, err := s.engine.Hindsight(queryInt(r, "round", 0), queryInt(r, "top", 5))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, view)
}

func (s *Server) handleReview(w http.ResponseWriter, r *http.Request) {
	var in engine.ReviewInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("bad request body: %w", err))
		return
	}
	view, err := s.engine.Review(in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, view)
}

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	prev := s.engine.Data()
	d, err := dataset.Sync(r.Context(), prev.Season, &prev)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	if err := dataset.Save(d, s.dataPath); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	s.engine.SetData(d)
	writeJSON(w, s.engine.Season())
}
