// Command overcut is an F1 Fantasy analysis toolkit.
//
// Run `overcut help` for the command list.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/zkrebbekx/overcut/backtest"
	"github.com/zkrebbekx/overcut/internal/dataset"
	"github.com/zkrebbekx/overcut/internal/engine"
	"github.com/zkrebbekx/overcut/internal/server"
	"github.com/zkrebbekx/overcut/internal/xerr"
	"github.com/zkrebbekx/overcut/model"
	"github.com/zkrebbekx/overcut/optimize"
	"github.com/zkrebbekx/overcut/price"
	"github.com/zkrebbekx/overcut/rules"
	"github.com/zkrebbekx/overcut/web"
)

const usage = `overcut — F1 Fantasy analysis toolkit

Usage:
  overcut sync       [-season 2026] [-when-due]     download season data
  overcut project    [-sims 20000] [-round N]       project the next round
  overcut optimize   [-team VER,NOR,...] [options]  find the best team
  overcut prices                                    predict price changes
  overcut backtest   [-sims 5000]                   measure model accuracy
  overcut hindsight  [-round N] [-top 5]            best team for a past round
  overcut review     [-round N] [-team LIST]        projection vs actual for a past round
  overcut serve      [-addr 127.0.0.1:8080]         web UI + JSON API

Common flags:
  -data PATH    dataset file (default ~/.overcut/season<year>.json)
  -season YEAR  season (default 2026)
  -rules PATH   scoring-rules JSON override

Optimize flags:
  -team LIST    current team: driver TLAs and constructor names, comma-set
  -free N       free transfers available (default 2)
  -chip NAME    wildcard | limitless | 3x
  -budget X     budget in millions (default from rules)
  -risk MODE    mean | p10 | p90  (projection quantile to optimize)
  -top N        show the N best teams (default 5)
`

