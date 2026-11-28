// Command eval measures how early, and how accurately, each alerting method
// warns before a pot actually goes dry.
//
// Input is a trace from the firmware simulator (firmware/host: fleet trace):
// what each device reported every 15 minutes, next to the true moisture the
// plant model had at that moment. The alert engine is replayed over it hour
// by hour, exactly as the ingest service runs it, and every warning is
// compared with the moment the true moisture crossed the threshold.
//
//	go run ./cmd/eval -trace traces.csv -out ../docs/eval.md
package main

import (
	"encoding/csv"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/battlettt/thirsty/backend/internal/alert"
	"github.com/battlettt/thirsty/backend/internal/predict"
)

type row struct {
	t         time.Time
	truth     float64
	reported  float64
	waterings int
}

type cycle struct {
	plant    string
	idx      int       // waterings counter
	cross    time.Time // first true reading below threshold, zero if watered first
	end      time.Time
	readings []row
}

type method struct {
	name         string
	engine       alert.Engine
	reactiveOnly bool
}

type result struct {
	crossed, warnedAhead6, warnedAhead0, late, missed, tooEarly int
	leads                                                       []float64 // hours, crossed cycles that got any warning
	err24, err12                                                []float64 // |forecast - truth| hours at 24 h and 12 h before
	notCrossedWarned, notCrossed                                int
}

func main() {
	trace := flag.String("trace", "traces.csv", "trace from `fleet trace`")
	out := flag.String("out", "", "write the markdown report here (default stdout)")
	check := flag.Bool("check", false, "exit non-zero if the shipped method regresses")
	flag.Parse()

	plants, order, err := load(*trace)
	if err != nil {
		log.Fatal(err)
	}
	th := predict.DefaultConfig().Threshold

	var cycles []cycle
	for _, id := range order {
		rows := plants[id]
		var cur *cycle
		for _, r := range rows {
			if cur == nil || r.waterings != cur.idx {
				if cur != nil {
					cur.end = r.t
					cycles = append(cycles, *cur)
				}
				cur = &cycle{plant: id, idx: r.waterings}
			}
			if cur.cross.IsZero() && r.truth < th {
				cur.cross = r.t
			}
			cur.readings = append(cur.readings, r)
		}
		// The last cycle is cut off by the end of the trace; only keep it if it crossed.
		if cur != nil && !cur.cross.IsZero() {
			cur.end = rows[len(rows)-1].t
			cycles = append(cycles, *cur)
		}
	}

	loc := time.UTC
	exp := alert.NewEngine(loc)
	lin := alert.NewEngine(loc)
	lin.Method = predict.Linear
	methods := []method{
		{"Alert when dry (reactive)", exp, true},
		{"Linear trend, last 24 h", lin, false},
		{"Exponential, whole cycle (shipped)", exp, false},
	}

	results := make([]result, len(methods))
	for mi, m := range methods {
		results[mi] = run(m, plants, order, cycles)
	}

	if *check {
		r := results[len(results)-1]
		lead := quantile(r.leads, 0.5)
		if r.crossed == 0 || float64(r.warnedAhead6)/float64(r.crossed) < 0.95 || lead < 12 || lead > 30 || mean(r.err12) > 6 {
			log.Fatalf("regression: warned 6h+ %d/%d, median lead %.1f h, 12h error %.1f h", r.warnedAhead6, r.crossed, lead, mean(r.err12))
		}
		log.Printf("ok: warned 6h+ ahead %d/%d, median lead %.1f h, 12h-out error %.1f h", r.warnedAhead6, r.crossed, lead, mean(r.err12))
	}

	md := report(*trace, plants, order, cycles, methods, results)
	if *out == "" {
		fmt.Print(md)
		return
	}
	if err := os.WriteFile(*out, []byte(md), 0o644); err != nil {
		log.Fatal(err)
	}
}

