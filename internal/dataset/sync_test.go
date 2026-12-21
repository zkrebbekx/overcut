package dataset

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	. "github.com/smartystreets/goconvey/convey"

	"github.com/zkrebbekx/overcut/internal/f1site"
	"github.com/zkrebbekx/overcut/internal/feed"
	"github.com/zkrebbekx/overcut/internal/jolpica"
)

// The fake sources describe a two-round season. Round 1 has raced. Round 2
// is a sprint round that has qualified and run sprint qualifying, and has
// not run the sprint or the race.
const (
	syncSchedule = `{"MRData":{"total":"2","RaceTable":{"Races":[
 {"season":"2026","round":"1","raceName":"Italian Grand Prix","date":"2026-09-06","time":"13:00:00Z","Circuit":{"circuitId":"monza"},
  "Qualifying":{"date":"2026-09-05","time":"14:00:00Z"}},
 {"season":"2026","round":"2","raceName":"Singapore Grand Prix","date":"2026-09-20","time":"12:00:00Z","Circuit":{"circuitId":"marina_bay"},
  "SprintQualifying":{"date":"2026-09-18","time":"10:00:00Z"},
  "Sprint":{"date":"2026-09-19","time":"08:00:00Z"},
  "Qualifying":{"date":"2026-09-19","time":"12:00:00Z"}}]}}}`
	syncResults = `{"MRData":{"total":"2","RaceTable":{"Races":[
 {"season":"2026","round":"1","Results":[
  {"position":"1","positionText":"1","grid":"2","Driver":{"code":"VER"},"FastestLap":{"rank":"1"}},
  {"position":"2","positionText":"R","grid":"1","Driver":{"code":"NOR"},"FastestLap":{"rank":"5"}}]}]}}}`
	syncQuali = `{"MRData":{"total":"4","RaceTable":{"Races":[
 {"season":"2026","round":"1","QualifyingResult":[]},
 {"season":"2026","round":"1","QualifyingResults":[{"position":"1","Driver":{"code":"NOR"}},{"position":"2","Driver":{"code":"VER"}}]},
 {"season":"2026","round":"2","QualifyingResults":[{"position":"1","Driver":{"code":"VER"}},{"position":"2","Driver":{"code":"NOR"}}]}]}}}`
	syncSprints = `{"MRData":{"total":"0","RaceTable":{"Races":[]}}}`

	syncIndex = `<a href="/en/results/2026/races/1293/italy/race-result">Italy</a>
<a href="/en/results/2026/races/1294/singapore/race-result">Singapore</a>`
	syncGrid = `<table><tr><th>Pos</th><th>No</th><th>Driver</th><th>Team</th></tr>
<tr><td>1</td><td>1</td><td>Max Verstappen VER</td><td>Red Bull</td></tr>
<tr><td>2</td><td>4</td><td>Lando Norris NOR</td><td>McLaren</td></tr></table>`
	syncSprintQuali = `<table><tr><th>Pos</th><th>No</th><th>Driver</th><th>Team</th></tr>
<tr><td>1</td><td>4</td><td>Lando Norris NOR</td><td>McLaren</td></tr>
<tr><td>2</td><td>1</td><td>Max Verstappen VER</td><td>Red Bull</td></tr></table>`
)

// syncFeed returns the feed document for one gameday.
func syncFeed(gameday string) string {
	return `{"Data":{"Value":[
 {"PlayerId":"1","Skill":1,"Value":30.1,"OldPlayerValue":30,"FUllName":"Max Verstappen","TeamName":"Red Bull","TeamId":"10","IsActive":"1","DriverTLA":"VER",
  "GamedayPoints":"` + gameday + `0","SelectedPercentage":"12.5",
  "SessionWisePoints":[{"sessiontype":"Qualifying","points":10},{"sessiontype":"Sprint Qualifying","points":3},{"sessiontype":"Sprint","points":4},{"sessiontype":"Race","points":25}]},
 {"PlayerId":"10","Skill":2,"Value":28,"OldPlayerValue":28.2,"FUllName":"Red Bull","TeamName":"","TeamId":"10","IsActive":"1","GamedayPoints":"x"}]}}`
}

