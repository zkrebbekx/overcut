// Package dataset joins the Jolpica race data and the F1 Fantasy feed into
// one normalized season file on disk. Every other command reads this file,
// so results stay deterministic and work offline after one sync.
package dataset

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zkrebbekx/overcut/internal/f1site"
	"github.com/zkrebbekx/overcut/internal/feed"
	"github.com/zkrebbekx/overcut/internal/jolpica"
	"github.com/zkrebbekx/overcut/internal/xerr"
)

// Kind labels an asset.
type Kind string

// The two asset kinds.
const (
	KindDriver      Kind = "driver"
	KindConstructor Kind = "constructor"
)

// Data is the normalized season dataset.
type Data struct {
	Season   int       `json:"season"`
	SyncedAt time.Time `json:"synced_at"`
	Rounds   []Round   `json:"rounds"`
	Assets   []Asset   `json:"assets"`
}

// Round holds the schedule entry and the results of one round.
type Round struct {
	Round      int    `json:"round"`
	Name       string `json:"name"`
	CircuitID  string `json:"circuit_id"`
	Date       string `json:"date"`
	HasSprint  bool   `json:"has_sprint"`
	HasResults bool   `json:"has_results"`

	// Sessions maps a session name (FP1, FP2, FP3, SprintQualifying,
	// Sprint, Qualifying, Race) to its scheduled start in UTC.
	Sessions map[string]time.Time `json:"sessions,omitempty"`

	// PointsSeenAt is the sync time at which the round's current official
	// points were first observed. The game publishes provisional points
	// on race day and finalises them within a day, so a round counts as
	// provisional until its points have stood unchanged for StableWindow.
	PointsSeenAt time.Time `json:"points_seen_at"`

	// Quali maps a driver TLA to the final qualifying position.
	Quali map[string]int `json:"quali,omitempty"`
	// Grid maps a driver TLA to the official starting position with
	// penalties applied. It is set from the official grid page once that
	// is published, before the race.
	Grid map[string]int `json:"grid,omitempty"`
	// SprintQuali maps a driver TLA to the sprint qualifying position. It
	// is set from the official classification page once sprint qualifying
	// has run, and gives the sprint grid before the sprint has run.
	SprintQuali map[string]int `json:"sprint_quali,omitempty"`
	// Race maps a driver TLA to the race row.
	Race map[string]RaceRow `json:"race,omitempty"`
	// Sprint maps a driver TLA to the sprint row.
	Sprint map[string]RaceRow `json:"sprint,omitempty"`
}

// RaceRow is one driver's race or sprint outcome.
type RaceRow struct {
	Grid       int  `json:"grid"`
	Pos        int  `json:"pos"`
	DNF        bool `json:"dnf"`
	FastestLap bool `json:"fastest_lap,omitempty"`
}

// Asset is one fantasy asset with its full gameday history.
type Asset struct {
	ID       string       `json:"id"`
	Kind     Kind         `json:"kind"`
	Name     string       `json:"name"`
	TLA      string       `json:"tla,omitempty"`
	TeamID   string       `json:"team_id"`
	TeamName string       `json:"team_name"`
	History  []AssetRound `json:"history"`
}

// AssetRound is one asset's feed snapshot for one gameday.
type AssetRound struct {
	Gameday   int     `json:"gameday"`
	Active    bool    `json:"active"`
	Price     float64 `json:"price"`
	OldPrice  float64 `json:"old_price"`
	Ownership float64 `json:"ownership"`
	Points    float64 `json:"points"`

	QualiPts  float64 `json:"quali_pts"`
	SprintPts float64 `json:"sprint_pts"`
	RacePts   float64 `json:"race_pts"`

	Stats feed.AdditionalStats `json:"stats"`
}

// Latest returns the most recent gameday snapshot, or false when the asset
// has no history.
func (a Asset) Latest() (AssetRound, bool) {
	if len(a.History) == 0 {
		return AssetRound{}, false
	}
	return a.History[len(a.History)-1], true
}

// RoundHistory returns the snapshot for one gameday, or false.
func (a Asset) RoundHistory(gameday int) (AssetRound, bool) {
	for i := range a.History {
		if a.History[i].Gameday == gameday {
			return a.History[i], true
		}
	}
	return AssetRound{}, false
}

