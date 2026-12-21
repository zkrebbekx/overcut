package dataset

import (
	"testing"
	"time"

	. "github.com/smartystreets/goconvey/convey"
)

func TestDue(t *testing.T) {
	Convey("Given a calendar with a qualifying session at 14:00 and a race at 13:00 the next day", t, func() {
		quali := time.Date(2026, 9, 5, 14, 0, 0, 0, time.UTC)
		race := time.Date(2026, 9, 6, 13, 0, 0, 0, time.UTC)
		d := Data{
			SyncedAt: quali.Add(-2 * time.Hour),
			Rounds: []Round{{
				Round: 13, Sessions: map[string]time.Time{"Qualifying": quali, "Race": race},
			}},
		}

		Convey("When the clock is inside qualifying", func() {
			_, due := d.Due(quali.Add(30 * time.Minute))
			Convey("Then a sync is not due", func() {
				So(due, ShouldBeFalse)
			})
		})

		Convey("When qualifying ended twenty minutes ago", func() {
			reason, due := d.Due(quali.Add(80 * time.Minute))
			Convey("Then a sync is due and names the session", func() {
				So(due, ShouldBeTrue)
				So(reason, ShouldContainSubstring, "Qualifying")
			})
		})

		Convey("When qualifying ended seven hours ago and the data is nine hours old", func() {
			_, due := d.Due(quali.Add(8 * time.Hour))
			Convey("Then a sync is not due", func() {
				So(due, ShouldBeFalse)
			})
		})

		Convey("When the race ended an hour ago", func() {
			reason, due := d.Due(race.Add(4 * time.Hour))
			Convey("Then a sync is due for the race", func() {
				So(due, ShouldBeTrue)
				So(reason, ShouldContainSubstring, "Race")
			})
		})

		Convey("When nothing ended recently but the data is two days old", func() {
			reason, due := d.Due(race.Add(3 * 24 * time.Hour))
			Convey("Then a sync is due because of age", func() {
				So(due, ShouldBeTrue)
				So(reason, ShouldContainSubstring, "old")
			})
		})

		Convey("When the next session is asked for before qualifying", func() {
			next, ok := d.NextSession(quali.Add(-time.Hour))
			Convey("Then it is round 13 qualifying", func() {
				So(ok, ShouldBeTrue)
				So(next.Round, ShouldEqual, 13)
				So(next.Name, ShouldEqual, "Qualifying")
				So(next.Start, ShouldEqual, quali)
			})
		})
	})
}

func TestProvisional(t *testing.T) {
	race := time.Date(2026, 9, 6, 13, 0, 0, 0, time.UTC)
	asset := func(pts float64) Asset {
		return Asset{ID: "a", Kind: KindDriver, History: []AssetRound{{Gameday: 13, Points: pts}}}
	}
	round := func(seen time.Time) Round {
		return Round{Round: 13, HasResults: true, Sessions: map[string]time.Time{"Race": race}, PointsSeenAt: seen}
	}

	Convey("Given a round synced an hour after its race", t, func() {
		seen := race.Add(3 * time.Hour)
		r := round(seen)

		Convey("When six hours have passed", func() {
			Convey("Then the points are provisional", func() {
				So(r.Provisional(seen.Add(6*time.Hour)), ShouldBeTrue)
			})
		})
		Convey("When a day and a half has passed with no change", func() {
			Convey("Then the points are final", func() {
				So(r.Provisional(seen.Add(36*time.Hour)), ShouldBeFalse)
			})
		})
	})

	Convey("Given a round first synced a week after its race", t, func() {
		r := round(race.Add(7 * 24 * time.Hour))
		Convey("Then the points are final at once", func() {
			So(r.Provisional(race.Add(7*24*time.Hour+time.Minute)), ShouldBeFalse)
		})
	})

	Convey("Given a previous sync and a new sync", t, func() {
		seen := race.Add(3 * time.Hour)
		prev := Data{Rounds: []Round{round(seen)}, Assets: []Asset{asset(67)}}

		Convey("When the points are unchanged", func() {
			d := Data{Rounds: []Round{round(time.Time{})}, Assets: []Asset{asset(67)}}
			carryPointsSeen(&d, &prev, seen.Add(20*time.Hour))
			Convey("Then the first-seen time carries over", func() {
				So(d.Rounds[0].PointsSeenAt, ShouldEqual, seen)
			})
		})
		Convey("When the points changed", func() {
			now := seen.Add(20 * time.Hour)
			d := Data{Rounds: []Round{round(time.Time{})}, Assets: []Asset{asset(93)}}
			carryPointsSeen(&d, &prev, now)
			Convey("Then the clock restarts at this sync", func() {
				So(d.Rounds[0].PointsSeenAt, ShouldEqual, now)
				So(d.Rounds[0].Provisional(now.Add(time.Hour)), ShouldBeTrue)
			})
		})
	})

	Convey("Given provisional points, the race window closed, and seven hours since the last check", t, func() {
		seen := race.Add(3 * time.Hour)
		d := Data{SyncedAt: seen, Rounds: []Round{round(seen)}}
		reason, due := d.Due(race.Add(10 * time.Hour))
		Convey("Then a sync is due to look for the final points", func() {
			So(due, ShouldBeTrue)
			So(reason, ShouldContainSubstring, "provisional")
		})
	})

	Convey("Given provisional points but a check only an hour ago, outside the race window", t, func() {
		seen := race.Add(3 * time.Hour)
		d := Data{SyncedAt: race.Add(9 * time.Hour), Rounds: []Round{round(seen)}}
		_, due := d.Due(race.Add(10 * time.Hour))
		Convey("Then no sync is due yet", func() {
			So(due, ShouldBeFalse)
		})
	})
}