// fakeSources serves the fake season. pages counts the requests by path.
func fakeSources(t *testing.T, pages map[string]int) *Sources {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages[r.URL.Path]++
		var body string
		switch r.URL.Path {
		case "/f1/2026.json":
			body = syncSchedule
		case "/f1/2026/results.json":
			body = syncResults
		case "/f1/2026/qualifying.json":
			body = syncQuali
		case "/f1/2026/sprint.json":
			body = syncSprints
		case "/feed/1_en.json":
			body = syncFeed("1")
		case "/feed/2_en.json":
			body = syncFeed("2")
		case "/site/en/results/2026/races":
			body = syncIndex
		case "/site/en/results/2026/races/1294/singapore/starting-grid":
			body = syncGrid
		case "/site/en/results/2026/races/1294/singapore/sprint-qualifying":
			body = syncSprintQuali
		default:
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	now := time.Date(2026, 9, 19, 20, 0, 0, 0, time.UTC)
	return &Sources{
		Jolpica: &jolpica.Client{BaseURL: srv.URL + "/f1", HTTP: srv.Client()},
		Feed:    &feed.Client{BaseURL: srv.URL + "/feed", HTTP: srv.Client()},
		Site:    &f1site.Client{BaseURL: srv.URL + "/site", HTTP: srv.Client()},
		Now:     func() time.Time { return now },
	}
}

func TestSourcesSync(t *testing.T) {
	Convey("Given fake sources for a two-round season", t, func() {
		pages := map[string]int{}
		s := fakeSources(t, pages)

		Convey("When the season is synced without a previous dataset", func() {
			d, err := s.Sync(context.Background(), 2026, nil)
			So(err, ShouldBeNil)
			So(d.Rounds, ShouldHaveLength, 2)
			r1, r2 := d.Rounds[0], d.Rounds[1]

			Convey("Then the finished round has its race rows and calendar", func() {
				So(r1.Name, ShouldEqual, "Italian Grand Prix")
				So(r1.CircuitID, ShouldEqual, "monza")
				So(r1.HasResults, ShouldBeTrue)
				So(r1.Race["VER"], ShouldResemble, RaceRow{Grid: 2, Pos: 1, FastestLap: true})
				So(r1.Race["NOR"], ShouldResemble, RaceRow{Grid: 1, Pos: 2, DNF: true})
				So(r1.Quali, ShouldResemble, map[string]int{"NOR": 1, "VER": 2})
				So(r1.PointsSeenAt, ShouldEqual, d.SyncedAt)
				So(r1.Sessions["Race"], ShouldEqual, time.Date(2026, 9, 6, 13, 0, 0, 0, time.UTC))
			})

			Convey("Then the open round has the official grid and sprint qualifying order", func() {
				So(r2.HasSprint, ShouldBeTrue)
				So(r2.HasResults, ShouldBeFalse)
				So(r2.Grid, ShouldResemble, map[string]int{"VER": 1, "NOR": 2})
				So(r2.SprintQuali, ShouldResemble, map[string]int{"NOR": 1, "VER": 2})
				So(r2.Sessions, ShouldContainKey, "SprintQualifying")
			})

			Convey("Then the assets carry one snapshot per published gameday", func() {
				So(d.Assets, ShouldHaveLength, 2)
				ver, con := d.Assets[0], d.Assets[1]
				So(ver.Kind, ShouldEqual, KindDriver)
				So(ver.History, ShouldHaveLength, 2)
				h := ver.History[1]
				So(h.Gameday, ShouldEqual, 2)
				So(h.Points, ShouldEqual, 20)
				So(h.Ownership, ShouldEqual, 12.5)
				So(h.QualiPts, ShouldEqual, 10)
				So(h.SprintPts, ShouldEqual, 7)
				So(h.RacePts, ShouldEqual, 25)
				So(h.Active, ShouldBeTrue)
				So(con.Kind, ShouldEqual, KindConstructor)
				So(con.TeamName, ShouldEqual, "Red Bull")
				So(con.History[0].Points, ShouldEqual, 0)
			})

			Convey("Then the feed stops at the first unpublished gameday", func() {
				So(pages["/feed/3_en.json"], ShouldEqual, 1)
				So(pages["/site/en/results/2026/races/1293/italy/starting-grid"], ShouldEqual, 0)
			})
		})

		Convey("When the previous dataset has the same points and a sprint order", func() {
			first, err := s.Sync(context.Background(), 2026, nil)
			So(err, ShouldBeNil)
			seen := first.SyncedAt.Add(-48 * time.Hour)
			first.Rounds[0].PointsSeenAt = seen
			s.Site.BaseURL += "/gone"
			d, err := s.Sync(context.Background(), 2026, &first)
			Convey("Then the points time and the sprint order carry over", func() {
				So(err, ShouldBeNil)
				So(d.Rounds[0].PointsSeenAt, ShouldEqual, seen)
				So(d.Rounds[1].SprintQuali, ShouldResemble, map[string]int{"NOR": 1, "VER": 2})
				So(d.Rounds[1].Grid, ShouldBeNil)
			})
		})

		Convey("When the feed fails", func() {
			s.Feed.BaseURL += "/broken"
			s.Feed.HTTP = &http.Client{Transport: failTransport{}}
			_, err := s.Sync(context.Background(), 2026, nil)
			Convey("Then the sync fails", func() {
				So(err, ShouldNotBeNil)
			})
		})

		Convey("When the feed has no gameday", func() {
			s.Feed.BaseURL += "/empty"
			_, err := s.Sync(context.Background(), 2026, nil)
			Convey("Then the sync fails with ErrNoAssets", func() {
				So(errors.Is(err, ErrNoAssets), ShouldBeTrue)
			})
		})

		Convey("When the race data is missing", func() {
			s.Jolpica.BaseURL += "/missing"
			_, err := s.Sync(context.Background(), 2026, nil)
			Convey("Then the sync fails with the API status", func() {
				So(errors.Is(err, jolpica.ErrStatus), ShouldBeTrue)
			})
		})
	})
}

// failTransport fails every request.
type failTransport struct{}

func (failTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errRefused
}

var errRefused = errors.New("connection refused")

func TestOfficialOrder(t *testing.T) {
	Convey("Given a results index without the round", t, func() {
		index := []f1site.Race{{ID: 1, Slug: "italy"}}
		rd := &Round{Name: "Monaco Grand Prix"}
		Convey("When the order is fetched", func() {
			called := false
			got := officialOrder(context.Background(), 2026, index, rd, func(context.Context, int, f1site.Race) ([]f1site.GridRow, error) {
				called = true
				return nil, nil
			})
			Convey("Then nothing is fetched and the order is nil", func() {
				So(called, ShouldBeFalse)
				So(got, ShouldBeNil)
			})
		})
		Convey("When the page fails", func() {
			rd.Name = "Italian Grand Prix"
			got := officialOrder(context.Background(), 2026, index, rd, func(context.Context, int, f1site.Race) ([]f1site.GridRow, error) {
				return nil, f1site.ErrNoRows
			})
			Convey("Then the order is nil", func() {
				So(got, ShouldBeNil)
			})
		})
	})
}

func TestSaveLoad(t *testing.T) {
	Convey("Given a dataset", t, func() {
		path := t.TempDir() + "/sub/season.json"
		d := Data{Season: 2026, Rounds: []Round{{Round: 1, Name: "Italian Grand Prix"}}}
		Convey("When it is saved and loaded", func() {
			So(Save(d, path), ShouldBeNil)
			got, err := Load(path)
			Convey("Then the loaded dataset is the same", func() {
				So(err, ShouldBeNil)
				So(got.Season, ShouldEqual, 2026)
				So(got.Rounds[0].Name, ShouldEqual, "Italian Grand Prix")
			})
		})
		Convey("When a missing file is loaded", func() {
			_, err := Load(path + ".missing")
			Convey("Then the error says to sync first", func() {
				So(err.Error(), ShouldContainSubstring, "overcut sync")
			})
		})
		Convey("When a file that is not JSON is loaded", func() {
			So(Save(d, path), ShouldBeNil)
			So(writeFile(path, "not json"), ShouldBeNil)
			_, err := Load(path)
			Convey("Then the error is a parse error", func() {
				So(strings.Contains(err.Error(), "parse"), ShouldBeTrue)
			})
		})
	})
}

func writeFile(path, body string) error {
	return os.WriteFile(path, []byte(body), 0o600)
}
