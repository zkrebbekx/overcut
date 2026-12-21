package engine

import (
	"errors"
	"testing"

	. "github.com/smartystreets/goconvey/convey"

	"github.com/zkrebbekx/overcut/internal/dataset"
	"github.com/zkrebbekx/overcut/rules"
)

// openSeason loads the committed season and reopens its last two rounds:
// round 22 has qualified, and round 23 has no session result.
func openSeason(t *testing.T) dataset.Data {
	t.Helper()
	d, err := dataset.Load("../../data/season2026.json")
	if err != nil {
		t.Fatal(err)
	}
	for i := range d.Rounds {
		r := &d.Rounds[i]
		if r.Round < 22 {
			continue
		}
		r.HasResults, r.Race, r.Sprint, r.Grid, r.SprintQuali = false, nil, nil, nil, nil
		if r.Round == 23 {
			r.Quali = nil
		}
	}
	for i := range d.Assets {
		a := &d.Assets[i]
		keep := a.History[:0]
		for j := range a.History {
			if a.History[j].Gameday <= 22 {
				keep = append(keep, a.History[j])
			}
		}
		a.History = keep
	}
	return d
}

// teamOf returns the asset IDs of five drivers and two constructors.
func teamOf(d *dataset.Data) []string {
	var team []string
	drivers, cons := 0, 0
	for i := range d.Assets {
		a := &d.Assets[i]
		if !d.Selectable(*a) {
			continue
		}
		switch {
		case a.Kind == dataset.KindDriver && drivers < 5:
			drivers++
			team = append(team, a.ID)
		case a.Kind == dataset.KindConstructor && cons < 2:
			cons++
			team = append(team, a.ID)
		}
	}
	return team
}

func TestEngineRounds(t *testing.T) {
	Convey("Given an engine on a season with two open rounds", t, func() {
		d := openSeason(t)
		e := New(d, rules.Default())

		Convey("When the next round is projected", func() {
			v, err := e.Project(ProjectInput{Sims: 300})
			Convey("Then it is round 22 with the qualifying order from the data", func() {
				So(err, ShouldBeNil)
				So(v.Round, ShouldEqual, 22)
				So(v.QualiFromData, ShouldBeTrue)
				So(v.Assets, ShouldNotBeEmpty)
				for i := 1; i < len(v.Assets); i++ {
					So(v.Assets[i-1].Mean, ShouldBeGreaterThanOrEqualTo, v.Assets[i].Mean)
				}
			})
		})

		Convey("When a round off the calendar is projected", func() {
			_, err := e.Project(ProjectInput{Round: 99, Sims: 100})
			Convey("Then the error is ErrUnknownRound", func() {
				So(errors.Is(err, ErrUnknownRound), ShouldBeTrue)
				So(err.Error(), ShouldEqual, "round 99 is not on the calendar")
			})
		})

		Convey("When an open round is reviewed", func() {
			_, err := e.Review(ReviewInput{Round: 22, Sims: 100})
			Convey("Then the error is ErrNoResults", func() {
				So(errors.Is(err, ErrNoResults), ShouldBeTrue)
				So(err.Error(), ShouldEqual, "round 22 has no results")
			})
		})

		Convey("When the hindsight of the latest finished round is asked for", func() {
			v, err := e.Hindsight(0, 2)
			Convey("Then it is round 21 with two teams, the best first", func() {
				So(err, ShouldBeNil)
				So(v.Round, ShouldEqual, 21)
				So(v.Teams, ShouldHaveLength, 2)
				So(v.Teams[0].Score, ShouldBeGreaterThanOrEqualTo, v.Teams[1].Score)
			})
		})
	})

	Convey("Given an engine on a complete season", t, func() {
		d, err := dataset.Load("../../data/season2026.json")
		So(err, ShouldBeNil)
		e := New(d, rules.Default())
		Convey("When the next round is projected", func() {
			_, err := e.Project(ProjectInput{Sims: 100})
			Convey("Then the error is ErrSeasonComplete", func() {
				So(errors.Is(err, ErrSeasonComplete), ShouldBeTrue)
			})
		})
	})

	Convey("Given an engine without data", t, func() {
		e := New(dataset.Data{}, rules.Default())
		Convey("When the hindsight is asked for", func() {
			_, err := e.Hindsight(0, 1)
			Convey("Then the error is ErrNoResults", func() {
				So(errors.Is(err, ErrNoResults), ShouldBeTrue)
			})
		})
	})
}

