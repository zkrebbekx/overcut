package model

import (
	"cmp"
	"math"
	"math/rand/v2"
	"slices"

	"github.com/zkrebbekx/overcut/rules"
)

// Projection is the simulated fantasy-point distribution of one asset.
type Projection struct {
	AssetID string
	Name    string
	Kind    string // "driver" or "constructor"

	Mean float64
	SD   float64
	P10  float64
	P50  float64
	P90  float64
	// MeanNN is the mean under the No Negative chip, which floors every
	// negative scoring category at zero.
	MeanNN float64
}

// SimResult holds the projections of one simulated round.
type SimResult struct {
	Round     int
	HasSprint bool
	Sims      int
	Assets    []Projection
	projByID  map[string]*Projection

	// Samples holds every simulated score per asset ID, in simulation
	// order, so a caller can combine assets with their real joint
	// distribution. SamplesNN holds the same under the No Negative chip.
	Samples   map[string][]float64
	SamplesNN map[string][]float64
}

// ByID returns the projection for one asset ID.
func (s SimResult) ByID(id string) (Projection, bool) {
	p, ok := s.projByID[id]
	if !ok {
		return Projection{}, false
	}
	return *p, true
}

// Conditions holds what is already known about the weekend at simulation
// time. Every field is optional. Keys are driver TLAs.
type Conditions struct {
	// Quali is the actual qualifying classification (1-based). When set,
	// the model does not sample qualifying.
	Quali map[string]int
	// Grid is the actual starting grid after penalties (1-based). When
	// unset, the grid follows the qualifying order with BackOfGrid
	// drivers moved to the back.
	Grid map[string]int
	// BackOfGrid lists drivers that start from the back of the grid.
	BackOfGrid []string
	// Practice is a practice classification (1-based), used as a pace
	// prior when qualifying is unknown. Half the weight goes to practice
	// and half to season form.
	Practice map[string]int

	// SprintGrid and SprintFinish are the actual sprint grid and sprint
	// classification (1-based) on a sprint weekend. SprintGrid is known
	// once sprint qualifying has run; SprintFinish once the sprint has
	// run. SprintDNF lists the cars that did not classify. When
	// SprintFinish is set the model does not sample the sprint leg; when
	// only SprintGrid is set the model samples the sprint from that grid.
	SprintGrid   map[string]int
	SprintFinish map[string]int
	SprintDNF    map[string]bool
}

// DefaultGridInfluence is the default weight of the grid slot in the race
// finish score. The remainder of the weight goes to season race pace. The
// value is calibrated on the walk-forward backtest with the grid known.
const DefaultGridInfluence = 0.35

// Simulate runs a Monte Carlo simulation of one round and returns the
// fantasy-point distribution per asset. The same seed gives the same
// result.
func (m Model) Simulate(round int, hasSprint bool, sims int, seed uint64) SimResult {
	return m.SimulateWith(round, hasSprint, sims, seed, Conditions{})
}

// SimulateWith runs Simulate with known weekend conditions.
func (m Model) SimulateWith(round int, hasSprint bool, sims int, seed uint64, cond Conditions) SimResult {
	pm := m
	pm.Drivers = withPractice(m.Drivers, cond.Practice)
	// The simulation is a seeded Monte Carlo: the same seed must give the
	// same projection, so it uses a deterministic generator.
	s := newSimulator(&pm, cond, sims, rand.New(rand.NewPCG(seed, uint64(round)))) //nolint:gosec // G404: reproducible Monte Carlo, not security.
	s.hasSprint = hasSprint
	for range sims {
		s.weekend()
	}
	return s.result(round, hasSprint, sims)
}

// withPractice returns a copy of drivers with the practice prior applied to
// the pace estimates: half the weight goes to practice and half to form.
func withPractice(drivers []DriverModel, practice map[string]int) []DriverModel {
	out := append([]DriverModel(nil), drivers...)
	for i := range out {
		if p, ok := practice[out[i].TLA]; ok && p > 0 {
			out[i].QualiMu = 0.5*out[i].QualiMu + 0.5*float64(p)
			out[i].RaceMu = 0.5*out[i].RaceMu + 0.5*float64(p)
		}
	}
	return out
}

