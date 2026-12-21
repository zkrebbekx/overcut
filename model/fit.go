// Package model fits a pace model to the season data and projects fantasy
// points with a Monte Carlo simulation.
//
// The fit uses two independent sources and calibrates one against the
// other:
//
//   - Jolpica supplies the qualifying, sprint, and race classifications.
//     The fit turns them into a per-driver pace estimate with an
//     exponentially-weighted moving average (EWMA), so recent form counts
//     more than old form.
//   - The official fantasy feed supplies the true fantasy points per asset
//     per gameday. The fit uses them to estimate the components that public
//     timing data cannot derive: overtake points, driver-of-the-day votes,
//     and the constructor pit-stop component. The pit-stop component is the
//     EWMA of the residual between official constructor points and
//     rule-derived points, so a small error in a scoring table corrects
//     itself from the official numbers.
package model

import (
	"cmp"
	"math"
	"slices"

	"github.com/zkrebbekx/overcut/internal/dataset"
	"github.com/zkrebbekx/overcut/rules"
)

// HalfLife is the form half-life in rounds. A result N rounds old carries
// weight 0.5^(N/HalfLife).
const HalfLife = 4.0

// DriverModel is the fitted state of one driver.
type DriverModel struct {
	AssetID string
	TLA     string
	Name    string
	TeamID  string

	QualiMu float64 // EWMA qualifying position
	QualiSD float64 // spread of qualifying position
	RaceMu  float64 // EWMA race finish position among classified cars
	RaceSD  float64 // spread of race finish position

	DNFProb        float64 // per-race retirement probability
	OvertakeLambda float64 // expected overtake points per weekend
	FLProb         float64 // fastest-lap probability
	DOTDProb       float64 // driver-of-the-day probability

	Rounds int // rounds with data
}

// ConstructorModel is the fitted state of one constructor.
type ConstructorModel struct {
	AssetID  string
	Name     string
	TeamID   string
	TLAs     []string // its drivers
	PitResid float64  // EWMA residual: official points minus derived points
}

// Model is a full fitted season model.
type Model struct {
	Rules        rules.Config
	Drivers      []DriverModel
	Constructors []ConstructorModel
	// GridInfluence is the weight of the grid slot in the race finish
	// score. Fit sets it to DefaultGridInfluence.
	GridInfluence float64
}

// weight returns the EWMA weight for a result that is age rounds old.
func weight(age int) float64 {
	return math.Pow(0.5, float64(age)/HalfLife)
}

// ewma computes a weighted mean and a shrunk weighted standard deviation
// over (value, age) observations. The standard deviation shrinks toward
// priorSD with a prior strength of two observations.
func ewma(values []float64, ages []int, priorSD float64) (mu, sd float64) {
	var sw, swx float64
	for i, v := range values {
		w := weight(ages[i])
		sw += w
		swx += w * v
	}
	if sw == 0 {
		return 0, priorSD
	}
	mu = swx / sw
	var swv float64
	for i, v := range values {
		w := weight(ages[i])
		swv += w * (v - mu) * (v - mu)
	}
	const priorStrength = 2.0
	variance := (swv + priorStrength*priorSD*priorSD) / (sw + priorStrength)
	return mu, math.Sqrt(variance)
}

// shrunkRate computes a smoothed event rate with a Beta-style prior.
func shrunkRate(events, trials, priorRate, priorStrength float64) float64 {
	return (events + priorRate*priorStrength) / (trials + priorStrength)
}

// componentDiff returns the per-gameday increase of a cumulative
// season-to-date statistic.
func componentDiff(history []dataset.AssetRound, get func(feedStats dataset.AssetRound) float64) map[int]float64 {
	out := map[int]float64{}
	prev := 0.0
	for i := range history {
		h := &history[i]
		out[h.Gameday] = get(*h) - prev
		prev = get(*h)
	}
	return out
}

// Fit builds a Model from every completed round up to and including
// throughRound. Pass a large value to use the full dataset.
func Fit(d dataset.Data, cfg rules.Config, throughRound int) Model {
	m := Model{Rules: cfg, GridInfluence: DefaultGridInfluence}
	f := newFitter(d, cfg, throughRound)

	byTeam := map[string][]string{}
	drivers := d.Drivers()
	for i := range drivers {
		a := &drivers[i]
		// A driver that lost the seat in a mid-season swap stays in the
		// dataset but takes no part in the simulated field.
		if !d.Selectable(*a) {
			continue
		}
		m.Drivers = append(m.Drivers, f.driver(a))
		byTeam[a.TeamID] = append(byTeam[a.TeamID], a.TLA)
	}

	constructors := d.Constructors()
	for i := range constructors {
		a := &constructors[i]
		if !d.Selectable(*a) {
			continue
		}
		cm := ConstructorModel{AssetID: a.ID, Name: a.Name, TeamID: a.TeamID, TLAs: byTeam[a.TeamID]}
		cm.PitResid = f.pitResid(a)
		m.Constructors = append(m.Constructors, cm)
	}
	return m
}