func load(path string) (map[string][]row, []string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	if _, err := r.Read(); err != nil {
		return nil, nil, err
	}
	plants := map[string][]row{}
	var order []string
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		ts, _ := strconv.ParseInt(rec[1], 10, 64)
		truth, _ := strconv.ParseFloat(rec[2], 64)
		rep, _ := strconv.ParseFloat(rec[3], 64)
		w, _ := strconv.Atoi(rec[6])
		if _, ok := plants[rec[0]]; !ok {
			order = append(order, rec[0])
		}
		plants[rec[0]] = append(plants[rec[0]], row{time.Unix(ts, 0).UTC(), truth, rep, w})
	}
	return plants, order, nil
}

// run replays one method over every plant, evaluating after every 4th
// reading (the device uploads hourly), with the last 7 days in view.
func run(m method, plants map[string][]row, order []string, cycles []cycle) result {
	type key struct {
		plant string
		idx   int
	}
	firstWarn := map[key]time.Time{}
	for _, id := range order {
		rows := plants[id]
		var st alert.State
		pts := make([]predict.Point, 0, len(rows))
		lo := 0
		for i, r := range rows {
			pts = append(pts, predict.Point{T: r.t, M: r.reported})
			if (i+1)%4 != 0 {
				continue
			}
			for r.t.Sub(pts[lo].T) > 7*24*time.Hour {
				lo++
			}
			alerts, ns, _ := m.engine.Evaluate(id, pts[lo:], 0, st)
			st = ns
			for _, a := range alerts {
				if m.reactiveOnly && a.Kind != alert.Dry {
					continue
				}
				if a.Kind != alert.Dry && a.Kind != alert.WaterSoon {
					continue
				}
				k := key{id, r.waterings}
				if _, ok := firstWarn[k]; !ok {
					firstWarn[k] = a.At
				}
			}
		}
	}

	var res result
	for _, c := range cycles {
		w, warned := firstWarn[key{c.plant, c.idx}]
		if c.cross.IsZero() {
			res.notCrossed++
			if warned {
				res.notCrossedWarned++
			}
			continue
		}
		res.crossed++
		if !warned {
			res.missed++
			continue
		}
		lead := c.cross.Sub(w).Hours()
		res.leads = append(res.leads, lead)
		switch {
		case lead >= 6:
			res.warnedAhead6++
		case lead >= 0:
			res.warnedAhead0++
		default:
			res.late++
		}
		if lead > 36 {
			res.tooEarly++
		}
		if !m.reactiveOnly {
			for _, h := range []float64{24, 12} {
				if e, ok := forecastError(m.engine, plants[c.plant], c, h); ok {
					if h == 24 {
						res.err24 = append(res.err24, e)
					} else {
						res.err12 = append(res.err12, e)
					}
				}
			}
		}
	}
	return res
}

// forecastError asks the method, at the last upload at least h hours before
// the true crossing, when the crossing will be, and returns the error in hours.
// The prior rate comes from a replay of the plant's history up to that point.
func forecastError(e alert.Engine, rows []row, c cycle, h float64) (float64, bool) {
	at := c.cross.Add(-time.Duration(h * float64(time.Hour)))
	var pts []predict.Point
	var st alert.State
	var fc predict.Forecast
	for i, r := range rows {
		if r.t.After(at) {
			break
		}
		pts = append(pts, predict.Point{T: r.t, M: r.reported})
		if (i+1)%4 == 0 {
			lo := 0
			for r.t.Sub(pts[lo].T) > 7*24*time.Hour {
				lo++
			}
			pts = pts[lo:]
			_, st, fc = e.Evaluate(c.plant, pts, 0, st)
		}
	}
	if fc.State != predict.StateDrying || len(pts) == 0 || pts[len(pts)-1].T.Before(c.readings[0].t) {
		return 0, false
	}
	return math.Abs(fc.CrossAt.Sub(c.cross).Hours()), true
}

func pct(a, b int) string {
	if b == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.1f%%", 100*float64(a)/float64(b))
}