// SprintGridOrder returns the sprint grid as TLAs from P1. After the
// sprint the order comes from the sprint classification; before it, from
// the official sprint qualifying order. It returns nil when neither is
// known.
func (r Round) SprintGridOrder() []string {
	if _, grid, _ := r.SprintOrder(); grid != nil {
		return grid
	}
	if len(r.SprintQuali) == 0 {
		return nil
	}
	out := make([]string, 0, len(r.SprintQuali))
	for tla := range r.SprintQuali {
		out = append(out, tla)
	}
	slices.SortFunc(out, func(a, b string) int {
		return cmp.Or(cmp.Compare(r.SprintQuali[a], r.SprintQuali[b]), strings.Compare(a, b))
	})
	return out
}

// GridOrder returns the official starting grid as TLAs from P1. Before the
// race the order comes from the published grid; after the race it comes
// from the race classification, which records each car's grid slot. A
// pit-lane start (slot 0) goes to the back. It returns nil when neither
// is known.
func (r Round) GridOrder() []string {
	grid := r.Grid
	if len(grid) == 0 && len(r.Race) > 0 {
		grid = map[string]int{}
		back := len(r.Race) + 1
		for tla, row := range r.Race {
			if row.Grid > 0 {
				grid[tla] = row.Grid
			} else {
				grid[tla] = back
				back++
			}
		}
	}
	if len(grid) == 0 {
		return nil
	}
	out := make([]string, 0, len(grid))
	for tla := range grid {
		out = append(out, tla)
	}
	slices.SortFunc(out, func(a, b string) int {
		return cmp.Or(cmp.Compare(grid[a], grid[b]), strings.Compare(a, b))
	})
	return out
}

// SprintOrder returns the sprint classification as TLAs from P1 with the
// retired cars last, the sprint grid the same way, and the retired set.
// It returns nil orders when the sprint has not run.
func (r Round) SprintOrder() (finish, grid []string, dnf map[string]bool) {
	if len(r.Sprint) == 0 {
		return nil, nil, nil
	}
	dnf = map[string]bool{}
	for tla, row := range r.Sprint {
		finish = append(finish, tla)
		grid = append(grid, tla)
		if row.DNF {
			dnf[tla] = true
		}
	}
	slices.SortFunc(finish, func(x, y string) int {
		a, b := r.Sprint[x], r.Sprint[y]
		return cmp.Or(compareBool(a.DNF, b.DNF), cmp.Compare(a.Pos, b.Pos), strings.Compare(x, y))
	})
	back := len(r.Sprint) + 1
	slot := func(tla string) int {
		if g := r.Sprint[tla].Grid; g > 0 {
			return g
		}
		return back
	}
	slices.SortFunc(grid, func(a, b string) int {
		return cmp.Or(cmp.Compare(slot(a), slot(b)), strings.Compare(a, b))
	})
	return finish, grid, dnf
}