// fitter holds the inputs that every per-asset fit shares.
type fitter struct {
	d   dataset.Data
	cfg rules.Config
	// completed holds the completed rounds up to the fit round, in order.
	completed []dataset.Round
	// latest is the last completed round; ages count back from it.
	latest int
	// fieldDNF is the field-level retirement prior.
	fieldDNF float64
}

func newFitter(d dataset.Data, cfg rules.Config, throughRound int) *fitter {
	f := &fitter{d: d, cfg: cfg}
	completed := d.CompletedRounds()
	for i := range completed {
		if completed[i].Round <= throughRound {
			f.completed = append(f.completed, completed[i])
		}
	}
	if len(f.completed) > 0 {
		f.latest = f.completed[len(f.completed)-1].Round
	}
	f.fieldDNF = fieldDNFRate(f.completed)
	return f
}

// driver fits the model of one driver.
func (f *fitter) driver(a *dataset.Asset) DriverModel {
	dm := DriverModel{AssetID: a.ID, TLA: a.TLA, Name: a.Name, TeamID: a.TeamID}
	races := f.pace(&dm)
	dm.Rounds = int(races)

	// Overtake points per weekend are exact: the official race and sprint
	// points minus what the rules derive from the classifications alone.
	// The feed's cumulative overtake stat lags by a round, so the residual
	// is the reliable source. The driver-of-the-day award comes from the
	// feed stat; its timing does not matter for a season count.
	dotd := componentDiff(a.History, func(h dataset.AssetRound) float64 { return h.Stats.DOTDPts })
	var oVals []float64
	var oAges []int
	dotdCount := 0.0
	for i := range f.completed {
		r := &f.completed[i]
		if v, ok := dotd[r.Round]; ok && v > 0 {
			dotdCount++
		}
		resid, ok := f.overtakeResid(a, r, dotd[r.Round] > 0)
		if !ok {
			continue
		}
		oVals = append(oVals, math.Max(resid, 0))
		oAges = append(oAges, f.latest-r.Round)
	}
	lambda, _ := ewma(oVals, oAges, 0)
	dm.OvertakeLambda = math.Max(lambda, 0)
	dm.DOTDProb = shrunkRate(dotdCount, races, 1.0/22.0, 4)
	return dm
}

// pace fits the qualifying and race pace, the retirement rate and the
// fastest-lap rate of dm from the classifications. It returns the count of
// races that the driver started.
func (f *fitter) pace(dm *DriverModel) (races float64) {
	var qPos, rPos []float64
	var qAge, rAge []int
	dnfs, fls := 0.0, 0.0
	for i := range f.completed {
		r := &f.completed[i]
		age := f.latest - r.Round
		if p, ok := r.Quali[dm.TLA]; ok && p > 0 {
			qPos = append(qPos, float64(p))
			qAge = append(qAge, age)
		}
		row, ok := r.Race[dm.TLA]
		if !ok {
			continue
		}
		races++
		if row.DNF {
			dnfs++
		} else {
			rPos = append(rPos, float64(row.Pos))
			rAge = append(rAge, age)
		}
		if row.FastestLap {
			fls++
		}
	}
	dm.QualiMu, dm.QualiSD = ewma(qPos, qAge, 2.5)
	dm.RaceMu, dm.RaceSD = ewma(rPos, rAge, 3.5)
	if len(qPos) == 0 {
		dm.QualiMu = 11
	}
	if len(rPos) == 0 {
		dm.RaceMu = dm.QualiMu
	}
	dm.DNFProb = shrunkRate(dnfs, races, f.fieldDNF, 8)
	dm.FLProb = shrunkRate(fls, races, 1.0/22.0, 4)
	return races
}

// overtakeResid returns the official race and sprint points of a driver in
// one round minus the points that the rules derive from the
// classifications. It returns false when the round has no official points
// or no race row for the driver.
func (f *fitter) overtakeResid(a *dataset.Asset, r *dataset.Round, dotd bool) (float64, bool) {
	official, ok := a.RoundHistory(r.Round)
	if !ok {
		return 0, false
	}
	row, ok := r.Race[a.TLA]
	if !ok {
		return 0, false
	}
	w := weekendFromResults(r, a.TLA, row)
	w.DOTD = dotd
	base := f.cfg.DriverPoints(w) - f.cfg.DriverPoints(rules.DriverWeekend{QualiPos: w.QualiPos})
	return official.RacePts + official.SprintPts - float64(base), true
}

