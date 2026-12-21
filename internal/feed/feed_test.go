package feed

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestFetch(t *testing.T) {
	Convey("Given a feed server", t, func() {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/1_en.json":
				_, _ = io.WriteString(w, `{"Data":{"Value":[{"PlayerId":"7","GamedayPoints":"12.5","OverallPpints":"40","SelectedPercentage":"3.5"}]}}`)
			case "/2_en.json":
				w.WriteHeader(http.StatusForbidden)
			case "/3_en.json":
				w.WriteHeader(http.StatusInternalServerError)
			default:
				_, _ = io.WriteString(w, "{")
			}
		}))
		defer srv.Close()
		c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}
		ctx := context.Background()

		Convey("When a published gameday is fetched", func() {
			gd, err := c.Fetch(ctx, 1)
			Convey("Then the players and their numbers parse", func() {
				So(err, ShouldBeNil)
				So(gd.Gameday, ShouldEqual, 1)
				So(gd.Players, ShouldHaveLength, 1)
				p := gd.Players[0]
				So(p.GamedayPoints(), ShouldEqual, 12.5)
				So(p.OverallPoints(), ShouldEqual, 40)
				So(p.Ownership(), ShouldEqual, 3.5)
			})
		})
		Convey("When an unpublished gameday is fetched", func() {
			_, err := c.Fetch(ctx, 2)
			Convey("Then the error is ErrNotPublished", func() {
				So(errors.Is(err, ErrNotPublished), ShouldBeTrue)
			})
		})
		Convey("When the server fails", func() {
			_, err := c.Fetch(ctx, 3)
			Convey("Then the error carries ErrStatus", func() {
				So(errors.Is(err, ErrStatus), ShouldBeTrue)
			})
		})
		Convey("When the document is not JSON", func() {
			_, err := c.Fetch(ctx, 4)
			Convey("Then the error is a parse error", func() {
				So(err.Error(), ShouldContainSubstring, "feed: parse")
			})
		})
	})

	Convey("Given a player with numbers that do not parse", t, func() {
		p := Player{GamedayPts: "x", OverallPts: "", Selected: "n/a"}
		Convey("Then each number is zero", func() {
			So(p.GamedayPoints(), ShouldEqual, 0)
			So(p.OverallPoints(), ShouldEqual, 0)
			So(p.Ownership(), ShouldEqual, 0)
		})
	})
}
