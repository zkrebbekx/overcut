package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	. "github.com/smartystreets/goconvey/convey"

	"github.com/zkrebbekx/overcut/internal/dataset"
	"github.com/zkrebbekx/overcut/internal/engine"
	"github.com/zkrebbekx/overcut/rules"
)

func TestHandler(t *testing.T) {
	Convey("Given a server on the committed season with a web UI", t, func() {
		d, err := dataset.Load("../../data/season2026.json")
		So(err, ShouldBeNil)
		ui := fstest.MapFS{"index.html": {Data: []byte("<html>app</html>")}, "app.js": {Data: []byte("js")}}
		srv := httptest.NewServer(New(engine.New(d, rules.Default()), "", ui).Handler())
		defer srv.Close()

		do := func(method, path, body string) (int, string) {
			req, err := http.NewRequestWithContext(context.Background(), method, srv.URL+path, strings.NewReader(body))
			So(err, ShouldBeNil)
			req.Header.Set("Content-Type", "application/json")
			resp, err := srv.Client().Do(req)
			So(err, ShouldBeNil)
			defer func() { _ = resp.Body.Close() }()
			b, err := io.ReadAll(resp.Body)
			So(err, ShouldBeNil)
			return resp.StatusCode, string(b)
		}
		get := func(path string) (int, string) { return do(http.MethodGet, path, "") }
		post := func(path, body string) (int, string) { return do(http.MethodPost, path, body) }

		Convey("When the season is read", func() {
			code, body := get("/api/season")
			Convey("Then the response is indented JSON with a final newline", func() {
				So(code, ShouldEqual, http.StatusOK)
				So(body, ShouldStartWith, "{\n \"season\": 2026")
				So(body, ShouldEndWith, "}\n")
			})
		})

		Convey("When a finished round is projected with a seed", func() {
			code, body := get("/api/project?round=5&sims=200&seed=7&quali=VER,NOR")
			Convey("Then the projection uses the given qualifying order", func() {
				So(code, ShouldEqual, http.StatusOK)
				var v engine.ProjectionView
				So(json.Unmarshal([]byte(body), &v), ShouldBeNil)
				So(v.Round, ShouldEqual, 5)
				So(v.Conditions.Quali, ShouldResemble, []string{"VER", "NOR"})
			})
		})

		Convey("When the next round is projected after the season", func() {
			code, body := get("/api/project")
			Convey("Then the response is a 400 with the error", func() {
				So(code, ShouldEqual, http.StatusBadRequest)
				So(body, ShouldEqual, `{"error":"the season is complete; pass a round"}`+"\n")
			})
		})

		Convey("When a round is optimized and reviewed", func() {
			oc, _ := post("/api/optimize", `{"round":5,"sims":200,"top":1}`)
			rc, _ := post("/api/review", `{"round":5,"sims":200}`)
			hc, _ := get("/api/hindsight?round=5&top=1")
			Convey("Then each response is a 200", func() {
				So(oc, ShouldEqual, http.StatusOK)
				So(rc, ShouldEqual, http.StatusOK)
				So(hc, ShouldEqual, http.StatusOK)
			})
		})

		Convey("When a request has a bad body or an unknown round", func() {
			oc, ob := post("/api/optimize", `{`)
			rc, _ := post("/api/review", `{`)
			hc, _ := get("/api/hindsight?round=99")
			ec, _ := post("/api/optimize", `{"round":99}`)
			vc, _ := post("/api/review", `{"round":99}`)
			Convey("Then each response is a 400", func() {
				So(oc, ShouldEqual, http.StatusBadRequest)
				So(ob, ShouldContainSubstring, "bad request body")
				So(rc, ShouldEqual, http.StatusBadRequest)
				So(hc, ShouldEqual, http.StatusBadRequest)
				So(ec, ShouldEqual, http.StatusBadRequest)
				So(vc, ShouldEqual, http.StatusBadRequest)
			})
		})

		Convey("When the rules and the prices are read", func() {
			rc, _ := get("/api/rules")
			pc, _ := get("/api/prices")
			Convey("Then each response is a 200", func() {
				So(rc, ShouldEqual, http.StatusOK)
				So(pc, ShouldEqual, http.StatusOK)
			})
		})

		Convey("When a client route and a file of the web UI are read", func() {
			_, page := get("/team/42")
			_, js := get("/app.js")
			Convey("Then the route serves the app and the file serves itself", func() {
				So(page, ShouldEqual, "<html>app</html>")
				So(js, ShouldEqual, "js")
			})
		})
	})
}

func TestWriteJSON(t *testing.T) {
	Convey("Given a value that cannot encode as JSON", t, func() {
		w := httptest.NewRecorder()
		writeJSON(w, map[string]any{"f": func() {}})
		Convey("Then the response is a 500 with the error", func() {
			So(w.Code, ShouldEqual, http.StatusInternalServerError)
			So(w.Body.String(), ShouldContainSubstring, `"error":"json: unsupported type`)
		})
	})
}

func TestQueryUint(t *testing.T) {
	Convey("Given seed parameters", t, func() {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/?a=18446744073709551615&b=-1", http.NoBody)
		Convey("Then a full uint64 parses and a negative value takes the default", func() {
			So(queryUint(r, "a", 0), ShouldEqual, uint64(18446744073709551615))
			So(queryUint(r, "b", 9), ShouldEqual, 9)
		})
	})
}
