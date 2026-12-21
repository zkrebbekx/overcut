# overcut

An F1 Fantasy analysis toolkit. One binary, a local web app, and a CLI.
No account. No subscription.

overcut answers one question on a race weekend: **given my team, what
should I do this round, and how confident should I be?**

![Decide view](docs/screenshot-decide.png)

## What it does

- **Decide.** Enter your team, transfers, cash, and chip. The optimizer
  enumerates every legal team — about 1.4 million driver and constructor
  combinations — and returns the provable optimum for the projections,
  with the transfer penalty priced in. It shows the move as out → in with
  the points delta, the Boost, and the floor and ceiling of the result.
- **Project.** A Monte Carlo model simulates the weekend many thousand
  times and gives every asset a full points distribution: mean, P10, P50,
  and P90. Optimize for the expected value, the safe floor, or the ceiling.
  A team's own range comes from the joint simulation, so it reflects the
  way one race moves every asset together.
- **Chips.** Every chip is valued against the recommended team each round:
  No Negative (each negative category floored at zero), x3 Boost, Autopilot
  (the Boost landing on the actual top scorer), Wildcard, Limitless, and
  Final Fix (the best race-only swap once qualifying is known). The
  optimizer can plan a team for Wildcard, Limitless, x3, or No Negative.
- **Know the weekend.** The model uses everything that is official: the
  qualifying classification, the starting grid with every penalty applied
  (read from the official results pages a few hours after qualifying), and
  the sprint result on a sprint weekend. Anything not yet known can be
  entered by hand — the FP3 order as a pace prior, or drivers sent to the
  back — and the rest is sampled. The status is visible on every screen.
- **Review.** For any finished round: what the model expected on Sunday
  morning against what happened, ranked by surprise, with your own team's
  projected and actual score and the hindsight optimum.
- **Prices.** A predictor for the next price change, fitted on the season's
  real price moves, with its own measured error and direction hit rate.
- **Trust.** A walk-forward backtest replays the season: fit on earlier
  rounds only, project each round, score against the official points.
  Two naive strategies are scored the same way so the edge is a number.
- **Hindsight.** The best possible team for any finished round.
- **Rules.** The full 2026 scoring rules, rendered from the engine's own
  tables. The tables can be overridden from a JSON file.

## Accuracy, measured

Backtest on the 2026 season, rounds 4–12:

| Metric | Model | Last-round baseline | Season-mean baseline |
| --- | --- | --- | --- |
| Driver points MAE | **11.4** | 15.5 | 12.1 |
| Driver rank correlation (Spearman) | **0.59** | — | — |
| Pre-race optimal team, real points per round | **189** | 139 | 288 (hindsight limit) |
| Drivers inside the projected P10–P90 range | **77%** (a calibrated range covers 80%) | — | — |

With the qualifying result, the grid, and the sprint known — the
Sunday-morning forecast — the driver error is 11.2 and the rank
correlation 0.60. Knowing the grid moves individual drivers by the right
amount, but race-day variance dominates a driver's score, so the pooled
error barely changes; the Trust view shows both so nobody has to take
that on faith.

Price predictor: $0.28M mean absolute error and 80% direction hit rate,
walk-forward on 318 real price moves.

The scoring engine reproduces the official qualifying points exactly on
262 of 262 driver-rounds of the 2026 season.

## Use it in the browser

**https://zkrebbekx.github.io/overcut/**

The hosted site runs the same Go engine compiled to WebAssembly, inside a
Web Worker. Nothing leaves your browser. A scheduled workflow follows the
race calendar: it checks every twenty minutes, syncs when a session has
just ended (or the official grid is due), commits the data, and redeploys.

## Install locally

overcut needs Go 1.26 or later.

```bash
go install github.com/zkrebbekx/overcut/cmd/overcut@latest
overcut sync          # download the season from public sources
overcut serve         # open http://127.0.0.1:8080
```

