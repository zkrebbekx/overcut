// Package backtest measures the projection model on past rounds.
//
// For every finished round, the backtest fits the model only on the rounds
// before it, projects the round, and scores the projection against the
// official fantasy points. The report also scores two naive baselines, so
// the model's edge is visible and honest.
package backtest

import (
	"cmp"
	"math"
	"slices"

	"github.com/zkrebbekx/overcut/internal/dataset"
	"github.com/zkrebbekx/overcut/model"
	"github.com/zkrebbekx/overcut/optimize"
	"github.com/zkrebbekx/overcut/rules"
)

// StartRound is the first projected round. Earlier rounds have too little
// training history.
const StartRound = 4

// RoundResult is the accuracy of one projected round.
type RoundResult struct {
	Round int
	Name  string

	DriverMAE   float64
	ConsMAE     float64
	SpearmanRho float64 // rank correlation over drivers

	// The same measures with the qualifying result and the official grid
	// known: the Sunday-morning forecast.
	GridDriverMAE   float64
	GridSpearmanRho float64
	GridTeamPts     float64

	// Coverage is the share of drivers whose actual points fell inside the
	// projected P10–P90 range; a calibrated model scores about 0.8.
	Coverage     float64
	GridCoverage float64

	// Team points: what the projected optimal team really scored versus
	// the hindsight optimum and versus a naive team.
	ModelTeamPts     float64
	NaiveTeamPts     float64
	HindsightTeamPts float64
}

// Report is the pooled backtest result.
type Report struct {
	Rounds []RoundResult

	DriverMAE      float64
	ConsMAE        float64
	MeanSpearman   float64
	BaselinePrev   float64 // driver MAE of the previous-round baseline
	BaselineSeason float64 // driver MAE of the season-mean baseline

	GridDriverMAE    float64 // with qualifying and grid known
	GridMeanSpearman float64
	GridTeamPts      float64
	Coverage         float64 // share of drivers inside P10–P90, pre-qualifying
	GridCoverage     float64 // the same with the grid known

	ModelTeamPts     float64
	NaiveTeamPts     float64
	HindsightTeamPts float64
}

// Options sets up a backtest run.
type Options struct {
	// Sims is the simulation count per round.
	Sims int
	// Seed is the random seed of each simulation.
	Seed uint64
	// GridInfluence is the weight of the grid slot in the race finish
	// score. Use model.DefaultGridInfluence unless you calibrate it.
	GridInfluence float64
}

// Run executes the walk-forward backtest.
func Run(d dataset.Data, cfg rules.Config, opts Options) Report {
	var rep Report
	var pooledPrev, pooledSeason []float64
	completed := d.CompletedRounds()
	for i := range completed {
		round := &completed[i]
		if round.Round < StartRound {
			continue
		}
		sc := runRound(d, cfg, round, opts)
		rep.Rounds = append(rep.Rounds, sc.rr)
		pooledPrev = append(pooledPrev, sc.prev...)
		pooledSeason = append(pooledSeason, sc.season...)
	}
	if len(rep.Rounds) == 0 {
		return rep
	}
	rep.average()
	rep.BaselinePrev = mean(pooledPrev)
	rep.BaselineSeason = mean(pooledSeason)
	return rep
}

// average sets the pooled measures to the mean over the rounds.
func (rep *Report) average() {
	n := float64(len(rep.Rounds))
	for i := range rep.Rounds {
		rr := &rep.Rounds[i]
		rep.DriverMAE += rr.DriverMAE / n
		rep.ConsMAE += rr.ConsMAE / n
		rep.MeanSpearman += rr.SpearmanRho / n
		rep.GridDriverMAE += rr.GridDriverMAE / n
		rep.GridMeanSpearman += rr.GridSpearmanRho / n
		rep.GridTeamPts += rr.GridTeamPts / n
		rep.Coverage += rr.Coverage / n
		rep.GridCoverage += rr.GridCoverage / n
		rep.ModelTeamPts += rr.ModelTeamPts / n
		rep.NaiveTeamPts += rr.NaiveTeamPts / n
		rep.HindsightTeamPts += rr.HindsightTeamPts / n
	}
}

// roundScore accumulates the accuracy of one projected round.
type roundScore struct {
	rr     RoundResult
	nD, nC float64

	projD, gridD, actD []float64
	// prev and season are the driver errors of the two naive baselines.
	prev, season []float64
}

