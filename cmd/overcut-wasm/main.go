//go:build js && wasm

// Command overcut-wasm exposes the engine to a browser. Every function
// takes and returns JSON strings, so the JavaScript side stays thin.
//
//	overcut.load(seasonJSON)            -> "" or an error message
//	overcut.season()                    -> SeasonView
//	overcut.rules()                     -> rules.Config
//	overcut.project(inputJSON)          -> ProjectionView
//	overcut.optimize(inputJSON)         -> OptimizeView
//	overcut.prices()                    -> PricesView
//	overcut.backtest(sims)              -> backtest.Report
//	overcut.hindsight(round, top)       -> HindsightView
package main

import (
	"encoding/json"
	"errors"
	"syscall/js"

	"github.com/zkrebbekx/overcut/internal/dataset"
	"github.com/zkrebbekx/overcut/internal/engine"
	"github.com/zkrebbekx/overcut/rules"
)

// errorBody is the JSON reply for an error.
type errorBody struct {
	Error string `json:"error"`
}

// errNotLoaded reports a call before overcut.load.
var errNotLoaded = errors.New("no season is loaded; call overcut.load first")

// reply encodes a result or an error as the JSON the worker expects.
func reply(v any, err error) string {
	if err == nil {
		b, merr := json.Marshal(v)
		if merr == nil {
			return string(b)
		}
		err = merr
	}
	b, _ := json.Marshal(errorBody{Error: err.Error()}) //nolint:errchkjson // a struct of one string cannot fail to encode.
	return string(b)
}

// app holds the engine of the loaded season.
type app struct {
	eng *engine.Engine
}

// fn exposes a call that needs a loaded season and returns a JSON reply.
func (a *app) fn(call func(args []js.Value) string) js.Func {
	return js.FuncOf(func(_ js.Value, args []js.Value) any {
		if a.eng == nil {
			return reply(nil, errNotLoaded)
		}
		return call(args)
	})
}

// decode reads a JSON argument into v.
func decode(arg js.Value, v any) error {
	return json.Unmarshal([]byte(arg.String()), v)
}

func main() {
	a := &app{}
	api := js.Global().Get("Object").New()

	api.Set("load", js.FuncOf(func(_ js.Value, args []js.Value) any {
		var d dataset.Data
		if err := decode(args[0], &d); err != nil {
			return err.Error()
		}
		a.eng = engine.New(d, rules.Default())
		return ""
	}))
	api.Set("season", a.fn(func([]js.Value) string { return reply(a.eng.Season(), nil) }))
	api.Set("rules", a.fn(func([]js.Value) string { return reply(a.eng.Rules(), nil) }))
	api.Set("project", a.fn(func(args []js.Value) string {
		var in engine.ProjectInput
		if err := decode(args[0], &in); err != nil {
			return reply(nil, err)
		}
		return reply(a.eng.Project(in))
	}))
	api.Set("optimize", a.fn(func(args []js.Value) string {
		var in engine.OptimizeInput
		if err := decode(args[0], &in); err != nil {
			return reply(nil, err)
		}
		return reply(a.eng.Optimize(in))
	}))
	api.Set("prices", a.fn(func([]js.Value) string { return reply(a.eng.Prices(), nil) }))
	api.Set("backtest", a.fn(func(args []js.Value) string { return reply(a.eng.Backtest(args[0].Int()), nil) }))
	api.Set("hindsight", a.fn(func(args []js.Value) string { return reply(a.eng.Hindsight(args[0].Int(), args[1].Int())) }))
	api.Set("review", a.fn(func(args []js.Value) string {
		var in engine.ReviewInput
		if err := decode(args[0], &in); err != nil {
			return reply(nil, err)
		}
		return reply(a.eng.Review(in))
	}))

	js.Global().Set("overcut", api)
	select {}
}
