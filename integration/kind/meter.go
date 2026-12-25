package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"
)

// The meter acts as an ingress in the isolated scaling lab. Count each
// incoming request once, before choosing its route. Count actual responses
// separately by the release that served them, including intentional 5xxs.
type requestCount struct {
	ok, failed int64
}

type serviceLoad struct {
	rate, sent, lost int64
	last             time.Time
	fraction         int64
	byRelease        map[string]requestCount
}

// Ticker wakeups can coalesce when a node is busy. Account for elapsed
// time, preserving fractional requests between wakeups. Bound catch-up
// and record excessive stalls as losses so a weak driver fails the test.
func (m *serviceLoad) due(now time.Time) int64 {
	if m.rate == 0 || !now.After(m.last) {
		return 0
	}
	const unit = int64(time.Second)
	total := m.fraction + m.rate*now.Sub(m.last).Nanoseconds()
	m.last, m.fraction = now, total%unit
	n := total / unit
	if n > m.rate {
		m.lost += n - m.rate
		n = m.rate
	}
	return n
}

type response struct {
	app, release string
	status       int
}

type meterRequest struct {
	path, app, rate string
	out             chan string
}

func meter() {
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	requests := make(chan meterRequest)
	responses := make(chan response, 512)
	mux := http.NewServeMux()
	serve := func(w http.ResponseWriter, r *http.Request) {
		q := meterRequest{r.URL.Path, r.PathValue("app"), r.PathValue("rate"), make(chan string, 1)}
		requests <- q
		result := <-q.out
		if result == "" {
			http.Error(w, "invalid load", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = io.WriteString(w, result)
	}
	mux.HandleFunc("GET /metrics", serve)
	mux.HandleFunc("GET /stats/{app}", serve)
	mux.HandleFunc("POST /load/{app}/{rate}", serve)
	go func() {
		s := &http.Server{Addr: "127.0.0.1:9191", Handler: mux, ReadHeaderTimeout: 3 * time.Second}
		log.Fatal(s.ListenAndServe())
	}()
	services := map[string]*serviceLoad{}
	for _, name := range []string{"parcel", "dispatch"} {
		services[name] = &serviceLoad{byRelease: map[string]requestCount{}}
	}
	addresses := make(map[string]string)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case q := <-requests:
			if q.path == "/metrics" {
				var result string
				for app, m := range services {
					result += fmt.Sprintf("ingress_requests_total{service=%q} %d\n", app, m.sent)
					for release, counts := range m.byRelease {
						result += fmt.Sprintf("http_requests_total{service=%q,code=\"200\",release=%q} %d\nhttp_requests_total{service=%q,code=\"500\",release=%q} %d\n", app, release, counts.ok, app, release, counts.failed)
					}
				}
				q.out <- result
				continue
			}
			m := services[q.app]
			if m == nil || q.rate != "" && q.rate != "36" && q.rate != "72" {
				q.out <- ""
				continue
			}
			if q.rate != "" {
				m.last = time.Now()
				m.rate, _ = strconv.ParseInt(q.rate, 10, 64)
			}
			var ok, failed int64
			for _, totals := range m.byRelease {
				ok += totals.ok
				failed += totals.failed
			}
			data, _ := json.Marshal(map[string]int64{"at": time.Now().UnixMilli(), "rate": m.rate, "sent": m.sent, "lost": m.lost, "ok": ok, "failed": failed})
			q.out <- string(data)
		case res := <-responses:
			m := services[res.app]
			if res.release == "" || res.status != http.StatusOK && res.status != http.StatusInternalServerError {
				m.lost++
				continue
			}
			counts := m.byRelease[res.release]
			if res.status == http.StatusOK {
				counts.ok++
			} else {
				counts.failed++
			}
			m.byRelease[res.release] = counts
		case <-tick.C:
			now := time.Now()
			for app, m := range services {
				for range m.due(now) {
					m.sent++
					host := app
					if app == "parcel" && m.sent%4 == 0 {
						host += "-preview"
					}
					if addresses[host] == "" {
						if ips, err := net.LookupHost(host); err == nil && len(ips) > 0 {
							addresses[host] = "http://" + net.JoinHostPort(ips[0], "80") + "/orders"
						}
						if addresses[host] == "" {
							m.lost++
							continue
						}
					}
					go sendOrder(client, app, host, addresses[host], responses)
				}
			}
		}
	}
}

func sendOrder(client *http.Client, app, host, endpoint string, results chan<- response) {
	result := response{app: app}
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		log.Fatal(err)
	}
	req.Host = host
	if host != app {
		req.Header.Set("X-Cohort", "preview")
	}
	if resp, err := client.Do(req); err == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if err == nil {
			result.release, result.status = resp.Header.Get("X-Gantry-Release"), resp.StatusCode
		}
	}
	results <- result
}

// A newly created Service can have ready endpoints before DNS and the
// first route have propagated to this pod. Exercise the data path first,
// then measure every order from the start of the initial baseline onward.
func awaitFirstRoute(host string) {
	start := time.Now()
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	for time.Since(start) < 15*time.Second {
		resp, err := client.Get("http://" + host + "/readyz")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				log.Printf("first HTTP readiness for %s after %s", host, time.Since(start).Round(time.Millisecond))
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	log.Fatal("initial route did not become reachable")
}

// Test commands use kubectl exec into the traffic container. The load
// controls listen only on the loopback interface inside the meter pod.
func meterControl(args []string) {
	if args[0] != "parcel" && args[0] != "dispatch" {
		log.Fatal("unknown test service")
	}
	if len(args) == 2 && args[1] == "start" {
		awaitFirstRoute(args[0])
		if args[0] == "parcel" {
			awaitFirstRoute("parcel-preview")
		}
		args[1] = "36"
	}
	method, path := http.MethodGet, "/stats/"+args[0]
	if len(args) == 2 {
		method, path = http.MethodPost, "/load/"+args[0]+"/"+args[1]
	}
	req, err := http.NewRequest(method, "http://127.0.0.1:9191"+path, nil)
	if err != nil {
		log.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		log.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Fatal(resp.Status)
	}
	_, _ = io.Copy(os.Stdout, resp.Body)
	_, _ = fmt.Fprintln(os.Stdout)
}