func TestEngineOptimize(t *testing.T) {
	Convey("Given an engine on a season with two open rounds and a current team", t, func() {
		d := openSeason(t)
		e := New(d, rules.Default())
		team := teamOf(&d)

		Convey("When the round with a known qualifying order is optimized", func() {
			v, err := e.Optimize(OptimizeInput{Sims: 300, Top: 2, Team: team, FreeTransfers: 2})
			So(err, ShouldBeNil)
			Convey("Then the teams come best first and the chips largest gain first", func() {
				So(v.Teams, ShouldHaveLength, 2)
				So(v.Teams[0].Score, ShouldBeGreaterThanOrEqualTo, v.Teams[1].Score)
				So(v.Teams[0].P10, ShouldBeLessThanOrEqualTo, v.Teams[0].P90)
				So(v.Chips, ShouldHaveLength, 6)
				for i := 1; i < len(v.Chips); i++ {
					So(v.Chips[i-1].Gain, ShouldBeGreaterThanOrEqualTo, v.Chips[i].Gain)
				}
				So(v.CurrentScore, ShouldBeGreaterThan, 0)
			})
			Convey("Then Final Fix has a value, because qualifying is known", func() {
				ff := chip(v.Chips, "finalfix")
				So(ff.Available, ShouldBeTrue)
				So(ff.Gain, ShouldBeGreaterThanOrEqualTo, 0)
			})
			Convey("Then the Wildcard has a value, because the team is known", func() {
				So(chip(v.Chips, chipWildcard).Available, ShouldBeTrue)
			})
		})

		Convey("When the round without qualifying is optimized with the x3 chip and no team", func() {
			v, err := e.Optimize(OptimizeInput{Round: 23, Sims: 300, Top: 1, Chip: chipExtraBoost, Risk: "p10"})
			So(err, ShouldBeNil)
			Convey("Then the best team has a regular Boost and Final Fix has no value", func() {
				So(v.Teams[0].BoostID, ShouldNotBeEmpty)
				So(chip(v.Chips, "finalfix").Available, ShouldBeFalse)
				wc := chip(v.Chips, chipWildcard)
				So(wc.Available, ShouldBeFalse)
				So(wc.Gain, ShouldEqual, 0)
			})
		})

		Convey("When the round is optimized with the No Negative chip", func() {
			v, err := e.Optimize(OptimizeInput{Round: 23, Sims: 300, Top: 1, Chip: chipNoNegative, Risk: "p90"})
			Convey("Then the No Negative gain is not negative", func() {
				So(err, ShouldBeNil)
				So(chip(v.Chips, chipNoNegative).Gain, ShouldBeGreaterThanOrEqualTo, 0)
			})
		})
	})
}

func chip(chips []ChipValue, name string) ChipValue {
	for _, c := range chips {
		if c.Chip == name {
			return c
		}
	}
	return ChipValue{}
}

func TestEngineReview(t *testing.T) {
	Convey("Given an engine on a complete season", t, func() {
		d, err := dataset.Load("../../data/season2026.json")
		So(err, ShouldBeNil)
		e := New(d, rules.Default())
		team := teamOf(&d)

		Convey("When a round is reviewed with a team and no captain", func() {
			v, err := e.Review(ReviewInput{Round: 12, Sims: 300, Team: team})
			So(err, ShouldBeNil)
			Convey("Then the assets come largest error first and the captain is a held driver", func() {
				So(v.Assets, ShouldNotBeEmpty)
				for i := 1; i < len(v.Assets); i++ {
					So(abs(v.Assets[i-1].Delta), ShouldBeGreaterThanOrEqualTo, abs(v.Assets[i].Delta))
				}
				So(team, ShouldContain, v.CaptainID)
				So(v.Coverage, ShouldBeBetweenOrEqual, 0, 1)
				So(v.HindsightPts, ShouldBeGreaterThanOrEqualTo, v.TeamActual)
			})
		})

		Convey("When a round is reviewed with a named captain", func() {
			v, err := e.Review(ReviewInput{Round: 12, Sims: 300, Team: team, Captain: team[4]})
			Convey("Then the captain is the named driver", func() {
				So(err, ShouldBeNil)
				So(v.CaptainID, ShouldEqual, team[4])
			})
		})
	})
}

func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}