// compareBool orders false before true.
func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// sessionTime parses a calendar date and UTC time. A missing time is not
// a session start.
func sessionTime(date, clock string) (time.Time, bool) {
	if date == "" || clock == "" {
		return time.Time{}, false
	}
	t, err := time.Parse("2006-01-02 15:04:05Z", date+" "+clock)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// sessionLength returns the planned duration of a session, with slack for
// a delay. Data providers publish a classification after the session ends.
func sessionLength(name string) time.Duration {
	switch name {
	case "FP1", "FP2", "FP3", "SprintQualifying", "Sprint", "Qualifying":
		return time.Hour
	case "Race":
		return 3 * time.Hour
	}
	return 0
}

// DueWindow is how long after a session ends a sync stays due. The
// sources publish results and prices at different lags inside it.
const DueWindow = 6 * time.Hour

// MaxAge is the oldest a dataset may be before a sync is due regardless of
// the calendar; ownership and prices move between weekends.
const MaxAge = 24 * time.Hour

// Due reports whether a sync should run now, and why. A sync is due when
// a session ended within DueWindow, when a round has qualified but its
// official grid is not in the data yet and the race has not started, or
// when the dataset is older than MaxAge.
func (d Data) Due(now time.Time) (string, bool) {
	for i := range d.Rounds {
		if reason, ok := roundDue(&d.Rounds[i], now); ok {
			return reason, true
		}
	}
	// After a race, keep checking for the finalised points.
	for i := range d.Rounds {
		r := &d.Rounds[i]
		if settleDue(r, now, d.SyncedAt) {
			return fmt.Sprintf("round %d points are provisional and the last check was %s ago", r.Round, now.Sub(d.SyncedAt).Round(time.Minute)), true
		}
	}
	if now.Sub(d.SyncedAt) > MaxAge {
		return fmt.Sprintf("dataset is %s old", now.Sub(d.SyncedAt).Round(time.Hour)), true
	}
	return "no session ended recently and the dataset is fresh", false
}

// roundDue reports whether one round makes a sync due, and why.
func roundDue(r *Round, now time.Time) (string, bool) {
	if name, end, ok := lastEnded(r, now); ok {
		return fmt.Sprintf("round %d %s ended %s ago", r.Round, name, now.Sub(end).Round(time.Minute)), true
	}
	switch {
	case gridAwaited(r, now):
		return fmt.Sprintf("round %d has qualified and the official grid is not in yet", r.Round), true
	case sprintQualiAwaited(r, now):
		return fmt.Sprintf("round %d has run sprint qualifying and its order is not in yet", r.Round), true
	case sprintAwaited(r, now):
		return fmt.Sprintf("round %d sprint has run and its result is not in yet", r.Round), true
	}
	return "", false
}

// lastEnded returns the session of a round that ended most recently
// within DueWindow before now. It returns false when no session did.
func lastEnded(r *Round, now time.Time) (name string, end time.Time, ok bool) {
	for n, start := range r.Sessions {
		e := start.Add(sessionLength(n))
		if now.Before(e) || !now.Before(e.Add(DueWindow)) {
			continue
		}
		if !ok || e.After(end) || (e.Equal(end) && n < name) {
			name, end, ok = n, e, true
		}
	}
	return name, end, ok
}

// gridAwaited reports that a round has qualified, the race has not
// started, and the official grid is not in the data.
func gridAwaited(r *Round, now time.Time) bool {
	if len(r.Quali) == 0 || len(r.Grid) > 0 || r.HasResults {
		return false
	}
	race, ok := r.Sessions["Race"]
	return !ok || now.Before(race)
}

// sprintQualiAwaited reports that sprint qualifying has ended and its
// order is not in the data.
func sprintQualiAwaited(r *Round, now time.Time) bool {
	if !sprintQualiDue(r, now) || len(r.SprintQuali) > 0 {
		return false
	}
	sq, ok := r.Sessions["SprintQualifying"]
	return ok && now.After(sq.Add(sessionLength("SprintQualifying")))
}

// sprintAwaited reports that the sprint has ended, the race has not
// started, and the sprint result is not in the data.
func sprintAwaited(r *Round, now time.Time) bool {
	if !r.HasSprint || len(r.Sprint) > 0 || r.HasResults {
		return false
	}
	sprint, ok := r.Sessions["Sprint"]
	if !ok || !now.After(sprint.Add(sessionLength("Sprint"))) {
		return false
	}
	race, ok := r.Sessions["Race"]
	return !ok || now.Before(race)
}

// settleDue reports that a round's race ended within SettleWindow, its
// points are provisional, and the last sync is at least SettleInterval
// old.
func settleDue(r *Round, now, syncedAt time.Time) bool {
	race, ok := r.Sessions["Race"]
	if !ok || !r.HasResults {
		return false
	}
	end := race.Add(sessionLength("Race"))
	return now.After(end) && now.Before(end.Add(SettleWindow)) && r.Provisional(now) && now.Sub(syncedAt) >= SettleInterval
}

// Session is one scheduled session of a round.
type Session struct {
	Round int
	Name  string
	Start time.Time
}

// NextSession returns the next scheduled session after now, or false when
// no session is left.
func (d Data) NextSession(now time.Time) (Session, bool) {
	var next Session
	ok := false
	for i := range d.Rounds {
		r := &d.Rounds[i]
		for n, start := range r.Sessions {
			if start.After(now) && (!ok || start.Before(next.Start)) {
				next, ok = Session{Round: r.Round, Name: n, Start: start}, true
			}
		}
	}
	return next, ok
}

// QualiOrder returns the qualifying classification as TLAs from P1, or
// nil when the round has no qualifying result yet.
func (r Round) QualiOrder() []string {
	if len(r.Quali) == 0 {
		return nil
	}
	out := make([]string, 0, len(r.Quali))
	for tla := range r.Quali {
		out = append(out, tla)
	}
	slices.SortFunc(out, func(a, b string) int { return cmp.Compare(r.Quali[a], r.Quali[b]) })
	return out
}

// classified reports whether a result row is a classified finish. A
// classified car carries a numeric positionText; a retired, disqualified,
// or withdrawn car carries a letter.
func classified(positionText string) bool {
	return positionText != "" && positionText[0] >= '0' && positionText[0] <= '9'
}

// StableWindow is how long a finished round's points must stand unchanged
// before they count as final.
const StableWindow = 24 * time.Hour

// SettleWindow is how long after a race the sync keeps checking for the
// finalised points at SettleInterval instead of the daily refresh.
const (
	SettleWindow   = 36 * time.Hour
	SettleInterval = 2 * time.Hour
)

// Provisional reports whether a finished round's official points may
// still change: the race ended recently and the current values have not
// stood for StableWindow. A round first synced long after its race is
// final at once.
func (r Round) Provisional(now time.Time) bool {
	if !r.HasResults || r.PointsSeenAt.IsZero() {
		return false
	}
	if race, ok := r.Sessions["Race"]; ok && r.PointsSeenAt.Sub(race) > 3*24*time.Hour {
		return false
	}
	return now.Sub(r.PointsSeenAt) < StableWindow
}

// pointsKey summarises every asset's official points for one gameday so
// two syncs can be compared.
func pointsKey(d Data, gameday int) string {
	var parts []string
	for i := range d.Assets {
		a := &d.Assets[i]
		if h, ok := a.RoundHistory(gameday); ok {
			parts = append(parts, fmt.Sprintf("%s=%g/%g/%g/%g", a.ID, h.Points, h.QualiPts, h.SprintPts, h.RacePts))
		}
	}
	slices.Sort(parts)
	return fmt.Sprint(parts)
}

// carryPointsSeen sets each round's PointsSeenAt: the previous value when
// the round's points are unchanged since the previous sync, otherwise now.
func carryPointsSeen(d, prev *Data, now time.Time) {
	for i := range d.Rounds {
		r := &d.Rounds[i]
		if !r.HasResults {
			continue
		}
		r.PointsSeenAt = now
		if prev == nil {
			continue
		}
		for j := range prev.Rounds {
			if pr := &prev.Rounds[j]; pr.Round == r.Round && pr.HasResults && !pr.PointsSeenAt.IsZero() && pointsKey(*prev, r.Round) == pointsKey(*d, r.Round) {
				r.PointsSeenAt = pr.PointsSeenAt
			}
		}
	}
}

// carrySprintQuali keeps a sprint qualifying order from the previous sync
// when this sync could not fetch it, so that a transient page failure
// does not hide a known sprint grid.
func carrySprintQuali(d, prev *Data) {
	if prev == nil {
		return
	}
	old := map[int]map[string]int{}
	for i := range prev.Rounds {
		if r := &prev.Rounds[i]; len(r.SprintQuali) > 0 {
			old[r.Round] = r.SprintQuali
		}
	}
	for i := range d.Rounds {
		r := &d.Rounds[i]
		if len(r.SprintQuali) == 0 && len(r.Sprint) == 0 && !r.HasResults && old[r.Round] != nil {
			r.SprintQuali = old[r.Round]
		}
	}
}

// Sources holds the clients that a sync reads from. A test can point each
// client at a local server.
type Sources struct {
	Jolpica *jolpica.Client
	Feed    *feed.Client
	Site    *f1site.Client
	// Now returns the current time.
	Now func() time.Time
}

// DefaultSources returns the public sources and the system clock.
func DefaultSources() *Sources {
	return &Sources{Jolpica: jolpica.New(), Feed: feed.New(), Site: f1site.New(), Now: time.Now}
}

// ErrNoAssets reports that the fantasy feed returned no assets.
var ErrNoAssets = errors.New("dataset: the fantasy feed returned no assets")

// Sync downloads the season from the public sources and joins it. prev is
// the previous dataset, used to tell provisional points from final ones;
// nil when there is none.
func Sync(ctx context.Context, season int, prev *Data) (Data, error) {
	return DefaultSources().Sync(ctx, season, prev)
}

// Sync downloads the season from the sources and joins it. prev is the
// previous dataset, used to tell provisional points from final ones; nil
// when there is none.
func (s *Sources) Sync(ctx context.Context, season int, prev *Data) (Data, error) {
	d, err := s.fetch(ctx, season)
	if err != nil {
		return d, err
	}
	carryPointsSeen(&d, prev, d.SyncedAt)
	carrySprintQuali(&d, prev)
	return d, nil
}

// fetch downloads the season and joins it, without the state of a
// previous sync.
func (s *Sources) fetch(ctx context.Context, season int) (Data, error) {
	rounds, err := s.rounds(ctx, season)
	if err != nil {
		return Data{}, err
	}
	d := Data{Season: season, SyncedAt: s.Now().UTC()}
	// The official starting grid, for rounds between qualifying and the
	// race. A failure here is not fatal: the grid is an enrichment.
	s.fetchGrids(ctx, season, rounds, s.Now())

	for i := 1; i <= len(rounds); i++ {
		if rd, ok := rounds[i]; ok {
			d.Rounds = append(d.Rounds, *rd)
		}
	}
	d.Assets, err = s.assets(ctx, len(rounds)+1)
	if err != nil {
		return Data{}, err
	}
	if len(d.Assets) == 0 {
		return Data{}, ErrNoAssets
	}
	return d, nil
}

// rounds reads the calendar and every classification of the season, by
// round number.
func (s *Sources) rounds(ctx context.Context, season int) (map[int]*Round, error) {
	jc := s.Jolpica
	schedule, err := jc.Schedule(ctx, season)
	if err != nil {
		return nil, err
	}
	results, err := jc.Results(ctx, season)
	if err != nil {
		return nil, err
	}
	quali, err := jc.Qualifying(ctx, season)
	if err != nil {
		return nil, err
	}
	sprints, err := jc.Sprints(ctx, season)
	if err != nil {
		return nil, err
	}
	rounds := map[int]*Round{}
	for i := range schedule {
		rd := newRound(&schedule[i])
		rounds[rd.Round] = rd
	}
	applyQuali(rounds, quali)
	applySprints(rounds, sprints)
	applyResults(rounds, results)
	return rounds, nil
}

// newRound returns a round with its calendar entry and session times.
func newRound(r *jolpica.Race) *Round {
	rd := &Round{
		Round:     jolpica.Int(r.Round),
		Name:      r.RaceName,
		CircuitID: r.Circuit.CircuitID,
		Date:      r.Date,
		HasSprint: r.Sprint != nil,
		Sessions:  map[string]time.Time{},
	}
	add := func(name string, e *jolpica.ScheduleEntry) {
		if e == nil {
			return
		}
		if t, ok := sessionTime(e.Date, e.Time); ok {
			rd.Sessions[name] = t
		}
	}
	add("FP1", r.FirstPractice)
	add("FP2", r.SecondPractice)
	add("FP3", r.ThirdPractice)
	add("SprintQualifying", r.SprintQualifying)
	add("Sprint", r.Sprint)
	add("Qualifying", r.Qualifying)
	add("Race", &jolpica.ScheduleEntry{Date: r.Date, Time: r.Time})
	return rd
}

// applyQuali sets the qualifying order of each round.
func applyQuali(rounds map[int]*Round, quali []jolpica.Race) {
	for i := range quali {
		rd := rounds[jolpica.Int(quali[i].Round)]
		if rd == nil {
			continue
		}
		rd.Quali = map[string]int{}
		for j := range quali[i].QualifyingResult {
			q := &quali[i].QualifyingResult[j]
			rd.Quali[q.Driver.Code] = jolpica.Int(q.Position)
		}
	}
}

// applySprints sets the sprint classification of each round.
func applySprints(rounds map[int]*Round, sprints []jolpica.Race) {
	for i := range sprints {
		rd := rounds[jolpica.Int(sprints[i].Round)]
		if rd == nil {
			continue
		}
		rd.Sprint = map[string]RaceRow{}
		for j := range sprints[i].SprintResults {
			res := &sprints[i].SprintResults[j]
			rd.Sprint[res.Driver.Code] = raceRow(res)
		}
	}
}

// applyResults sets the race classification of each round, and marks the
// round as complete.
func applyResults(rounds map[int]*Round, results []jolpica.Race) {
	for i := range results {
		rd := rounds[jolpica.Int(results[i].Round)]
		if rd == nil {
			continue
		}
		rd.HasResults = true
		rd.Race = map[string]RaceRow{}
		for j := range results[i].Results {
			res := &results[i].Results[j]
			row := raceRow(res)
			if res.FastestLap != nil && res.FastestLap.Rank == "1" {
				row.FastestLap = true
			}
			rd.Race[res.Driver.Code] = row
		}
	}
}

// raceRow returns the grid slot, the position, and the retirement of a
// result row.
func raceRow(res *jolpica.Result) RaceRow {
	return RaceRow{
		Grid: jolpica.Int(res.Grid),
		Pos:  jolpica.Int(res.Position),
		DNF:  !classified(res.PositionText),
	}
}

// assets reads the feed, one document per gameday, until the feed reports
// an unpublished gameday or maxGameday is read. It returns the assets in
// the order of first appearance.
func (s *Sources) assets(ctx context.Context, maxGameday int) ([]Asset, error) {
	assets := map[string]*Asset{}
	var order []string
	for g := 1; g <= maxGameday; g++ {
		gd, err := s.Feed.Fetch(ctx, g)
		if errors.Is(err, feed.ErrNotPublished) {
			break
		}
		if err != nil {
			return nil, err
		}
		for i := range gd.Players {
			p := &gd.Players[i]
			a, ok := assets[p.PlayerID]
			if !ok {
				a = newAsset(p)
				assets[p.PlayerID] = a
				order = append(order, p.PlayerID)
			}
			a.History = append(a.History, assetRound(p, g))
		}
	}
	out := make([]Asset, 0, len(order))
	for _, id := range order {
		out = append(out, *assets[id])
	}
	return out, nil
}

// newAsset returns an asset without history from a feed row.
func newAsset(p *feed.Player) *Asset {
	kind := KindDriver
	if p.Skill != 1 {
		kind = KindConstructor
	}
	a := &Asset{
		ID:       p.PlayerID,
		Kind:     kind,
		Name:     p.FullName,
		TLA:      p.DriverTLA,
		TeamID:   p.TeamID,
		TeamName: p.TeamName,
	}
	// The feed leaves the team name blank on constructor rows.
	if a.TeamName == "" {
		a.TeamName = p.FullName
	}
	return a
}

// assetRound returns the snapshot of a feed row for gameday g.
func assetRound(p *feed.Player, g int) AssetRound {
	ar := AssetRound{
		Gameday:   g,
		Active:    p.IsActive == "1",
		Price:     p.Value,
		OldPrice:  p.OldValue,
		Ownership: p.Ownership(),
		Points:    p.GamedayPoints(),
		Stats:     p.Stats,
	}
	// The feed labels the sprint-race session "Sprint Qualifying". Sprint
	// qualifying itself scores nothing, so both labels sum into the sprint
	// leg.
	for _, s := range p.Sessions {
		switch s.SessionType {
		case "Qualifying":
			ar.QualiPts = s.Points
		case "Sprint Qualifying", "Sprint":
			ar.SprintPts += s.Points
		case "Race":
			ar.RacePts = s.Points
		}
	}
	return ar
}

// Save writes the dataset to path.
func Save(d Data, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("dataset: mkdir: %w", err)
	}
	b, err := json.MarshalIndent(d, "", " ")
	if err != nil {
		return fmt.Errorf("dataset: encode: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("dataset: write: %w", err)
	}
	return os.Rename(tmp, path)
}

// Load reads the dataset from path.
func Load(path string) (Data, error) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: the caller chooses the dataset file to load.
	if err != nil {
		return Data{}, fmt.Errorf("dataset: read %s (run `overcut sync` first): %w", path, err)
	}
	var d Data
	if err := json.Unmarshal(b, &d); err != nil {
		return Data{}, fmt.Errorf("dataset: parse %s: %w", path, err)
	}
	return d, nil
}

