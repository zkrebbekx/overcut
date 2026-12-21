// Package optimize finds the best fantasy team by exact enumeration.
//
// The search space is every legal team: C(22,5) driver sets times C(11,2)
// constructor pairs, about 1.4 million teams. The optimizer scores every
// one, so the result is the true optimum for the given projections — not a
// heuristic.
package optimize

import (
	"sort"
)

// Asset is one selectable asset.
type Asset struct {
	ID     string
	Name   string
	Kind   string // "driver" or "constructor"
	Price  float64
	Points float64 // projected points for the scoring round
}

// Options controls one optimization run.
type Options struct {
	// Budget is the spending cap in millions. Ignored with the Limitless
	// chip.
	Budget float64
	// DriverSlots and ConstructorSlots set the team shape.
	DriverSlots      int
	ConstructorSlots int
	// BoostMultiplier is the regular Boost on the best driver. Zero means
	// the default of 2.
	BoostMultiplier int
	// ExtraBoost applies the x3 chip: the best driver scores triple and
	// the regular Boost moves to the second-best driver.
	ExtraBoost bool
	// ExtraBoostMultiplier is the chip multiplier. Zero means 3.
	ExtraBoostMultiplier int
	// CurrentTeam holds the asset IDs of the team now. When set, the
	// optimizer charges the transfer penalty for changes beyond the free
	// allowance.
	CurrentTeam []string
	// FreeTransfers is the free transfer allowance. Ignored when
	// CurrentTeam is empty.
	FreeTransfers int
	// TransferPenalty is the points cost per extra transfer (a negative
	// number, from the rules).
	TransferPenalty int
	// Limitless removes the budget cap for this run.
	Limitless bool
	// Wildcard removes the transfer penalty for this run.
	Wildcard bool
	// TopN is the result count. Zero returns one team.
	TopN int
}

// Team is one scored team.
type Team struct {
	Drivers      []Asset
	Constructors []Asset
	CaptainID    string // the driver with the highest multiplier
	BoostID      string // the driver with the regular Boost when the x3 chip is played

	Cost      float64
	RawPoints float64 // sum of asset points without boosts or penalty
	Captain   float64 // extra points from all boost multipliers
	Transfers int     // changes from the current team
	Penalty   float64 // transfer penalty (zero or negative)
	Score     float64 // RawPoints + Captain + Penalty
}

// Best enumerates every legal team and returns the TopN best by Score.
func Best(assets []Asset, opt Options) []Team {
	opt.setDefaults()
	var drivers, cons []Asset
	for i := range assets {
		switch assets[i].Kind {
		case kindDriver:
			drivers = append(drivers, assets[i])
		case kindConstructor:
			cons = append(cons, assets[i])
		}
	}
	if len(drivers) < opt.DriverSlots || len(cons) < opt.ConstructorSlots {
		return nil
	}
	s := newSearch(drivers, cons, &opt)
	s.scan()
	return s.top
}

// The asset kinds.
const (
	kindDriver      = "driver"
	kindConstructor = "constructor"
)

// setDefaults sets the zero fields that have a default.
func (opt *Options) setDefaults() {
	if opt.TopN <= 0 {
		opt.TopN = 1
	}
	if opt.BoostMultiplier == 0 {
		opt.BoostMultiplier = 2
	}
	if opt.ExtraBoostMultiplier == 0 {
		opt.ExtraBoostMultiplier = 3
	}
}

// agg holds the precomputed totals of one driver set or constructor set.
type agg struct {
	idx     []int
	cost    float64
	points  float64
	best    float64 // best driver points, for the top multiplier
	second  float64 // second-best driver points, for the x3 chip
	bestIdx int
	secIdx  int
	keepers int // members already on the current team
}

// search is the state of one exhaustive team search.
type search struct {
	opt          *Options
	drivers      []Asset
	cons         []Asset
	hasCurrent   bool
	dAggs, cAggs []agg
	slots        int
	boostX       float64
	extraX       float64

	top   []Team
	worst float64
}

func newSearch(drivers, cons []Asset, opt *Options) *search {
	current := map[string]bool{}
	for _, id := range opt.CurrentTeam {
		current[id] = true
	}
	s := &search{
		opt:        opt,
		drivers:    drivers,
		cons:       cons,
		hasCurrent: len(current) > 0,
		slots:      opt.DriverSlots + opt.ConstructorSlots,
		boostX:     float64(opt.BoostMultiplier - 1),
		extraX:     float64(opt.ExtraBoostMultiplier - 1),
		worst:      -1e18,
	}
	driverSets := combinations(len(drivers), opt.DriverSlots)
	s.dAggs = make([]agg, 0, len(driverSets))
	for _, set := range driverSets {
		s.dAggs = append(s.dAggs, driverAgg(drivers, set, current))
	}
	conPairs := combinations(len(cons), opt.ConstructorSlots)
	s.cAggs = make([]agg, 0, len(conPairs))
	for _, set := range conPairs {
		s.cAggs = append(s.cAggs, consAgg(cons, set, current))
	}
	return s
}