func TestQualiOrder(t *testing.T) {
	Convey("Given a round with a qualifying classification", t, func() {
		r := Round{Quali: map[string]int{"HAM": 3, "GAS": 1, "RUS": 2}}
		Convey("When the order is requested", func() {
			Convey("Then the codes come from P1 in order", func() {
				So(r.QualiOrder(), ShouldResemble, []string{"GAS", "RUS", "HAM"})
			})
		})
	})
	Convey("Given a round without qualifying", t, func() {
		Convey("Then the order is nil", func() {
			So(Round{}.QualiOrder(), ShouldBeNil)
		})
	})
}

func TestClassified(t *testing.T) {
	Convey("Given the Jolpica positionText encoding", t, func() {
		Convey("When the car finishes on the lead lap or lapped", func() {
			Convey("Then a numeric positionText counts as classified", func() {
				So(classified("1"), ShouldBeTrue)
				So(classified("16"), ShouldBeTrue)
			})
		})
		Convey("When the car retires, is disqualified, or withdraws", func() {
			Convey("Then a letter positionText counts as a DNF", func() {
				So(classified("R"), ShouldBeFalse)
				So(classified("D"), ShouldBeFalse)
				So(classified("W"), ShouldBeFalse)
				So(classified("E"), ShouldBeFalse)
			})
		})
		Convey("When the field is empty", func() {
			Convey("Then the row counts as a DNF", func() {
				So(classified(""), ShouldBeFalse)
			})
		})
	})
}

func TestSelectable(t *testing.T) {
	Convey("Given a dataset with a mid-season seat swap", t, func() {
		d := Data{
			Assets: []Asset{
				{ID: "old", Kind: KindDriver, History: []AssetRound{
					{Gameday: 1, Active: true},
					{Gameday: 5, Active: false},
				}},
				{ID: "new", Kind: KindDriver, History: []AssetRound{
					{Gameday: 5, Active: true},
				}},
				{ID: "gone", Kind: KindDriver, History: []AssetRound{
					{Gameday: 3, Active: true},
				}},
			},
		}

		Convey("When the selectable filter runs", func() {
			Convey("Then the replacement driver is selectable", func() {
				So(d.Selectable(d.Assets[1]), ShouldBeTrue)
			})
			Convey("Then the inactive driver is not selectable", func() {
				So(d.Selectable(d.Assets[0]), ShouldBeFalse)
			})
			Convey("Then a driver missing from the latest gameday is not selectable", func() {
				So(d.Selectable(d.Assets[2]), ShouldBeFalse)
			})
		})
	})
}

func TestSprintGridOrder(t *testing.T) {
	Convey("Given a sprint round with sprint qualifying run at 09:30 and no sprint result", t, func() {
		sq := time.Date(2026, 10, 9, 9, 30, 0, 0, time.UTC)
		r := Round{
			Round: 17, HasSprint: true,
			Sessions:    map[string]time.Time{"SprintQualifying": sq, "Sprint": sq.Add(24 * time.Hour)},
			SprintQuali: map[string]int{"ANT": 7, "VER": 1, "RUS": 2},
		}

		Convey("When the sprint grid order is read", func() {
			Convey("Then it follows the sprint qualifying positions", func() {
				So(r.SprintGridOrder(), ShouldResemble, []string{"VER", "RUS", "ANT"})
			})
		})

		Convey("When the sprint has run", func() {
			r.Sprint = map[string]RaceRow{"RUS": {Grid: 1, Pos: 1}, "VER": {Grid: 2, Pos: 2}}
			Convey("Then the order comes from the sprint classification grid", func() {
				So(r.SprintGridOrder(), ShouldResemble, []string{"RUS", "VER"})
			})
		})

		Convey("When the clock is before and after sprint qualifying starts", func() {
			Convey("Then the sprint qualifying order is due only after the start", func() {
				So(sprintQualiDue(&r, sq.Add(-time.Minute)), ShouldBeFalse)
				So(sprintQualiDue(&r, sq.Add(time.Minute)), ShouldBeTrue)
			})
		})

		Convey("When sprint qualifying ended eight hours ago and its order is not stored", func() {
			r.SprintQuali = nil
			d := Data{SyncedAt: sq, Rounds: []Round{r}}
			reason, due := d.Due(sq.Add(9 * time.Hour))
			Convey("Then a sync is due and names the sprint qualifying order", func() {
				So(due, ShouldBeTrue)
				So(reason, ShouldContainSubstring, "sprint qualifying")
			})
		})
	})
}

func TestCarrySprintQuali(t *testing.T) {
	Convey("Given a previous sync that stored a sprint qualifying order", t, func() {
		prev := Data{Rounds: []Round{{Round: 17, HasSprint: true, SprintQuali: map[string]int{"VER": 1}}}}

		Convey("When the next sync could not fetch the order", func() {
			d := Data{Rounds: []Round{{Round: 17, HasSprint: true}}}
			carrySprintQuali(&d, &prev)
			Convey("Then the stored order is kept", func() {
				So(d.Rounds[0].SprintQuali, ShouldResemble, map[string]int{"VER": 1})
			})
		})

		Convey("When the sprint has run in the next sync", func() {
			d := Data{Rounds: []Round{{Round: 17, HasSprint: true, Sprint: map[string]RaceRow{"VER": {Pos: 1}}}}}
			carrySprintQuali(&d, &prev)
			Convey("Then the old order is not carried", func() {
				So(d.Rounds[0].SprintQuali, ShouldBeNil)
			})
		})
	})
}