// Drivers returns the driver assets.
func (d Data) Drivers() []Asset {
	var out []Asset
	for i := range d.Assets {
		if d.Assets[i].Kind == KindDriver {
			out = append(out, d.Assets[i])
		}
	}
	return out
}

// Constructors returns the constructor assets.
func (d Data) Constructors() []Asset {
	var out []Asset
	for i := range d.Assets {
		if d.Assets[i].Kind == KindConstructor {
			out = append(out, d.Assets[i])
		}
	}
	return out
}

// CompletedRounds returns the rounds that have race results, in order.
func (d Data) CompletedRounds() []Round {
	var out []Round
	for i := range d.Rounds {
		if d.Rounds[i].HasResults {
			out = append(out, d.Rounds[i])
		}
	}
	return out
}

// LatestGameday returns the highest gameday number in any asset history.
func (d Data) LatestGameday() int {
	latest := 0
	for i := range d.Assets {
		if h, ok := d.Assets[i].Latest(); ok && h.Gameday > latest {
			latest = h.Gameday
		}
	}
	return latest
}

// Selectable reports whether the asset can join a team now: the asset is
// active in the latest gameday snapshot. A driver that lost the seat in a
// mid-season swap stays in the history but is not selectable.
func (d Data) Selectable(a Asset) bool {
	h, ok := a.Latest()
	return ok && h.Gameday == d.LatestGameday() && h.Active
}