func main() {
	if len(os.Args) < 2 {
		fmt.Print(usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "sync":
		err = cmdSync(args)
	case "project":
		err = cmdProject(args)
	case "optimize":
		err = cmdOptimize(args)
	case "prices":
		err = cmdPrices(args)
	case "backtest":
		err = cmdBacktest(args)
	case "hindsight":
		err = cmdHindsight(args)
	case "serve":
		err = cmdServe(args)
	case "review":
		err = cmdReview(args)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "overcut: unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "overcut:", err)
		os.Exit(1)
	}
}

// commonFlags registers the flags that every command shares.
type common struct {
	data   string
	season int
	rules  string
}

func addCommon(fs *flag.FlagSet) *common {
	c := &common{}
	fs.StringVar(&c.data, "data", "", "dataset file path")
	fs.IntVar(&c.season, "season", 2026, "season year")
	fs.StringVar(&c.rules, "rules", "", "scoring-rules JSON override")
	return c
}

func (c *common) dataPath() string {
	if c.data != "" {
		return c.data
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".overcut", fmt.Sprintf("season%d.json", c.season))
}

func (c *common) loadRules() (rules.Config, error) {
	if c.rules == "" {
		return rules.Default(), nil
	}
	return rules.Load(c.rules)
}

func (c *common) loadData() (dataset.Data, error) {
	return dataset.Load(c.dataPath())
}

func cmdSync(args []string) error {
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	c := addCommon(fs)
	whenDue := fs.Bool("when-due", false, "sync only when a session ended recently or the data is stale")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var prev *dataset.Data
	if existing, err := dataset.Load(c.dataPath()); err == nil {
		prev = &existing
		if *whenDue && !reportDue(&existing, time.Now().UTC()) {
			return nil
		}
	}

	fmt.Printf("syncing season %d…\n", c.season)
	d, err := dataset.Sync(context.Background(), c.season, prev)
	if err != nil {
		return err
	}
	for i := range d.Rounds {
		if r := &d.Rounds[i]; r.Provisional(time.Now().UTC()) {
			fmt.Printf("round %d points are provisional (seen %s)\n", r.Round, r.PointsSeenAt.Format(time.RFC3339))
		}
	}
	if err := dataset.Save(d, c.dataPath()); err != nil {
		return err
	}
	fmt.Printf("saved %s: %d rounds (%d complete), %d assets\n",
		c.dataPath(), len(d.Rounds), len(d.CompletedRounds()), len(d.Assets))
	return nil
}

// reportDue prints whether a sync is due and why, and the next session
// when it is not. It returns true when a sync is due.
func reportDue(d *dataset.Data, now time.Time) bool {
	reason, due := d.Due(now)
	if due {
		fmt.Printf("due: %s\n", reason)
		return true
	}
	fmt.Printf("skip: %s\n", reason)
	if next, ok := d.NextSession(now); ok {
		fmt.Printf("next: round %d %s at %s\n", next.Round, next.Name, next.Start.Format(time.RFC3339))
	}
	return false
}

// The errors that the commands return.
var (
	errUnknownRound   = errors.New("the round is not on the calendar")
	errSeasonComplete = errors.New("the season is complete; pass -round to project a past round")
	errUnknownAsset   = errors.New("unknown asset")
	errUnknownChip    = errors.New("unknown chip")
	errNoTeam         = errors.New("no legal team fits the budget")
	errNoBacktest     = errors.New("not enough completed rounds to backtest")
)

// nextOrRound resolves the target round: the given round, or the next
// round without results.
func nextOrRound(d dataset.Data, round int) (dataset.Round, error) {
	if round > 0 {
		for i := range d.Rounds {
			if d.Rounds[i].Round == round {
				return d.Rounds[i], nil
			}
		}
		return dataset.Round{}, xerr.New(errUnknownRound, "round %d is not on the calendar", round)
	}
	r, ok := d.NextRound()
	if !ok {
		return dataset.Round{}, errSeasonComplete
	}
	return r, nil
}

func cmdProject(args []string) error {
	fs := flag.NewFlagSet("project", flag.ExitOnError)
	c := addCommon(fs)
	sims := fs.Int("sims", 20000, "simulation count")
	round := fs.Int("round", 0, "round to project (default: next)")
	seed := fs.Uint64("seed", 1, "random seed")
	cond := condFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}

	d, err := c.loadData()
	if err != nil {
		return err
	}
	cfg, err := c.loadRules()
	if err != nil {
		return err
	}
	target, err := nextOrRound(d, *round)
	if err != nil {
		return err
	}

	m := model.Fit(d, cfg, target.Round-1)
	sim := m.SimulateWith(target.Round, target.HasSprint, *sims, *seed, cond())

	sprint := ""
	if target.HasSprint {
		sprint = " (sprint weekend)"
	}
	fmt.Printf("Round %d — %s%s — %d sims\n\n", target.Round, target.Name, sprint, *sims)

	type row struct {
		p     model.Projection
		price float64
		own   float64
	}
	var rows []row
	for _, p := range sim.Assets {
		for i := range d.Assets {
			if d.Assets[i].ID == p.AssetID {
				if h, ok := d.Assets[i].Latest(); ok {
					rows = append(rows, row{p, h.Price, h.Ownership})
				}
			}
		}
	}
	slices.SortFunc(rows, func(a, b row) int { return cmp.Compare(b.p.Mean, a.p.Mean) })

	t := newTable("ASSET\tKIND\tPRICE\txPTS\tP10\tP50\tP90\tPTS/$M\tOWN%")
	for _, r := range rows {
		t.rowf("%s\t%s\t%.1f\t%.1f\t%.0f\t%.0f\t%.0f\t%.2f\t%.0f\n",
			r.p.Name, r.p.Kind, r.price, r.p.Mean, r.p.P10, r.p.P50, r.p.P90,
			r.p.Mean/r.price, r.own)
	}
	return t.flush()
}