// simulator holds the state of one Monte Carlo run. Each simulated weekend
// draws from rng in a fixed order, so the same seed gives the same result.
type simulator struct {
	// hasSprint reports that the weekend has a sprint.
	hasSprint bool
	m         *Model
	cond      Conditions
	rng       *rand.Rand
	n         int
	back      map[string]bool

	scores   []float64
	weekends []rules.DriverWeekend

	samples   map[string][]float64
	samplesNN map[string][]float64
}

func newSimulator(m *Model, cond Conditions, sims int, rng *rand.Rand) *simulator {
	s := &simulator{
		m:         m,
		cond:      cond,
		rng:       rng,
		n:         len(m.Drivers),
		back:      map[string]bool{},
		scores:    make([]float64, len(m.Drivers)),
		weekends:  make([]rules.DriverWeekend, len(m.Drivers)),
		samples:   map[string][]float64{},
		samplesNN: map[string][]float64{},
	}
	for _, tla := range cond.BackOfGrid {
		s.back[tla] = true
	}
	for i := range m.Drivers {
		id := m.Drivers[i].AssetID
		s.samples[id] = make([]float64, 0, sims)
		s.samplesNN[id] = make([]float64, 0, sims)
	}
	for _, cm := range m.Constructors {
		s.samples[cm.AssetID] = make([]float64, 0, sims)
		s.samplesNN[cm.AssetID] = make([]float64, 0, sims)
	}
	return s
}

// sprintLeg is the simulated sprint of one weekend.
type sprintLeg struct {
	grid, pos []int
	dnf       []bool
}

// weekend simulates one weekend and adds each asset's score to the samples.
func (s *simulator) weekend() {
	qualiPos := s.qualifying()
	gridPos := s.fixedGrid(qualiPos)
	if gridPos == nil {
		gridPos = qualiPos
	}
	dnf, racePos := s.race(gridPos)

	// Fastest lap and driver of the day: one winner each, sampled in
	// proportion to the fitted probability. A retired car cannot take the
	// fastest lap in the model.
	flWinner := pickWeighted(s.rng, s.m.Drivers, dnf, func(dm *DriverModel) float64 { return dm.FLProb })
	dotdWinner := pickWeighted(s.rng, s.m.Drivers, nil, func(dm *DriverModel) float64 { return dm.DOTDProb })

	var sprint sprintLeg
	if s.hasSprint {
		sprint = s.sprint()
	}
	for i := range s.m.Drivers {
		s.weekends[i] = rules.DriverWeekend{
			QualiPos:  qualiPos[i],
			GridPos:   gridPos[i],
			FinishPos: racePos[i],
			DNF:       dnf[i],
			// Overtake points come from the fitted per-weekend rate. The
			// rules award one point per overtake in the race and in the
			// sprint alike, so the model books the whole weekend rate in
			// the race leg.
			Overtakes:  poisson(s.rng, s.m.Drivers[i].OvertakeLambda),
			FastestLap: i == flWinner,
			DOTD:       i == dotdWinner,
		}
		if s.hasSprint {
			s.weekends[i].HasSprint = true
			s.weekends[i].SprintGrid = sprint.grid[i]
			s.weekends[i].SprintPos = sprint.pos[i]
			s.weekends[i].SprintDNF = sprint.dnf[i]
		}
	}
	s.score()
}

// qualifying returns the qualifying positions: the known classification, or
// a ranked sample of each driver's pace.
func (s *simulator) qualifying() []int {
	if len(s.cond.Quali) > 0 {
		pos := make([]int, s.n)
		for i := range s.m.Drivers {
			pos[i] = s.cond.Quali[s.m.Drivers[i].TLA]
		}
		return pos
	}
	return s.samplePace()
}