// driverAgg returns the totals of one driver set, with its best and
// second-best driver.
func driverAgg(drivers []Asset, set []int, current map[string]bool) agg {
	a := agg{idx: set, bestIdx: -1, secIdx: -1}
	for _, i := range set {
		d := &drivers[i]
		a.cost += d.Price
		a.points += d.Points
		switch {
		case a.bestIdx < 0 || d.Points > a.best:
			a.second, a.secIdx = a.best, a.bestIdx
			a.best, a.bestIdx = d.Points, i
		case a.secIdx < 0 || d.Points > a.second:
			a.second, a.secIdx = d.Points, i
		}
		if current[d.ID] {
			a.keepers++
		}
	}
	return a
}

// consAgg returns the totals of one constructor set.
func consAgg(cons []Asset, set []int, current map[string]bool) agg {
	a := agg{idx: set}
	for _, i := range set {
		c := &cons[i]
		a.cost += c.Price
		a.points += c.Points
		if current[c.ID] {
			a.keepers++
		}
	}
	return a
}

// scan scores the team of each driver set and constructor set, and keeps
// the top N. The loop runs once per legal team, so it stays small.
func (s *search) scan() {
	opt := s.opt
	for i := range s.dAggs {
		da := &s.dAggs[i]
		for j := range s.cAggs {
			ca := &s.cAggs[j]
			cost := da.cost + ca.cost
			if !opt.Limitless && cost > opt.Budget+1e-9 {
				continue
			}
			// The x3 chip triples the best driver; the regular Boost then
			// doubles the second-best. Without the chip, the Boost doubles
			// the best.
			captain := s.boostX * da.best
			if opt.ExtraBoost {
				captain = s.extraX*da.best + s.boostX*da.second
			}
			transfers, penalty := s.transfers(da, ca)
			score := da.points + ca.points + captain + penalty
			if len(s.top) == opt.TopN && score <= s.worst {
				continue
			}
			s.keep(da, ca, Team{
				Cost:      cost,
				RawPoints: da.points + ca.points,
				Captain:   captain,
				Transfers: transfers,
				Penalty:   penalty,
				Score:     score,
			})
		}
	}
}

// keep adds the assets of the two sets to t and inserts t in the top N.
func (s *search) keep(da, ca *agg, t Team) {
	for _, i := range da.idx {
		t.Drivers = append(t.Drivers, s.drivers[i])
	}
	t.CaptainID = s.drivers[da.bestIdx].ID
	if s.opt.ExtraBoost && da.secIdx >= 0 {
		t.BoostID = s.drivers[da.secIdx].ID
	}
	for _, i := range ca.idx {
		t.Constructors = append(t.Constructors, s.cons[i])
	}
	s.top = insertTop(s.top, &t, s.opt.TopN)
	s.worst = s.top[len(s.top)-1].Score
}

// transfers returns the transfer count from the current team and the
// penalty for the transfers beyond the free allowance.
func (s *search) transfers(da, ca *agg) (count int, penalty float64) {
	if !s.hasCurrent {
		return 0, 0
	}
	count = s.slots - da.keepers - ca.keepers
	if s.opt.Wildcard {
		return count, 0
	}
	if extra := count - s.opt.FreeTransfers; extra > 0 {
		penalty = float64(extra * s.opt.TransferPenalty)
	}
	return count, penalty
}

// insertTop inserts a team into a descending top-N list.
func insertTop(top []Team, t *Team, n int) []Team {
	i := sort.Search(len(top), func(i int) bool { return top[i].Score < t.Score })
	top = append(top, Team{})
	copy(top[i+1:], top[i:])
	top[i] = *t
	if len(top) > n {
		top = top[:n]
	}
	return top
}

// combinations returns every k-subset of [0, n) as index slices.
func combinations(n, k int) [][]int {
	var out [][]int
	idx := make([]int, k)
	for i := range idx {
		idx[i] = i
	}
	for {
		out = append(out, append([]int(nil), idx...))
		i := k - 1
		for i >= 0 && idx[i] == n-k+i {
			i--
		}
		if i < 0 {
			return out
		}
		idx[i]++
		for j := i + 1; j < k; j++ {
			idx[j] = idx[j-1] + 1
		}
	}
}