// table writes aligned columns to stdout. It keeps the first write error
// and returns it from flush.
type table struct {
	w   *tabwriter.Writer
	err error
}

// newTable returns a table with a header line.
func newTable(header string) *table {
	t := &table{w: tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)}
	t.rowf("%s\n", header)
	return t
}

// rowf writes one formatted line.
func (t *table) rowf(format string, args ...any) {
	if t.err == nil {
		_, t.err = fmt.Fprintf(t.w, format, args...)
	}
}

// flush writes the aligned table and returns the first error.
func (t *table) flush() error {
	if err := t.w.Flush(); t.err == nil {
		t.err = err
	}
	return t.err
}

// condFlags registers the known-weekend flags shared by project and
// optimize, and returns a builder for the model conditions.
func condFlags(fs *flag.FlagSet) func() model.Conditions {
	quali := fs.String("quali", "", "actual qualifying order, TLAs from P1 (e.g. RUS,HAM,VER,...)")
	grid := fs.String("grid", "", "actual starting grid after penalties, TLAs from P1")
	back := fs.String("back", "", "drivers sent to the back of the grid, TLAs")
	practice := fs.String("fp3", "", "practice order as a pace prior, TLAs from P1")
	return func() model.Conditions {
		return model.Conditions{
			Quali:      orderToPositions(*quali),
			Grid:       orderToPositions(*grid),
			BackOfGrid: splitTLAs(*back),
			Practice:   orderToPositions(*practice),
		}
	}
}

func splitTLAs(s string) []string {
	var out []string
	for tok := range strings.SplitSeq(s, ",") {
		tok = strings.ToUpper(strings.TrimSpace(tok))
		if tok != "" {
			out = append(out, tok)
		}
	}
	return out
}

// orderToPositions converts "RUS,HAM,VER" to {RUS:1, HAM:2, VER:3}.
func orderToPositions(s string) map[string]int {
	tlas := splitTLAs(s)
	if len(tlas) == 0 {
		return nil
	}
	out := map[string]int{}
	for i, tla := range tlas {
		out[tla] = i + 1
	}
	return out
}

