package jolpica

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestClientPaging(t *testing.T) {
	Convey("Given an endpoint whose round spans two pages", t, func() {
		offsets := []string{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			offset := r.URL.Query().Get("offset")
			offsets = append(offsets, offset)
			switch offset {
			case "0":
				_, _ = io.WriteString(w, `{"MRData":{"total":"150","RaceTable":{"Races":[{"season":"2026","round":"1","Results":[{"position":"1"}]}]}}}`)
			case "100":
				_, _ = io.WriteString(w, `{"MRData":{"total":"150","RaceTable":{"Races":[{"season":"2026","round":"1","Results":[{"position":"2"}]},{"season":"2026","round":"2","Results":[{"position":"1"}]}]}}}`)
			}
		}))
		defer srv.Close()
		c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}

		Convey("When the results are fetched", func() {
			races, err := c.Results(context.Background(), 2026)
			Convey("Then the rows of one round merge into one race", func() {
				So(err, ShouldBeNil)
				So(offsets, ShouldResemble, []string{"0", "100"})
				So(races, ShouldHaveLength, 2)
				So(races[0].Results, ShouldHaveLength, 2)
				So(races[0].Results[1].Position, ShouldEqual, "2")
				So(races[1].Round, ShouldEqual, "2")
			})
		})
	})

	Convey("Given an endpoint that fails", t, func() {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer srv.Close()
		c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}
		Convey("When the schedule is fetched", func() {
			_, err := c.Schedule(context.Background(), 2026)
			Convey("Then the error carries ErrStatus and the status code", func() {
				So(errors.Is(err, ErrStatus), ShouldBeTrue)
				So(err.Error(), ShouldContainSubstring, "status 429")
			})
		})
	})

	Convey("Given an endpoint that returns a body that is not JSON", t, func() {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "<html>")
		}))
		defer srv.Close()
		c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}
		Convey("When the sprints are fetched", func() {
			_, err := c.Sprints(context.Background(), 2026)
			Convey("Then the error is a parse error", func() {
				So(err.Error(), ShouldContainSubstring, "jolpica: parse")
			})
		})
	})
}

func TestInt(t *testing.T) {
	Convey("Given numeric API strings", t, func() {
		Convey("Then a number parses and a bad value is zero", func() {
			So(Int("12"), ShouldEqual, 12)
			So(Int(""), ShouldEqual, 0)
			So(Int("R"), ShouldEqual, 0)
		})
	})
}