// NextRound returns the first round without race results, or false when the
// season is complete.
func (d Data) NextRound() (Round, bool) {
	for i := range d.Rounds {
		if !d.Rounds[i].HasResults {
			return d.Rounds[i], true
		}
	}
	return Round{}, false
}

// fetchGrids fills Round.Grid from the official grid page for every round
// that has qualified but not raced, and Round.SprintQuali from the sprint
// qualifying page for every sprint round whose sprint qualifying has
// started and whose sprint has no result yet. Errors are reported on
// stderr and otherwise ignored.
func (s *Sources) fetchGrids(ctx context.Context, season int, rounds map[int]*Round, now time.Time) {
	grids, sprints := gridsDue(rounds, now)
	if len(grids) == 0 && len(sprints) == 0 {
		return
	}
	index, err := s.Site.Index(ctx, season)
	if err != nil {
		warn(err)
		return
	}
	for _, rd := range grids {
		// Accept the grid only when it covers the qualified field.
		if grid := officialOrder(ctx, season, index, rd, s.Site.StartingGrid); len(grid) >= len(rd.Quali) {
			rd.Grid = grid
		}
	}
	for _, rd := range sprints {
		if sq := officialOrder(ctx, season, index, rd, s.Site.SprintQualifying); len(sq) > 0 {
			rd.SprintQuali = sq
		}
	}
}

