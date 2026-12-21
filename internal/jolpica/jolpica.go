// Package jolpica reads race data from the Jolpica F1 API, the maintained
// successor of the Ergast API.
package jolpica

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/zkrebbekx/overcut/internal/xerr"
)

// DefaultBaseURL is the location of the public API.
const DefaultBaseURL = "https://api.jolpi.ca/ergast/f1"

// ErrStatus reports an unexpected HTTP status from the API. Test for it
// with errors.Is.
var ErrStatus = errors.New("jolpica: unexpected status")

// Race holds the schedule entry and the results of one round.
type Race struct {
	Season           string        `json:"season"`
	Round            string        `json:"round"`
	RaceName         string        `json:"raceName"`
	Date             string        `json:"date"`
	Time             string        `json:"time"`
	Circuit          Circuit       `json:"Circuit"`
	Results          []Result      `json:"Results"`
	QualifyingResult []QualiResult `json:"QualifyingResults"`
	SprintResults    []Result      `json:"SprintResults"`

	FirstPractice    *ScheduleEntry `json:"FirstPractice"`
	SecondPractice   *ScheduleEntry `json:"SecondPractice"`
	ThirdPractice    *ScheduleEntry `json:"ThirdPractice"`
	Qualifying       *ScheduleEntry `json:"Qualifying"`
	Sprint           *ScheduleEntry `json:"Sprint"`
	SprintQualifying *ScheduleEntry `json:"SprintQualifying"`
}

// Circuit identifies a circuit.
type Circuit struct {
	CircuitID string `json:"circuitId"`
}

// ScheduleEntry marks a session on the calendar. Time is in UTC and may
// be empty when the source has no time yet.
type ScheduleEntry struct {
	Date string `json:"date"`
	Time string `json:"time"`
}

// Result is one classified row of a race or sprint.
type Result struct {
	Position string `json:"position"`
	// PositionText is numeric for a classified car. The letters R, D, E,
	// and W mean retired, disqualified, excluded, and withdrawn.
	PositionText string      `json:"positionText"`
	Grid         string      `json:"grid"`
	Status       string      `json:"status"`
	Laps         string      `json:"laps"`
	Driver       Driver      `json:"Driver"`
	Team         Team        `json:"Constructor"`
	FastestLap   *FastestLap `json:"FastestLap"`
}

// FastestLap is the fastest-lap entry of a result row.
type FastestLap struct {
	Rank string `json:"rank"`
}

// QualiResult is one row of a qualifying classification.
type QualiResult struct {
	Position string `json:"position"`
	Driver   Driver `json:"Driver"`
	Team     Team   `json:"Constructor"`
	Q1       string `json:"Q1"`
	Q2       string `json:"Q2"`
	Q3       string `json:"Q3"`
}

// Driver identifies a driver.
type Driver struct {
	DriverID string `json:"driverId"`
	Code     string `json:"code"`
	Given    string `json:"givenName"`
	Family   string `json:"familyName"`
}

// Team identifies a constructor.
type Team struct {
	ConstructorID string `json:"constructorId"`
	Name          string `json:"name"`
}

type envelope struct {
	MRData mrData `json:"MRData"`
}

type mrData struct {
	Total     string    `json:"total"`
	RaceTable raceTable `json:"RaceTable"`
}

type raceTable struct {
	Races []Race `json:"Races"`
}

// Int parses a numeric API string. The API encodes every number as a
// string. Int returns zero for an empty or malformed value.
func Int(s string) int {
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return v
}

// Client fetches paginated Jolpica endpoints.
type Client struct {
	// BaseURL is the API location. A test can point it at a local server.
	BaseURL string
	HTTP    *http.Client
}

// New returns a Client for the public API with a 30-second timeout.
func New() *Client {
	return &Client{BaseURL: DefaultBaseURL, HTTP: &http.Client{Timeout: 30 * time.Second}}
}

// Schedule returns the calendar for one season.
func (c *Client) Schedule(ctx context.Context, season int) ([]Race, error) {
	return c.get(ctx, strconv.Itoa(season))
}

// Results returns every race result for one season.
func (c *Client) Results(ctx context.Context, season int) ([]Race, error) {
	return c.get(ctx, fmt.Sprintf("%d/results", season))
}

// Qualifying returns every qualifying result for one season.
func (c *Client) Qualifying(ctx context.Context, season int) ([]Race, error) {
	return c.get(ctx, fmt.Sprintf("%d/qualifying", season))
}

// Sprints returns every sprint result for one season.
func (c *Client) Sprints(ctx context.Context, season int) ([]Race, error) {
	return c.get(ctx, fmt.Sprintf("%d/sprint", season))
}

// get fetches every page of one endpoint and returns the merged race list.
// Jolpica paginates by result row, so one round can span two pages; get
// merges rows into one Race per round.
func (c *Client) get(ctx context.Context, path string) ([]Race, error) {
	const pageSize = 100
	merged := map[string]*Race{}
	var order []string
	for offset := 0; ; offset += pageSize {
		env, err := c.page(ctx, fmt.Sprintf("%s/%s.json?limit=%d&offset=%d", c.BaseURL, path, pageSize, offset))
		if err != nil {
			return nil, err
		}
		races := env.MRData.RaceTable.Races
		for i := range races {
			r := &races[i]
			key := r.Season + "-" + r.Round
			if m, ok := merged[key]; ok {
				m.Results = append(m.Results, r.Results...)
				m.QualifyingResult = append(m.QualifyingResult, r.QualifyingResult...)
				m.SprintResults = append(m.SprintResults, r.SprintResults...)
			} else {
				merged[key] = r
				order = append(order, key)
			}
		}
		if offset+pageSize >= Int(env.MRData.Total) {
			break
		}
	}
	races := make([]Race, 0, len(order))
	for _, key := range order {
		races = append(races, *merged[key])
	}
	return races, nil
}

// page fetches and parses one page.
func (c *Client) page(ctx context.Context, url string) (envelope, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return envelope{}, fmt.Errorf("jolpica: get %s: %w", url, err)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return envelope{}, fmt.Errorf("jolpica: get %s: %w", url, err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close() // The body is fully read; a close error carries no information.
	if err != nil {
		return envelope{}, fmt.Errorf("jolpica: read %s: %w", url, err)
	}
	if resp.StatusCode != http.StatusOK {
		return envelope{}, xerr.New(ErrStatus, "jolpica: get %s: status %d", url, resp.StatusCode)
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return envelope{}, fmt.Errorf("jolpica: parse %s: %w", url, err)
	}
	return env, nil
}