// resolveTeam maps user tokens (driver TLAs or constructor-name prefixes)
// to asset IDs.
func resolveTeam(d dataset.Data, team string) ([]string, error) {
	if team == "" {
		return nil, nil
	}
	var ids []string
	for tok := range strings.SplitSeq(team, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		id := ""
		for i := range d.Assets {
			a := &d.Assets[i]
			if a.Kind == dataset.KindDriver && strings.EqualFold(a.TLA, tok) {
				id = a.ID
				break
			}
			if a.Kind == dataset.KindConstructor &&
				strings.HasPrefix(strings.ToLower(a.Name), strings.ToLower(tok)) {
				id = a.ID
				break
			}
		}
		if id == "" {
			return nil, xerr.New(errUnknownAsset, "unknown asset %q (use a driver TLA like VER or a constructor name prefix like McLaren)", tok)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func cmdOptimize(args []string) error {
	fs := flag.NewFlagSet("optimize", flag.ExitOnError)
	c := addCommon(fs)
	sims := fs.Int("sims", 20000, "simulation count")
	round := fs.Int("round", 0, "round to optimize for (default: next)")
	seed := fs.Uint64("seed", 1, "random seed")
	team := fs.String("team", "", "current team (TLAs and constructor names)")
	free := fs.Int("free", 2, "free transfers")
	chip := fs.String("chip", "", "wildcard | limitless | 3x | nonegative")
	budget := fs.Float64("budget", 0, "budget in millions (default from rules)")
	risk := fs.String("risk", "mean", "mean | p10 | p90")
	top := fs.Int("top", 5, "teams to show")
	cond := condFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}

	d, err := c.loadData()
	if err != nil {
		return err
	}
	cfg, err := c.loadRules()
	if err != nil {
		return err
	}
	target, err := nextOrRound(d, *round)
	if err != nil {
		return err
	}
	current, err := resolveTeam(d, *team)
	if err != nil {
		return err
	}

	m := model.Fit(d, cfg, target.Round-1)
	sim := m.SimulateWith(target.Round, target.HasSprint, *sims, *seed, cond())

	assets := projectedAssets(&d, &sim, *risk)
	opt := optimize.Options{
		Budget:           cfg.Budget,
		DriverSlots:      cfg.TeamDrivers,
		ConstructorSlots: cfg.TeamConstructors,
		CurrentTeam:      current,
		FreeTransfers:    *free,
		TransferPenalty:  cfg.TransferPenalty,
		TopN:             *top,
	}
	if *budget > 0 {
		opt.Budget = *budget
	}
	if err := applyChip(&opt, assets, &sim, *chip); err != nil {
		return err
	}

	teams := optimize.Best(assets, opt)
	if len(teams) == 0 {
		return errNoTeam
	}
	fmt.Printf("Round %d — %s — best teams by %s projection\n\n", target.Round, target.Name, *risk)
	printTeams(teams, current)
	if opt.ExtraBoost {
		fmt.Println("\n* = x3 chip, + = regular 2x Boost")
	} else {
		fmt.Println("\n* = 2x Boost")
	}
	return nil
}

// projectedAssets returns every asset with a projection, valued at the
// projection quantile of the risk mode.
func projectedAssets(d *dataset.Data, sim *model.SimResult, risk string) []optimize.Asset {
	var assets []optimize.Asset
	for i := range d.Assets {
		a := &d.Assets[i]
		h, ok := a.Latest()
		if !ok {
			continue
		}
		p, ok := sim.ByID(a.ID)
		if !ok {
			continue
		}
		assets = append(assets, optimize.Asset{
			ID: a.ID, Name: a.Name, Kind: string(a.Kind),
			Price: h.Price, Points: riskPoints(&p, risk),
		})
	}
	return assets
}

// riskPoints returns the projection quantile that a risk mode optimizes.
func riskPoints(p *model.Projection, risk string) float64 {
	switch risk {
	case "p10":
		return p.P10
	case "p90":
		return p.P90
	default:
		return p.Mean
	}
}

// applyChip plays a chip: it sets the optimizer options, or for No
// Negative, values each asset at its mean with negative categories floored.
func applyChip(opt *optimize.Options, assets []optimize.Asset, sim *model.SimResult, chip string) error {
	switch chip {
	case "wildcard":
		opt.Wildcard = true
	case "limitless":
		opt.Limitless = true
	case "3x":
		opt.ExtraBoost = true
	case "nonegative":
		for i := range assets {
			if p, ok := sim.ByID(assets[i].ID); ok {
				assets[i].Points = p.MeanNN
			}
		}
	case "":
	default:
		return xerr.New(errUnknownChip, "unknown chip %q", chip)
	}
	return nil
}

// printTeams prints each team with its boosted drivers marked, and the
// transfers when a current team was given.
func printTeams(teams []optimize.Team, current []string) {
	for i := range teams {
		t := &teams[i]
		var parts []string
		for j := range t.Drivers {
			dr := &t.Drivers[j]
			mark := ""
			switch dr.ID {
			case t.CaptainID:
				mark = "*"
			case t.BoostID:
				mark = "+"
			}
			parts = append(parts, dr.Name+mark)
		}
		for j := range t.Constructors {
			parts = append(parts, "["+t.Constructors[j].Name+"]")
		}
		fmt.Printf("#%d  %.1f pts  $%.1fM", i+1, t.Score, t.Cost)
		if len(current) > 0 {
			fmt.Printf("  (%d transfers, penalty %.0f)", t.Transfers, t.Penalty)
		}
		fmt.Printf("\n    %s\n", strings.Join(parts, ", "))
	}
}

func cmdPrices(args []string) error {
	fs := flag.NewFlagSet("prices", flag.ExitOnError)
	c := addCommon(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}

	d, err := c.loadData()
	if err != nil {
		return err
	}
	m := price.Fit(price.Examples(d))
	preds := price.Predict(d, m)
	rep := price.Backtest(d)

	fmt.Printf("Predicted next price changes (model MAE $%.3fM vs $%.3fM naive, %.0f%% direction hit rate on %d moves)\n\n",
		rep.MAE, rep.NaiveMAE, rep.Direction*100, rep.Moves)
	t := newTable("ASSET\tKIND\tPRICE\tPREDICTED Δ")
	for _, p := range preds {
		t.rowf("%s\t%s\t%.1f\t%+.2f\n", p.Name, p.Kind, p.Price, p.Change)
	}
	return t.flush()
}

func cmdBacktest(args []string) error {
	fs := flag.NewFlagSet("backtest", flag.ExitOnError)
	c := addCommon(fs)
	sims := fs.Int("sims", 5000, "simulation count per round")
	seed := fs.Uint64("seed", 1, "random seed")
	gridInfluence := fs.Float64("grid-influence", model.DefaultGridInfluence, "weight of the grid slot in the race finish (calibration)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	d, err := c.loadData()
	if err != nil {
		return err
	}
	cfg, err := c.loadRules()
	if err != nil {
		return err
	}
	rep := backtest.Run(d, cfg, backtest.Options{Sims: *sims, Seed: *seed, GridInfluence: *gridInfluence})
	if len(rep.Rounds) == 0 {
		return errNoBacktest
	}

	fmt.Printf("Walk-forward backtest over %d rounds (fit on rounds before each)\n\n", len(rep.Rounds))
	t := newTable("ROUND\tRACE\tDRV MAE\tGRID MAE\tCON MAE\tRANK ρ\tGRID ρ\tMODEL TEAM\tGRID TEAM\tNAIVE TEAM\tHINDSIGHT")
	for _, rr := range rep.Rounds {
		t.rowf("%d\t%s\t%.1f\t%.1f\t%.1f\t%.2f\t%.2f\t%.0f\t%.0f\t%.0f\t%.0f\n",
			rr.Round, rr.Name, rr.DriverMAE, rr.GridDriverMAE, rr.ConsMAE, rr.SpearmanRho, rr.GridSpearmanRho,
			rr.ModelTeamPts, rr.GridTeamPts, rr.NaiveTeamPts, rr.HindsightTeamPts)
	}
	if err := t.flush(); err != nil {
		return err
	}

	fmt.Printf("\nDriver points MAE:   model %.1f | with grid known %.1f | last-round baseline %.1f | season-mean baseline %.1f\n",
		rep.DriverMAE, rep.GridDriverMAE, rep.BaselinePrev, rep.BaselineSeason)
	fmt.Printf("Mean driver rank ρ:  %.2f | with grid known %.2f\n", rep.MeanSpearman, rep.GridMeanSpearman)
	fmt.Printf("P10–P90 coverage:    %.0f%% | with grid known %.0f%% (a calibrated range covers 80%%)\n", rep.Coverage*100, rep.GridCoverage*100)
	fmt.Printf("Mean team points:    model %.0f | with grid known %.0f | naive %.0f | hindsight optimum %.0f\n",
		rep.ModelTeamPts, rep.GridTeamPts, rep.NaiveTeamPts, rep.HindsightTeamPts)
	fmt.Printf("Model captures %.0f%% of the naive→hindsight gap.\n",
		100*(rep.ModelTeamPts-rep.NaiveTeamPts)/(rep.HindsightTeamPts-rep.NaiveTeamPts))
	return nil
}

func cmdReview(args []string) error {
	fs := flag.NewFlagSet("review", flag.ExitOnError)
	c := addCommon(fs)
	round := fs.Int("round", 0, "round (default: latest completed)")
	team := fs.String("team", "", "team held for the round (TLAs and constructor names)")
	sims := fs.Int("sims", 20000, "simulation count")
	if err := fs.Parse(args); err != nil {
		return err
	}

	d, err := c.loadData()
	if err != nil {
		return err
	}
	cfg, err := c.loadRules()
	if err != nil {
		return err
	}
	ids, err := resolveTeam(d, *team)
	if err != nil {
		return err
	}
	view, err := engine.New(d, cfg).Review(engine.ReviewInput{Round: *round, Sims: *sims, Team: ids})
	if err != nil {
		return err
	}
	fmt.Printf("Round %d — %s — projection (grid known) vs official points\n\n", view.Round, view.Name)
	t := newTable("ASSET\tPROJ\tP10\tP90\tACTUAL\tDELTA\tZ\tHELD")
	for i := range view.Assets {
		a := &view.Assets[i]
		held := ""
		if a.Held {
			held = "•"
		}
		t.rowf("%s\t%.1f\t%.0f\t%.0f\t%.0f\t%+.1f\t%+.1f\t%s\n", a.Name, a.Projected, a.P10, a.P90, a.Actual, a.Delta, a.Z, held)
	}
	if err := t.flush(); err != nil {
		return err
	}
	fmt.Printf("\nDriver MAE %.1f · %.0f%% of drivers inside P10–P90 · hindsight optimum %.0f pts\n", view.DriverMAE, view.Coverage*100, view.HindsightPts)
	if len(ids) > 0 {
		fmt.Printf("Your team: projected %.1f, actual %.0f\n", view.TeamProjected, view.TeamActual)
	}
	return nil
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	c := addCommon(fs)
	addr := fs.String("addr", "127.0.0.1:8080", "listen address")
	if err := fs.Parse(args); err != nil {
		return err
	}

	d, err := c.loadData()
	if err != nil {
		return err
	}
	cfg, err := c.loadRules()
	if err != nil {
		return err
	}
	ui, err := web.FS()
	if err != nil {
		return err
	}
	srv := server.New(engine.New(d, cfg), c.dataPath(), ui)
	fmt.Printf("overcut serving on http://%s\n", *addr)
	// A projection or a backtest can run for many seconds, so only the
	// request header has a time limit.
	hs := &http.Server{Addr: *addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	return hs.ListenAndServe()
}

func cmdHindsight(args []string) error {
	fs := flag.NewFlagSet("hindsight", flag.ExitOnError)
	c := addCommon(fs)
	round := fs.Int("round", 0, "round (default: latest completed)")
	top := fs.Int("top", 5, "teams to show")
	if err := fs.Parse(args); err != nil {
		return err
	}

	d, err := c.loadData()
	if err != nil {
		return err
	}
	cfg, err := c.loadRules()
	if err != nil {
		return err
	}
	// The optimizer shows one team for a top count of zero or less.
	view, err := engine.New(d, cfg).Hindsight(*round, max(*top, 1))
	if err != nil {
		return err
	}
	fmt.Printf("Round %d — %s — hindsight-optimal teams (official points)\n\n", view.Round, view.Name)
	for i := range view.Teams {
		t := &view.Teams[i]
		var parts []string
		for j := range t.Drivers {
			dr := &t.Drivers[j]
			mark := ""
			if dr.ID == t.CaptainID {
				mark = "*"
			}
			parts = append(parts, fmt.Sprintf("%s%s %.0f", dr.Name, mark, dr.Points))
		}
		for j := range t.Constructors {
			parts = append(parts, fmt.Sprintf("[%s] %.0f", t.Constructors[j].Name, t.Constructors[j].Points))
		}
		fmt.Printf("#%d  %.0f pts  $%.1fM\n    %s\n", i+1, t.Score, t.Cost, strings.Join(parts, ", "))
	}
	fmt.Println("\n* = captain (DRS boost)")
	return nil
}
