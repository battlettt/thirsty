// Command e2echeck verifies a simulated end-to-end run (scripts/e2e.sh): the
// fleet simulator has published four devices' readings through Mosquitto,
// and the backend should have stored, analysed and notified on them.
//
// It checks, and prints the numbers for the README:
//  1. every reading a device got a PUBACK for is in TimescaleDB, once;
//  2. the device that lost Wi-Fi for 30 hours has no gap: the outage buffer
//     delivered every reading taken during the outage;
//  3. the drying fern got a "water soon" alert before its soil actually
//     crossed the dry line, and the push reached ntfy;
//  4. the dashboard API serves the devices, history and forecast;
//  5. a device certificate cannot publish as another device.
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/jackc/pgx/v5"
)

type devReport struct {
	ID           string  `json:"id"`
	Readings     int     `json:"readings"`
	Sent         int     `json:"sent"`
	Left         int     `json:"left_on_device"`
	NetAttempts  int     `json:"net_attempts"`
	NetFailures  int     `json:"net_failures"`
	MaxBuffered  int     `json:"max_buffered"`
	Dropped      int     `json:"dropped"`
	DryCrossedAt float64 `json:"dry_crossed_at"`
	OutageStart  float64 `json:"outage_start"`
	OutageEnd    float64 `json:"outage_end"`
	MAhPerDay    float64 `json:"mAh_per_day"`
	BatteryDays  float64 `json:"battery_days"`
}

type report struct {
	Days    float64     `json:"days"`
	Devices []devReport `json:"devices"`
}

var failed bool

func check(ok bool, format string, a ...any) {
	mark := "PASS"
	if !ok {
		mark, failed = "FAIL", true
	}
	fmt.Printf("%s  %s\n", mark, fmt.Sprintf(format, a...))
}

func main() {
	reportPath := flag.String("report", "out/fleet.json", "fleet run report")
	dbURL := flag.String("db", "postgres://thirsty:thirsty@localhost:5432/thirsty", "")
	api := flag.String("api", "http://localhost:8080", "")
	ntfy := flag.String("ntfy", "http://localhost:8090/thirsty-alerts", "")
	broker := flag.String("broker", "ssl://localhost:8883", "")
	certs := flag.String("certs", "certs", "")
	flag.Parse()
	ctx := context.Background()

	var rep report
	raw, err := os.ReadFile(*reportPath)
	if err != nil {
		log.Fatal(err)
	}
	if err := json.Unmarshal(raw, &rep); err != nil {
		log.Fatal(err)
	}
	db, err := pgx.Connect(ctx, *dbURL)
	if err != nil {
		log.Fatal(err)
	}

	want := 0
	for _, d := range rep.Devices {
		want += d.Sent
	}
	// The broker may still be handing the last batches to the backend.
	var stored int
	for i := 0; i < 60; i++ {
		db.QueryRow(ctx, `SELECT count(*) FROM readings`).Scan(&stored)
		if stored >= want {
			break
		}
		time.Sleep(time.Second)
	}

	fmt.Printf("\n== Readings (%.0f simulated days, %d devices)\n", rep.Days, len(rep.Devices))
	for _, d := range rep.Devices {
		var n int
		db.QueryRow(ctx, `SELECT count(*) FROM readings WHERE device_id = $1`, d.ID).Scan(&n)
		check(n == d.Sent && d.Readings == d.Sent+d.Left && d.Dropped == 0,
			"%-11s taken %d, acknowledged %d, stored %d, still on device %d, lost 0",
			d.ID, d.Readings, d.Sent, n, d.Left)
	}

	fmt.Printf("\n== Wi-Fi outage\n")
	for _, d := range rep.Devices {
		if d.OutageEnd == 0 {
			continue
		}
		from, to := time.Unix(int64(d.OutageStart), 0), time.Unix(int64(d.OutageEnd), 0)
		var during int
		var maxGap float64
		db.QueryRow(ctx, `SELECT count(*) FROM readings WHERE device_id = $1 AND ts >= $2 AND ts < $3`, d.ID, from, to).Scan(&during)
		db.QueryRow(ctx, `
			SELECT coalesce(max(extract(epoch FROM ts - prev)), 0) FROM (
				SELECT ts, lag(ts) OVER (ORDER BY ts) AS prev FROM readings WHERE device_id = $1) x`, d.ID).Scan(&maxGap)
		expect := int(to.Sub(from) / (15 * time.Minute))
		check(during >= expect-1 && maxGap <= 901,
			"%-11s %.0f h offline: %d of %d readings taken offline are stored, largest gap %.0f min, peak buffer %d readings, %d of %d connection attempts failed",
			d.ID, to.Sub(from).Hours(), during, expect, maxGap/60, d.MaxBuffered, d.NetFailures, d.NetAttempts)
	}

	fmt.Printf("\n== Alerts\n")
	for _, d := range rep.Devices {
		if d.DryCrossedAt == 0 {
			continue
		}
		cross := time.Unix(int64(d.DryCrossedAt), 0)
		var at time.Time
		var pred *time.Time
		var msg string
		err := db.QueryRow(ctx, `SELECT at, predicted_cross, message FROM alerts WHERE device_id = $1 AND kind = 'water_soon'`, d.ID).
			Scan(&at, &pred, &msg)
		if err != nil {
			check(false, "%s: no water_soon alert (%v)", d.ID, err)
			continue
		}
		lead := cross.Sub(at)
		errH := 0.0
		if pred != nil {
			errH = pred.Sub(cross).Hours()
		}
		check(lead > 6*time.Hour,
			"%-11s water_soon %.1f h before the soil actually crossed 30%% (forecast off by %+.1f h): %q",
			d.ID, lead.Hours(), errH, msg)
	}
	var falseSoon int
	db.QueryRow(ctx, `SELECT count(*) FROM alerts WHERE kind = 'water_soon' AND device_id = 'monstera-03'`).Scan(&falseSoon)
	check(falseSoon == 0, "monstera-03 (slow, not near dry) got no alert")

	var pushes []string
	for i := 0; i < 20 && len(pushes) == 0; i++ {
		pushes = ntfyMessages(*ntfy)
		if len(pushes) == 0 {
			time.Sleep(time.Second)
		}
	}
	got := false
	for _, p := range pushes {
		if strings.Contains(p, "fern-01 will need water") {
			got = true
		}
	}
	check(got, "push notification reached ntfy (%d messages on the topic)", len(pushes))

	fmt.Printf("\n== Dashboard API\n")
	var devs []struct {
		ID       string `json:"id"`
		Forecast struct {
			State string `json:"state"`
		} `json:"forecast"`
	}
	getJSON(*api+"/api/devices", &devs)
	states := []string{}
	for _, d := range devs {
		states = append(states, d.ID+"="+d.Forecast.State)
	}
	check(len(devs) == len(rep.Devices), "/api/devices lists %d devices: %s", len(devs), strings.Join(states, ", "))
	var hist []json.RawMessage
	getJSON(*api+"/api/devices/fern-01/history?hours=96&to="+time.Now().Add(time.Hour).UTC().Format(time.RFC3339), &hist)
	check(len(hist) > 300, "/api/devices/fern-01/history returns %d points", len(hist))
	resp, err := http.Get(*api + "/")
	check(err == nil && resp.StatusCode == 200, "dashboard page served")

	fmt.Printf("\n== Broker access control\n")
	spoofTS := time.Now().Add(-time.Minute).Unix()
	err = spoof(*broker, *certs, spoofTS)
	time.Sleep(3 * time.Second)
	var spoofed int
	db.QueryRow(ctx, `SELECT count(*) FROM readings WHERE device_id = 'basil-02' AND ts = $1`, time.Unix(spoofTS, 0)).Scan(&spoofed)
	check(spoofed == 0, "fern-01's certificate publishing to thirsty/basil-02/up: nothing stored (publish err: %v)", err)

	var dups int64
	var stats map[string]int64
	getJSON(*api+"/api/stats", &stats)
	dups = stats["duplicates"]
	fmt.Printf("\nbackend: %d messages, %d readings inserted, %d duplicates ignored, %d rejected, %d alerts\n",
		stats["messages"], stats["inserted"], dups, stats["rejected"], stats["alerts"])
	fmt.Printf("\n== Energy (simulated, from the power model)\n")
	for _, d := range rep.Devices {
		fmt.Printf("%-11s %.2f mAh/day -> %.0f days on 1600 mAh usable\n", d.ID, d.MAhPerDay, d.BatteryDays)
	}
	if failed {
		os.Exit(1)
	}
}

