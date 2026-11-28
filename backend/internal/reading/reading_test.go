package reading

import (
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

func TestParse(t *testing.T) {
	p := `{"v":1,"id":"fern-01","fw":"1.0.0","dropped":2,"r":[[1795000000,423,-15,501,54612,3987,0],[1795000900,420,215,480,0,3986,2]]}`
	b, err := Parse("thirsty/fern-01/up", []byte(p), now)
	if err != nil {
		t.Fatal(err)
	}
	if b.Device != "fern-01" || b.Dropped != 2 || len(b.Readings) != 2 {
		t.Fatalf("got %+v", b)
	}
	r := b.Readings[0]
	if r.Moisture != 42.3 || r.TempC != -1.5 || r.RH != 50.1 || r.Lux != 54612 || r.BatteryMV != 3987 {
		t.Fatalf("got %+v", r)
	}
	if !b.Readings[0].HasMoisture() || b.Readings[1].Flags != LightErr {
		t.Fatal("flags")
	}
}

func TestParseRejects(t *testing.T) {
	row := `[1795000000,423,215,501,100,3987,0]`
	cases := map[string]struct{ topic, payload string }{
		"spoofed id":      {"thirsty/fern-01/up", `{"v":1,"id":"basil-02","r":[` + row + `]}`},
		"bad topic":       {"thirsty/fern-01/down", `{"v":1,"id":"fern-01","r":[` + row + `]}`},
		"nested topic":    {"thirsty/a/b/up", `{"v":1,"id":"a","r":[` + row + `]}`},
		"future version":  {"thirsty/fern-01/up", `{"v":2,"id":"fern-01","r":[` + row + `]}`},
		"empty batch":     {"thirsty/fern-01/up", `{"v":1,"id":"fern-01","r":[]}`},
		"short row":       {"thirsty/fern-01/up", `{"v":1,"id":"fern-01","r":[[1795000000,423]]}`},
		"moisture > 100%": {"thirsty/fern-01/up", `{"v":1,"id":"fern-01","r":[[1795000000,1001,215,501,100,3987,0]]}`},
		"clock never set": {"thirsty/fern-01/up", `{"v":1,"id":"fern-01","r":[[0,423,215,501,100,3987,0]]}`},
		"clock in future": {"thirsty/fern-01/up", `{"v":1,"id":"fern-01","r":[[1895000000,423,215,501,100,3987,0]]}`},
		"not json":        {"thirsty/fern-01/up", `{"v":1,`},
	}
	for name, c := range cases {
		if _, err := Parse(c.topic, []byte(c.payload), now); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	big := `{"v":1,"id":"fern-01","r":[` + strings.Repeat(row+",", 64) + row + `]}`
	if _, err := Parse("thirsty/fern-01/up", []byte(big), now); err == nil {
		t.Error("65-reading batch accepted")
	}
}