// weekendFromResults builds a rules.DriverWeekend from the classifications
// of one round, without overtakes or the driver-of-the-day award.
func weekendFromResults(r *dataset.Round, tla string, row dataset.RaceRow) rules.DriverWeekend {
	w := rules.DriverWeekend{
		QualiPos:   r.Quali[tla],
		GridPos:    row.Grid,
		FinishPos:  row.Pos,
		DNF:        row.DNF,
		FastestLap: row.FastestLap,
	}
	if row.Grid == 0 {
		// A pit-lane start counts as a slot behind the last car.
		w.GridPos = len(r.Race) + 1
	}
	if r.HasSprint {
		if s, ok := r.Sprint[tla]; ok {
			w.HasSprint = true
			w.SprintGrid = s.Grid
			w.SprintPos = s.Pos
			w.SprintDNF = s.DNF
			if s.Grid == 0 {
				w.SprintGrid = len(r.Sprint) + 1
			}
		}
	}
	return w
}

// fieldDNFRate returns the mean retirement rate per car per race, shrunk
// toward a historic base rate of 0.10 so a short or clean sample keeps a
// realistic floor.
func fieldDNFRate(completed []dataset.Round) float64 {
	dnfs, cars := 0.0, 0.0
	for i := range completed {
		for _, row := range completed[i].Race {
			cars++
			if row.DNF {
				dnfs++
			}
		}
	}
	const baseRate, baseStrength = 0.10, 40.0
	return (dnfs + baseRate*baseStrength) / (cars + baseStrength)
}

// pitResid computes the EWMA residual between a constructor's official
// gameday points and the points that the rules derive from its drivers'
// official points plus the qualifying bonus. The residual captures the
// pit-stop component and any systematic table difference.
func (f *fitter) pitResid(cons *dataset.Asset) float64 {
	team := f.teamPoints(cons.TeamID)
	var vals []float64
	var ages []int
	for i := range f.completed {
		r := &f.completed[i]
		official, ok := cons.RoundHistory(r.Round)
		if !ok {
			continue
		}
		derived, ok := team.derived(r, &f.cfg)
		if !ok {
			continue
		}
		vals = append(vals, official.Points-derived)
		ages = append(ages, f.latest-r.Round)
	}
	resid, _ := ewma(vals, ages, 0)
	return resid
}

// teamPoints holds the official points of the drivers of one team.
type teamPoints struct {
	tlas []string
	// pts maps a TLA to the official points per round, and dotd to the
	// driver-of-the-day points per round.
	pts, dotd map[string]map[int]float64
}

// teamPoints collects the official points of each driver of a team.
func (f *fitter) teamPoints(teamID string) teamPoints {
	t := teamPoints{pts: map[string]map[int]float64{}, dotd: map[string]map[int]float64{}}
	drivers := f.d.Drivers()
	for i := range drivers {
		dr := &drivers[i]
		if dr.TeamID != teamID {
			continue
		}
		t.tlas = append(t.tlas, dr.TLA)
		pts := map[int]float64{}
		for j := range dr.History {
			pts[dr.History[j].Gameday] = dr.History[j].Points
		}
		t.pts[dr.TLA] = pts
		t.dotd[dr.TLA] = componentDiff(dr.History, func(h dataset.AssetRound) float64 { return h.Stats.DOTDPts })
	}
	return t
}

// derived returns the constructor points that the rules derive for one
// round from the drivers' official points, without the driver-of-the-day
// points, plus the qualifying bonus. It returns false when the team has no
// driver or a driver has no points for the round.
func (t teamPoints) derived(r *dataset.Round, cfg *rules.Config) (float64, bool) {
	if len(t.tlas) == 0 {
		return 0, false
	}
	derived := 0.0
	inQ2, inQ3 := 0, 0
	for _, tla := range t.tlas {
		p, ok := t.pts[tla][r.Round]
		if !ok {
			return 0, false
		}
		derived += p - t.dotd[tla][r.Round]
		if qp, ok := r.Quali[tla]; ok && qp >= 1 {
			if qp <= cfg.Q2Cutoff {
				inQ2++
			}
			if qp <= cfg.Q3Cutoff {
				inQ3++
			}
		}
	}
	derived += float64(cfg.ConstructorQualiBonusFor(inQ2, inQ3))
	return derived, true
}

// DriverByTLA returns the fitted driver model for a TLA.
func (m Model) DriverByTLA(tla string) (DriverModel, bool) {
	for i := range m.Drivers {
		if m.Drivers[i].TLA == tla {
			return m.Drivers[i], true
		}
	}
	return DriverModel{}, false
}

// SortedDrivers returns the drivers ordered by race pace, best first.
func (m Model) SortedDrivers() []DriverModel {
	out := append([]DriverModel(nil), m.Drivers...)
	slices.SortFunc(out, func(a, b DriverModel) int { return cmp.Compare(a.RaceMu, b.RaceMu) })
	return out
}