// runRound fits the model on the rounds before round, projects round
// without and with the grid known, and scores both projections.
func runRound(d dataset.Data, cfg rules.Config, round *dataset.Round, opts Options) *roundScore {
	m := model.Fit(d, cfg, round.Round-1)
	m.GridInfluence = opts.GridInfluence
	sim := m.Simulate(round.Round, round.HasSprint, opts.Sims, opts.Seed)
	// The Sunday-morning forecast: qualifying and the official grid known.
	gridSim := m.SimulateWith(round.Round, round.HasSprint, opts.Sims, opts.Seed, gridConditions(round))

	sc := &roundScore{rr: RoundResult{Round: round.Round, Name: round.Name}}
	for i := range d.Assets {
		sc.add(&d.Assets[i], round.Round, sim, gridSim)
	}
	sc.finish()

	rr := &sc.rr
	rr.ModelTeamPts = teamActualPoints(d, cfg, round.Round, projections(d, sim, round.Round))
	rr.GridTeamPts = teamActualPoints(d, cfg, round.Round, projections(d, gridSim, round.Round))
	rr.NaiveTeamPts = teamActualPoints(d, cfg, round.Round, naiveProjections(d, round.Round))
	rr.HindsightTeamPts = teamActualPoints(d, cfg, round.Round, actualAsProjection(d, round.Round))
	return sc
}

// gridConditions returns the known qualifying, grid and sprint result of a
// finished round.
func gridConditions(round *dataset.Round) model.Conditions {
	cond := model.Conditions{
		Quali: positions(round.QualiOrder()),
		Grid:  positions(round.GridOrder()),
	}
	finish, sgrid, dnf := round.SprintOrder()
	if finish == nil {
		return cond
	}
	cond.SprintGrid = positions(sgrid)
	cond.SprintDNF = dnf
	cond.SprintFinish = map[string]int{}
	pos := 1
	for _, tla := range finish {
		if dnf[tla] {
			continue
		}
		cond.SprintFinish[tla] = pos
		pos++
	}
	return cond
}

// add scores the projections of one asset against its official points.
func (sc *roundScore) add(a *dataset.Asset, round int, sim, gridSim model.SimResult) {
	actual, ok := a.RoundHistory(round)
	if !ok {
		return
	}
	proj, ok := sim.ByID(a.ID)
	if !ok {
		return
	}
	gproj, _ := gridSim.ByID(a.ID)
	err := math.Abs(proj.Mean - actual.Points)
	rr := &sc.rr
	if a.Kind != dataset.KindDriver {
		rr.ConsMAE += err
		sc.nC++
		return
	}
	rr.DriverMAE += err
	rr.GridDriverMAE += math.Abs(gproj.Mean - actual.Points)
	if actual.Points >= proj.P10 && actual.Points <= proj.P90 {
		rr.Coverage++
	}
	if actual.Points >= gproj.P10 && actual.Points <= gproj.P90 {
		rr.GridCoverage++
	}
	sc.nD++
	sc.projD = append(sc.projD, proj.Mean)
	sc.gridD = append(sc.gridD, gproj.Mean)
	sc.actD = append(sc.actD, actual.Points)
	sc.prev = append(sc.prev, math.Abs(prevPoints(a, round)-actual.Points))
	sc.season = append(sc.season, math.Abs(seasonMean(a, round)-actual.Points))
}

// finish turns the sums into means and sets the rank correlations.
func (sc *roundScore) finish() {
	rr := &sc.rr
	if sc.nD > 0 {
		rr.DriverMAE /= sc.nD
		rr.GridDriverMAE /= sc.nD
		rr.Coverage /= sc.nD
		rr.GridCoverage /= sc.nD
	}
	if sc.nC > 0 {
		rr.ConsMAE /= sc.nC
	}
	rr.SpearmanRho = spearman(sc.projD, sc.actD)
	rr.GridSpearmanRho = spearman(sc.gridD, sc.actD)
}

// projections converts a simulation into optimizer assets priced at the
// round's real prices.
func projections(d dataset.Data, sim model.SimResult, round int) []optimize.Asset {
	var out []optimize.Asset
	for i := range d.Assets {
		a := &d.Assets[i]
		h, ok := a.RoundHistory(round)
		if !ok {
			continue
		}
		proj, ok := sim.ByID(a.ID)
		if !ok {
			continue
		}
		out = append(out, optimize.Asset{
			ID: a.ID, Name: a.Name, Kind: string(a.Kind),
			Price: h.Price, Points: proj.Mean,
		})
	}
	return out
}