// samplePace samples a qualifying pace score per driver and ranks them.
func (s *simulator) samplePace() []int {
	for i := range s.m.Drivers {
		dm := &s.m.Drivers[i]
		s.scores[i] = dm.QualiMu + s.rng.NormFloat64()*dm.QualiSD
	}
	return rank(s.scores)
}

// fixedGrid resolves the starting grid from the known conditions given a
// qualifying order, or returns nil when nothing is known.
func (s *simulator) fixedGrid(qualiPos []int) []int {
	if len(s.cond.Grid) == 0 && len(s.back) == 0 {
		return nil
	}
	grid := make([]int, s.n)
	if len(s.cond.Grid) > 0 {
		for i := range s.m.Drivers {
			if g, ok := s.cond.Grid[s.m.Drivers[i].TLA]; ok && g > 0 {
				grid[i] = g
			} else {
				grid[i] = qualiPos[i]
			}
		}
		return grid
	}
	// Move the penalized drivers behind the rest, in qualifying order.
	keys := make([]float64, s.n)
	for i := range s.m.Drivers {
		keys[i] = float64(qualiPos[i])
		if s.back[s.m.Drivers[i].TLA] {
			keys[i] += 100
		}
	}
	return rank(keys)
}

// race samples retirements, then ranks the classified cars by a race-pace
// score that blends season pace with the grid slot. A retired car takes no
// classified position.
func (s *simulator) race(gridPos []int) (dnf []bool, pos []int) {
	return s.runRace(gridPos, 1)
}

// runRace samples one race over a grid. dnfScale scales the retirement
// risk: a sprint is about a third of a race distance.
func (s *simulator) runRace(gridPos []int, dnfScale float64) (dnf []bool, pos []int) {
	dnf = make([]bool, s.n)
	g := s.m.GridInfluence
	for i := range s.m.Drivers {
		dm := &s.m.Drivers[i]
		dnf[i] = s.rng.Float64() < dm.DNFProb/dnfScale
		pace := (1-g)*dm.RaceMu + g*float64(gridPos[i])
		s.scores[i] = pace + s.rng.NormFloat64()*dm.RaceSD
		if dnf[i] {
			s.scores[i] += 1000 // rank retired cars last
		}
	}
	return dnf, rank(s.scores)
}

// sprint returns the sprint leg: the known result when the sprint has run,
// otherwise a sample over the known or a sampled sprint grid.
func (s *simulator) sprint() sprintLeg {
	if len(s.cond.SprintFinish) > 0 {
		leg := sprintLeg{grid: s.knownSprintGrid(), pos: make([]int, s.n), dnf: make([]bool, s.n)}
		for i := range s.m.Drivers {
			tla := s.m.Drivers[i].TLA
			leg.pos[i] = s.cond.SprintFinish[tla]
			leg.dnf[i] = s.cond.SprintDNF[tla] || leg.pos[i] == 0
		}
		return leg
	}
	var grid []int
	if len(s.cond.SprintGrid) > 0 {
		grid = s.knownSprintGrid()
	} else {
		grid = s.samplePace()
	}
	dnf, pos := s.runRace(grid, 3)
	return sprintLeg{grid: grid, pos: pos, dnf: dnf}
}

// knownSprintGrid returns the known sprint grid. A driver without a slot
// starts last.
func (s *simulator) knownSprintGrid() []int {
	grid := make([]int, s.n)
	for i := range s.m.Drivers {
		grid[i] = s.cond.SprintGrid[s.m.Drivers[i].TLA]
		if grid[i] == 0 {
			grid[i] = s.n
		}
	}
	return grid
}

// score adds the score of each driver and constructor for the simulated
// weekend to the samples.
func (s *simulator) score() {
	for i := range s.m.Drivers {
		id := s.m.Drivers[i].AssetID
		bd := s.m.Rules.DriverBreakdown(s.weekends[i])
		s.samples[id] = append(s.samples[id], float64(bd.Total()))
		s.samplesNN[id] = append(s.samplesNN[id], float64(bd.NoNegative()))
	}
	for _, cm := range s.m.Constructors {
		var ws []rules.DriverWeekend
		for i := range s.m.Drivers {
			if s.m.Drivers[i].TeamID == cm.TeamID {
				ws = append(ws, s.weekends[i])
			}
		}
		if len(ws) != 2 {
			continue
		}
		total, nn := s.m.Rules.ConstructorPointsBoth(ws[0], ws[1], 0)
		s.samples[cm.AssetID] = append(s.samples[cm.AssetID], float64(total)+cm.PitResid)
		s.samplesNN[cm.AssetID] = append(s.samplesNN[cm.AssetID], float64(nn)+math.Max(cm.PitResid, 0))
	}
}