// gridsDue returns the rounds that need the official grid and the rounds
// that need the sprint qualifying order.
func gridsDue(rounds map[int]*Round, now time.Time) (grids, sprints []*Round) {
	for _, rd := range rounds {
		if rd.HasResults {
			continue
		}
		if len(rd.Quali) > 0 {
			grids = append(grids, rd)
		}
		if sprintQualiDue(rd, now) {
			sprints = append(sprints, rd)
		}
	}
	return grids, sprints
}

// orderFetcher fetches the rows of one official results page of a race.
type orderFetcher func(context.Context, int, f1site.Race) ([]f1site.GridRow, error)

// officialOrder fetches one official results page of a round and returns
// the position of each driver code. It returns nil, and warns on stderr,
// when the round is not in the index or the page fails.
func officialOrder(ctx context.Context, season int, index []f1site.Race, rd *Round, get orderFetcher) map[string]int {
	race, ok := f1site.MatchRace(index, rd.Name)
	if !ok {
		warn(xerr.New(ErrNoEntry, "no official results entry for %q", rd.Name))
		return nil
	}
	rows, err := get(ctx, season, race)
	if err != nil {
		warn(err)
		return nil
	}
	out := map[string]int{}
	for _, row := range rows {
		out[row.Code] = row.Position
	}
	return out
}

// ErrNoEntry reports that the official results index has no entry for a
// round.
var ErrNoEntry = errors.New("no official results entry")

// warn reports a failure that the sync can continue past.
func warn(err error) {
	_, _ = fmt.Fprintln(os.Stderr, "warning:", err)
}

// sprintQualiDue reports whether a round's sprint qualifying order is
// worth fetching: the round has a sprint, sprint qualifying has started,
// and the sprint has no result yet.
func sprintQualiDue(r *Round, now time.Time) bool {
	if !r.HasSprint || len(r.Sprint) > 0 || r.HasResults {
		return false
	}
	start, ok := r.Sessions["SprintQualifying"]
	return ok && now.After(start)
}