// naiveProjections prices every asset at the round's real price and
// projects the previous round's points — the "pick last week's scorers"
// strategy.
func naiveProjections(d dataset.Data, round int) []optimize.Asset {
	var out []optimize.Asset
	for i := range d.Assets {
		a := &d.Assets[i]
		h, ok := a.RoundHistory(round)
		if !ok {
			continue
		}
		out = append(out, optimize.Asset{
			ID: a.ID, Name: a.Name, Kind: string(a.Kind),
			Price: h.Price, Points: prevPoints(a, round),
		})
	}
	return out
}

// actualAsProjection uses the round's real points — the hindsight optimum.
func actualAsProjection(d dataset.Data, round int) []optimize.Asset {
	var out []optimize.Asset
	for i := range d.Assets {
		a := &d.Assets[i]
		h, ok := a.RoundHistory(round)
		if !ok {
			continue
		}
		out = append(out, optimize.Asset{
			ID: a.ID, Name: a.Name, Kind: string(a.Kind),
			Price: h.Price, Points: h.Points,
		})
	}
	return out
}

// teamActualPoints optimizes a team on the given projections, then scores
// that team with the round's official points, captain included.
func teamActualPoints(d dataset.Data, cfg rules.Config, round int, assets []optimize.Asset) float64 {
	teams := optimize.Best(assets, optimize.Options{
		Budget:           cfg.Budget,
		DriverSlots:      cfg.TeamDrivers,
		ConstructorSlots: cfg.TeamConstructors,
		TopN:             1,
	})
	if len(teams) == 0 {
		return 0
	}
	t := teams[0]

	actual := map[string]float64{}
	for i := range d.Assets {
		a := &d.Assets[i]
		if h, ok := a.RoundHistory(round); ok {
			actual[a.ID] = h.Points
		}
	}
	total := 0.0
	bestDriver := math.Inf(-1)
	for _, dr := range t.Drivers {
		total += actual[dr.ID]
		if actual[dr.ID] > bestDriver {
			bestDriver = actual[dr.ID]
		}
	}
	for _, c := range t.Constructors {
		total += actual[c.ID]
	}
	// The captain is chosen before the race on projected points; score the
	// double on the projected captain's actual points.
	total += actual[t.CaptainID]
	return total
}

// positions converts an order of driver codes from P1 into a position map.
func positions(order []string) map[string]int {
	if order == nil {
		return nil
	}
	out := map[string]int{}
	for i, tla := range order {
		out[tla] = i + 1
	}
	return out
}

func prevPoints(a *dataset.Asset, round int) float64 {
	if h, ok := a.RoundHistory(round - 1); ok {
		return h.Points
	}
	return 0
}

func seasonMean(a *dataset.Asset, round int) float64 {
	var sum, n float64
	for i := range a.History {
		if h := &a.History[i]; h.Gameday < round {
			sum += h.Points
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / n
}

func mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := 0.0
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

// spearman computes the Spearman rank correlation of two paired samples.
func spearman(a, b []float64) float64 {
	if len(a) != len(b) || len(a) < 3 {
		return 0
	}
	ra, rb := ranks(a), ranks(b)
	var ma, mb float64
	for i := range ra {
		ma += ra[i]
		mb += rb[i]
	}
	ma /= float64(len(ra))
	mb /= float64(len(rb))
	var cov, va, vb float64
	for i := range ra {
		cov += (ra[i] - ma) * (rb[i] - mb)
		va += (ra[i] - ma) * (ra[i] - ma)
		vb += (rb[i] - mb) * (rb[i] - mb)
	}
	if va == 0 || vb == 0 {
		return 0
	}
	return cov / math.Sqrt(va*vb)
}

// ranks returns average ranks, with ties sharing the mean rank.
func ranks(v []float64) []float64 {
	idx := make([]int, len(v))
	for i := range idx {
		idx[i] = i
	}
	slices.SortFunc(idx, func(a, b int) int { return cmp.Compare(v[a], v[b]) })
	out := make([]float64, len(v))
	for i := 0; i < len(idx); {
		j := i
		for j < len(idx) && v[idx[j]] == v[idx[i]] {
			j++
		}
		avg := float64(i+j-1)/2 + 1
		for k := i; k < j; k++ {
			out[idx[k]] = avg
		}
		i = j
	}
	return out
}