## Data store

The whole season lives in one portable file, `data/season2026.json`
(about 20 KB compressed). It holds the calendar, every qualifying,
sprint, and race classification, and every asset's per-gameday price,
ownership, and official points by session. The file is committed, so a
clone works offline and the history of the data is the git history.
`overcut sync` regenerates it from the public sources.

## CLI

```bash
overcut project                                    # next round, all assets
overcut optimize -team "ANT,HUL,BOR,COL,LIN,Mercedes,McLaren" -free 3 -budget 121.8
overcut optimize -back ANT,ALB -fp3 "RUS,HAM,VER,…"  # with known weekend state
overcut optimize -chip 3x                          # chips: wildcard | limitless | 3x
overcut prices
overcut backtest
overcut hindsight -round 12
overcut review -round 12 -team "GAS,COL,HUL,ANT,LIN,Mercedes,Ferrari"
overcut sync -when-due                             # only when a session just ended
```

`sync` writes `~/.overcut/season2026.json`. Every other command works
offline from that file and is deterministic for a given seed.

## How the projection works

- **Pace.** Each driver gets a qualifying and a race pace estimate: an
  exponentially weighted average of past positions with a four-round
  half-life, plus a spread fitted from the same data. A known grid blends
  into the race pace.
- **Risk.** Each driver gets a retirement probability, shrunk toward the
  field rate.
- **Components.** Overtake points and driver-of-the-day rates come from the
  official points, not from guesses. The constructor pit-stop component is
  the residual between official constructor points and rule-derived
  points, so a small table difference corrects itself.
- **Simulation.** Each run samples a grid, retirements, a finish order,
  overtakes, the fastest lap, and the driver-of-the-day vote, and scores
  the sample with the official rules. Sprint weekends simulate the sprint
  leg too.

## Data

Three public sources, no authentication:

- Schedule with session times, and the qualifying, sprint, and race
  classifications, from the Jolpica F1 API.
- The official starting grid, with penalties, from the Formula 1 results
  pages.
- Prices, ownership, and official fantasy points from the F1 Fantasy
  game's public feed.

## Development

```bash
go test ./...
golangci-lint run ./...                      # lint the native build
GOOS=js GOARCH=wasm golangci-lint run ./...  # lint the browser build
ast-grep scan                                # the project rules
cd web/app && npm install && npm run dev     # UI with API proxy to :8080
cd web/app && npm run build                  # refresh the embedded UI
```

The UI is React + Vite + Tailwind, embedded into the Go binary from
`web/dist`. Design notes live in `docs/DESIGN.md`.

CI tests on Go 1.26 and 1.27, and fails on any lint finding. Fix the code.
Add a `//nolint` or a configuration exception only with a written reason
next to it.

| Check | What it enforces |
| --- | --- |
| `golangci-lint` (`.golangci.yml`, pinned v2.16.0) | Correctness, security, style, modern Go, and complexity limits: gocognit 20, nestif 4, funlen 80 lines or 50 statements. No package-level variables except sentinel errors. CI runs it on the native build and on the `js/wasm` build. |
| `ast-grep` (`.ast-grep/rules`) | Tests use Given/When/Then `Convey` blocks, with no `t.Run` and no `time.Sleep`. Library code has no `panic`, `context.Background`, `log`, `os.Getenv`, or matching on error text. |
| `go mod tidy -diff`, `gofmt -s -l`, `go vet`, `go fix -diff` | The module is tidy, the code is formatted, and the modernizers have nothing to change. |

The exceptions that stay, each with its reason next to it:

- The simulation uses `math/rand/v2` with a seed. The same seed must give
  the same projection, so a cryptographic generator does not apply.
- `rules.Load` and `dataset.Load` read a path that the caller chooses.
- The JSON error replies of the server and the WASM module encode a struct
  of one string, which cannot fail.
- `cmd/` holds programs: they may print and exit.

## License

MIT
