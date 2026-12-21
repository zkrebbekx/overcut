// Package f1site reads the official starting grid from the public results
// pages of the Formula 1 website. The grid page appears a few hours after
// qualifying with every penalty applied, which is the earliest public,
// machine-readable record of where each car starts.
package f1site

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/zkrebbekx/overcut/internal/xerr"
)

// DefaultBaseURL is the root of the public site.
const DefaultBaseURL = "https://www.formula1.com"

// The errors that the client returns. Test for them with errors.Is.
var (
	// ErrStatus reports an unexpected HTTP status from the site.
	ErrStatus = errors.New("f1site: unexpected status")
	// ErrNoRows reports a page without a classification table.
	ErrNoRows = errors.New("f1site: no rows on the page")
)

// Client reads the results pages.
type Client struct {
	// BaseURL is the site root. A test can point it at a local server.
	BaseURL string
	HTTP    *http.Client
}

// New returns a Client for the public site with a 30-second timeout.
func New() *Client {
	return &Client{BaseURL: DefaultBaseURL, HTTP: &http.Client{Timeout: 30 * time.Second}}
}

// Race is one entry of the season results index.
type Race struct {
	ID   int
	Slug string
}

var (
	raceLink = regexp.MustCompile(`/en/results/(\d{4})/races/(\d+)/([a-z0-9-]+)/`)
	tableRe  = regexp.MustCompile(`(?s)<table.*?</table>`)
	rowRe    = regexp.MustCompile(`(?s)<tr.*?</tr>`)
	cellRe   = regexp.MustCompile(`(?s)<t[dh][^>]*>(.*?)</t[dh]>`)
	tagRe    = regexp.MustCompile(`<[^>]+>`)
	spaceRe  = regexp.MustCompile(`\s+`)
)

// Index returns the season's races in page order. The slug is the site's
// country or circuit slug, such as "italy" or "great-britain".
func (c *Client) Index(ctx context.Context, season int) ([]Race, error) {
	page, err := c.get(ctx, fmt.Sprintf("%s/en/results/%d/races", c.BaseURL, season))
	if err != nil {
		return nil, err
	}
	return ParseIndex(page, season), nil
}

// ParseIndex extracts the race ids and slugs from the index page.
func ParseIndex(page string, season int) []Race {
	seen := map[int]bool{}
	var out []Race
	for _, m := range raceLink.FindAllStringSubmatch(page, -1) {
		if m[1] != strconv.Itoa(season) {
			continue
		}
		id, _ := strconv.Atoi(m[2])
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, Race{ID: id, Slug: m[3]})
	}
	return out
}

// slugAlias returns a word that appears in the race name of the
// classification source for a site slug. It returns false for a slug
// without an alias; such a slug matches on its first word.
func slugAlias(slug string) (string, bool) {
	switch slug {
	case "australia":
		return "australian", true
	case "china":
		return "chinese", true
	case "japan":
		return "japanese", true
	case "canada":
		return "canadian", true
	case "barcelona-catalunya":
		return "barcelona", true
	case "austria":
		return "austrian", true
	case "great-britain":
		return "british", true
	case "belgium":
		return "belgian", true
	case "hungary":
		return "hungarian", true
	case "netherlands":
		return "dutch", true
	case "italy":
		return "italian", true
	case "spain":
		return "spanish", true
	case "brazil":
		return "brazil", true
	case "emilia-romagna":
		return "emilia", true
	case "saudi-arabia":
		return "saudi", true
	case "united-states":
		return "united states", true
	case "las-vegas":
		return "las vegas", true
	case "abu-dhabi":
		return "abu dhabi", true
	}
	return "", false
}

// MatchRace finds the index entry for a race name such as "Italian Grand
// Prix". It returns false when no slug matches.
func MatchRace(index []Race, raceName string) (Race, bool) {
	name := strings.ToLower(raceName)
	for _, r := range index {
		key, ok := slugAlias(r.Slug)
		if !ok {
			key = strings.SplitN(r.Slug, "-", 2)[0]
		}
		if strings.Contains(name, key) {
			return r, true
		}
	}
	return Race{}, false
}

// GridRow is one car on the starting grid.
type GridRow struct {
	Position int
	Number   int
	Code     string // three-letter driver code
	Team     string
}

// StartingGrid fetches the official starting grid for a race id.
func (c *Client) StartingGrid(ctx context.Context, season int, race Race) ([]GridRow, error) {
	return c.rows(ctx, season, race, "starting-grid", "grid")
}

// SprintQualifying fetches the official sprint qualifying classification
// for a race id. The rows have the same shape as the grid rows, and the
// order is the sprint grid before any penalty.
func (c *Client) SprintQualifying(ctx context.Context, season int, race Race) ([]GridRow, error) {
	return c.rows(ctx, season, race, "sprint-qualifying", "sprint qualifying")
}

// rows fetches one results page of a race and parses its grid rows. label
// names the page in the error for a page without rows.
func (c *Client) rows(ctx context.Context, season int, race Race, page, label string) ([]GridRow, error) {
	body, err := c.get(ctx, fmt.Sprintf("%s/en/results/%d/races/%d/%s/%s", c.BaseURL, season, race.ID, race.Slug, page))
	if err != nil {
		return nil, err
	}
	rows := ParseGrid(body)
	if len(rows) == 0 {
		return nil, xerr.New(ErrNoRows, "f1site: no %s rows on the page for race %d", label, race.ID)
	}
	return rows, nil
}

func (c *Client) get(ctx context.Context, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return "", fmt.Errorf("f1site: get %s: %w", url, err)
	}
	req.Header.Set("User-Agent", "overcut/1 (+https://github.com/zkrebbekx/overcut)")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("f1site: get %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }() // A close error after the read carries no information.
	if resp.StatusCode != http.StatusOK {
		return "", xerr.New(ErrStatus, "f1site: get %s: status %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("f1site: read %s: %w", url, err)
	}
	return string(b), nil
}

// ParseGrid extracts the grid rows from a starting-grid page or a
// classification page with the same leading columns. It returns
// nil when the page has no grid table yet.
func ParseGrid(page string) []GridRow {
	table := tableRe.FindString(page)
	if table == "" {
		return nil
	}
	var out []GridRow
	for _, tr := range rowRe.FindAllString(table, -1) {
		var cells []string
		for _, c := range cellRe.FindAllStringSubmatch(tr, -1) {
			text := html.UnescapeString(tagRe.ReplaceAllString(c[1], " "))
			cells = append(cells, strings.TrimSpace(spaceRe.ReplaceAllString(text, " ")))
		}
		if len(cells) < 4 {
			continue
		}
		pos, err := strconv.Atoi(cells[0])
		if err != nil {
			continue // header row
		}
		num, _ := strconv.Atoi(cells[1])
		words := strings.Fields(cells[2])
		if len(words) == 0 {
			continue
		}
		code := words[len(words)-1]
		if len(code) != 3 || strings.ToUpper(code) != code {
			continue
		}
		out = append(out, GridRow{Position: pos, Number: num, Code: code, Team: cells[3]})
	}
	return out
}