func quantile(v []float64, q float64) float64 {
	if len(v) == 0 {
		return math.NaN()
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	return s[int(math.Round(q*float64(len(s)-1)))]
}

func mean(v []float64) float64 {
	if len(v) == 0 {
		return math.NaN()
	}
	t := 0.0
	for _, x := range v {
		t += x
	}
	return t / float64(len(v))
}

func report(trace string, plants map[string][]row, order []string, cycles []cycle, ms []method, rs []result) string {
	var b strings.Builder
	n := 0
	for _, id := range order {
		n += len(plants[id])
	}
	first := plants[order[0]]
	days := first[len(first)-1].t.Sub(first[0].t).Hours() / 24
	fmt.Fprintf(&b, "# Alert eval\n\n")
	fmt.Fprintf(&b, "Generated by `make eval` from a simulator trace: %d plants, %.0f days each, %d readings, %d drying cycles. ",
		len(order), days, n, len(cycles))
	fmt.Fprintf(&b, "Each plant has its own pot size, light, temperature and owner (some water as soon as the pot is dry, some forget for a day). ")
	fmt.Fprintf(&b, "The readings are what the firmware would send: real driver code reading simulated chips, with probe noise and temperature drift. ")
	fmt.Fprintf(&b, "Ground truth is the plant model's true moisture. The threshold is 30%%, the warning horizon is 24 hours, and every method is replayed hourly with a week of history, as the ingest service runs it.\n\n")

	crossed := rs[0].crossed
	fmt.Fprintf(&b, "## How early does the owner hear about it?\n\n")
	fmt.Fprintf(&b, "%d cycles actually went dry. For each, the first warning (\"water soon\" or \"dry\") is compared with the moment the true moisture crossed 30%%.\n\n", crossed)
	fmt.Fprintf(&b, "| Method | Warned 6 h+ ahead | Warned 0 to 6 h ahead | Late | Missed | Median lead | 10th pct lead | Warned >36 h early |\n|---|---|---|---|---|---|---|---|\n")
	for i, m := range ms {
		r := rs[i]
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %+.1f h | %+.1f h | %s |\n", m.name,
			pct(r.warnedAhead6, r.crossed), pct(r.warnedAhead0, r.crossed), pct(r.late, r.crossed), pct(r.missed, r.crossed),
			quantile(r.leads, 0.5), quantile(r.leads, 0.1), pct(r.tooEarly, r.crossed))
	}
	fmt.Fprintf(&b, "\nLead is hours before the true crossing (negative = after). \"Late\" for the reactive method is the median-of-5 smoothing plus waiting for the next hourly upload.\n\n")

	fmt.Fprintf(&b, "## How accurate is the forecast?\n\n")
	fmt.Fprintf(&b, "At the last upload 24 h and 12 h before each true crossing, each forecasting method was asked when the crossing would happen.\n\n")
	fmt.Fprintf(&b, "| Method | Mean error 24 h out | 90th pct 24 h out | Mean error 12 h out | 90th pct 12 h out | Forecasts |\n|---|---|---|---|---|---|\n")
	for i, m := range ms {
		if m.reactiveOnly {
			continue
		}
		r := rs[i]
		fmt.Fprintf(&b, "| %s | %.1f h | %.1f h | %.1f h | %.1f h | %d |\n", m.name,
			mean(r.err24), quantile(r.err24, 0.9), mean(r.err12), quantile(r.err12, 0.9), len(r.err24)+len(r.err12))
	}
	fmt.Fprintf(&b, "\n## Cycles that never went dry\n\n")
	fmt.Fprintf(&b, "In %d cycles the owner watered before the pot reached 30%%. A \"water soon\" warning in one of those is not wrong (it was going to be dry), but it is a notification the owner did not need.\n\n", rs[0].notCrossed)
	fmt.Fprintf(&b, "| Method | Warned anyway |\n|---|---|\n")
	for i, m := range ms {
		fmt.Fprintf(&b, "| %s | %s |\n", m.name, pct(rs[i].notCrossedWarned, rs[i].notCrossed))
	}
	fmt.Fprintf(&b, "\n## What this does not show\n\n")
	fmt.Fprintf(&b, "- The plant model is mine. Real soil has hysteresis, root uptake that changes with growth, and probes that drift over months. The method should be re-checked against a real pot once the hardware exists.\n")
	fmt.Fprintf(&b, "- The trace has no Wi-Fi outages; the outage path is tested end to end separately (see the README).\n")
	fmt.Fprintf(&b, "\nTrace: `%s`.\n", trace)
	return b.String()
}