// result summarizes the samples into the projections of each asset.
func (s *simulator) result(round int, hasSprint bool, sims int) SimResult {
	res := SimResult{
		Round: round, HasSprint: hasSprint, Sims: sims, projByID: map[string]*Projection{},
		Samples: s.samples, SamplesNN: s.samplesNN,
	}
	add := func(id, name, kind string) {
		sample := s.samples[id]
		if len(sample) == 0 {
			return
		}
		p := Summarize(sample)
		p.MeanNN = mean(s.samplesNN[id])
		p.AssetID, p.Name, p.Kind = id, name, kind
		res.Assets = append(res.Assets, p)
	}
	for i := range s.m.Drivers {
		dm := &s.m.Drivers[i]
		add(dm.AssetID, dm.Name, "driver")
	}
	for _, cm := range s.m.Constructors {
		add(cm.AssetID, cm.Name, "constructor")
	}
	for i := range res.Assets {
		res.projByID[res.Assets[i].AssetID] = &res.Assets[i]
	}
	return res
}

// rank returns the 1-based rank of each score, lowest first.
func rank(scores []float64) []int {
	type slot struct {
		idx   int
		score float64
	}
	slots := make([]slot, len(scores))
	for i, sc := range scores {
		slots[i] = slot{i, sc}
	}
	slices.SortFunc(slots, func(a, b slot) int { return cmp.Compare(a.score, b.score) })
	pos := make([]int, len(scores))
	for p, sl := range slots {
		pos[sl.idx] = p + 1
	}
	return pos
}

func mean(sample []float64) float64 {
	if len(sample) == 0 {
		return 0
	}
	var sum float64
	for _, v := range sample {
		sum += v
	}
	return sum / float64(len(sample))
}

// Summarize computes the moments and percentiles of a sample.
func Summarize(sample []float64) Projection {
	s := append([]float64(nil), sample...)
	slices.Sort(s)
	var sum float64
	for _, v := range s {
		sum += v
	}
	mean := sum / float64(len(s))
	var sv float64
	for _, v := range s {
		sv += (v - mean) * (v - mean)
	}
	pct := func(p float64) float64 {
		idx := int(p * float64(len(s)-1))
		return s[idx]
	}
	return Projection{
		Mean: mean,
		SD:   math.Sqrt(sv / float64(len(s))),
		P10:  pct(0.10),
		P50:  pct(0.50),
		P90:  pct(0.90),
	}
}

// pickWeighted samples one driver index in proportion to a weight, and
// skips excluded drivers. It returns -1 when every weight is zero.
func pickWeighted(rng *rand.Rand, drivers []DriverModel, excluded []bool, w func(*DriverModel) float64) int {
	total := 0.0
	for i := range drivers {
		if i < len(excluded) && excluded[i] {
			continue
		}
		total += w(&drivers[i])
	}
	if total <= 0 {
		return -1
	}
	r := rng.Float64() * total
	for i := range drivers {
		if i < len(excluded) && excluded[i] {
			continue
		}
		r -= w(&drivers[i])
		if r <= 0 {
			return i
		}
	}
	return -1
}

// poisson samples a Poisson count with mean lambda by inversion.
func poisson(rng *rand.Rand, lambda float64) int {
	if lambda <= 0 {
		return 0
	}
	l := math.Exp(-lambda)
	k := 0
	p := 1.0
	for {
		p *= rng.Float64()
		if p <= l {
			return k
		}
		k++
		if k > 50 {
			return k
		}
	}
}