func getJSON(url string, v any) {
	r, err := http.Get(url)
	if err != nil {
		log.Printf("GET %s: %v", url, err)
		return
	}
	defer r.Body.Close()
	json.NewDecoder(r.Body).Decode(v)
}

func ntfyMessages(topicURL string) []string {
	r, err := http.Get(topicURL + "/json?poll=1&since=all")
	if err != nil {
		return nil
	}
	defer r.Body.Close()
	var out []string
	sc := bufio.NewScanner(io.LimitReader(r.Body, 1<<20))
	for sc.Scan() {
		var m struct {
			Event   string `json:"event"`
			Message string `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &m) == nil && m.Event == "message" {
			out = append(out, m.Message)
		}
	}
	return out
}

// spoof connects with fern-01's certificate and publishes a reading as
// basil-02. The broker's ACL must drop it.
func spoof(broker, dir string, ts int64) error {
	ca, _ := os.ReadFile(dir + "/ca.crt")
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	cert, err := tls.LoadX509KeyPair(dir+"/fern-01.crt", dir+"/fern-01.key")
	if err != nil {
		return err
	}
	opts := mqtt.NewClientOptions().AddBroker(broker).SetClientID("fern-01-spoof").
		SetTLSConfig(&tls.Config{RootCAs: pool, Certificates: []tls.Certificate{cert}})
	c := mqtt.NewClient(opts)
	if t := c.Connect(); t.Wait() && t.Error() != nil {
		return t.Error()
	}
	defer c.Disconnect(100)
	payload := fmt.Sprintf(`{"v":1,"id":"basil-02","fw":"6.6.6","dropped":0,"r":[[%d,1000,215,500,800,3950,0]]}`, ts)
	t := c.Publish("thirsty/basil-02/up", 1, false, payload)
	t.Wait()
	return t.Error()
}
