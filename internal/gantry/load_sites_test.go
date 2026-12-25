//go:build loadtest

package gantry

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A cluster is complete only when every requested service has a successful
// receipt on that cluster. Include offline sites, failed pushes and time before
// the first lease in the same clock as the entire run.
type siteResult struct {
	Cluster     string     `json:"cluster"`
	Expected    int        `json:"expected"`
	Succeeded   int        `json:"succeeded"`
	Failed      int        `json:"failed"`
	Unconfirmed int        `json:"unconfirmed"`
	Peak        int        `json:"peakConcurrent"`
	Claims      milestones `json:"firstLeaseObservedMs"`
	ValidatedMs milestones `json:"confirmedMs"`
	TerminalMs  milestones `json:"terminalMs"`
}

func (l *loadRun) bySite(start time.Time, done map[string]loadSample, firstClaims map[string]int64, changes map[string]loadReceipt) []siteResult {
	sites := make([]siteResult, l.Clusters)
	for i := range sites {
		s := &sites[i]
		s.Cluster, s.Expected = loadID(i), l.Changes
		var claimed, passed, terminal []int64
		for j := range l.Changes {
			app := loadApp(j)
			key := app + "/" + s.Cluster
			if ms, ok := firstClaims[key]; ok {
				claimed = append(claimed, ms)
			}
			job, ok := done[key]
			if !ok || job.release != changes[app].r.Release {
				s.Unconfirmed++
				continue
			}
			ms := job.ack.Sub(start).Milliseconds()
			terminal = append(terminal, ms)
			if job.ok {
				s.Succeeded++
				passed = append(passed, ms)
			} else {
				s.Failed++
			}
		}
		s.Claims = reached(claimed, l.Changes)
		s.ValidatedMs = reached(passed, l.Changes)
		s.TerminalMs = reached(terminal, l.Changes)
	}
	return sites
}

func TestLoadSiteMilestones(t *testing.T) {
	run := loadRun{loadOptions: loadOptions{Clusters: 3, Changes: 2, Offline: 1}}
	start := time.Now()
	done := map[string]loadSample{}
	claims := map[string]int64{}
	changes := map[string]loadReceipt{}
	for i := range 2 {
		app := loadApp(i)
		changes[app] = loadReceipt{r: receipt{Release: app}}
		for j := range 2 {
			site := loadID(j)
			key := app + "/" + site
			claims[key] = int64(i + j)
			end := start.Add(time.Duration(i+j+4) * time.Second)
			done[key] = loadSample{site: site, app: app, release: app, began: start.Add(time.Duration(i) * time.Second), ended: end.Add(-time.Millisecond), ack: end, ok: i+j < 2}
		}
	}
	sites := run.bySite(start, done, claims, changes)
	parallel := run.parallelism(done, sites)
	require.Len(t, sites, 3)
	assert.Equal(t, 2, parallel.Full)
	assert.Equal(t, 2, sites[0].Peak)
	require.NotNil(t, sites[0].ValidatedMs.All)
	assert.EqualValues(t, 5000, *sites[0].ValidatedMs.All)
	assert.Equal(t, 1, sites[1].Failed)
	assert.Nil(t, sites[1].ValidatedMs.All)
	require.NotNil(t, sites[1].TerminalMs.All)
	assert.EqualValues(t, 6000, *sites[1].TerminalMs.All)
	assert.Equal(t, 2, sites[2].Unconfirmed)
	assert.Zero(t, sites[2].Peak)
	assert.Nil(t, sites[2].TerminalMs.All)
	assert.Nil(t, sites[2].Claims.First)
}

func TestLoadDenseClusterSettings(t *testing.T) {
	names := make(map[string]bool, 5000)
	for i := range 5000 {
		key := loadApp(i)
		require.True(t, nameOK(key))
		require.False(t, names[key])
		names[key] = true
	}
	assert.Equal(t, "parcel-999", loadApp(999))
	assert.Equal(t, "parcel-1000", loadApp(1000))
	assert.Equal(t, "parcel-4999", loadApp(4999))
}

func TestLoadDensePolicy(t *testing.T) {
	l := &loadRun{loadOptions: loadOptions{Strategy: ab, Clusters: 10, Changes: 5000, Apps: 5000}, admin: []string{"127.0.0.1:31001", "127.0.0.1:31002"}}
	l.metrics = &metricLoad{policy: l.metricPolicy(t)}
	raw, env := l.buildHubConfig(nil)
	assert.Len(t, env, l.Clusters+l.Apps)
	assert.Len(t, l.hooks, l.Apps)
	assert.Len(t, l.secrets, l.Clusters)
	file := filepath.Join(t.TempDir(), "hub.yaml")
	require.NoError(t, os.WriteFile(file, raw, 0600))
	_, err := New().WithArgs("check", "-config", file).Build(t.Context())
	require.NoError(t, err)
}

// Each service contributes just once, at the last successful destination.
// Keep time waiting to send its hook on the burst clock. The per-hook clock
// measures the same response from immediately before that individual push.
type serviceResults struct {
	Completed   int        `json:"validatedOnAllClusters"`
	BurstToLast milestones `json:"burstToLastMs"`
	PushToLast  milestones `json:"pushToLastMs"`
}

func (l *loadRun) byService(list []*loadChange, events map[string]loadReceipt, done map[string]loadSample) serviceResults {
	var burst, individual []int64
	for _, c := range list {
		event, ok := events[c.Application]
		if !ok || event.err != nil || c.ValidatedMs.All == nil {
			continue
		}
		var last time.Time
		for i := range l.Clusters {
			job := done[c.Application+"/"+loadID(i)]
			if !job.ok || job.release != event.r.Release {
				last = time.Time{}
				break
			}
			if job.ack.After(last) {
				last = job.ack
			}
		}
		if last.IsZero() {
			continue
		}
		ms := last.Sub(event.sent).Milliseconds()
		c.PushToLastMs = &ms
		burst = append(burst, *c.ValidatedMs.All)
		individual = append(individual, ms)
	}
	return serviceResults{Completed: len(burst), BurstToLast: reached(burst, l.Changes), PushToLast: reached(individual, l.Changes)}
}

func TestLoadLastDestinationPerService(t *testing.T) {
	l := loadRun{loadOptions: loadOptions{Clusters: 2, Changes: 2}}
	start := time.Now()
	events := map[string]loadReceipt{
		"cart":   {sent: start, r: receipt{Release: "first"}},
		"orders": {sent: start.Add(1900 * time.Millisecond), r: receipt{Release: "last"}},
	}
	done := map[string]loadSample{}
	for app, event := range events {
		for i := range l.Clusters {
			end := start.Add(time.Duration(1+i) * time.Second)
			if app == "orders" {
				end = end.Add(time.Second)
			}
			done[app+"/"+loadID(i)] = loadSample{release: event.r.Release, ok: true, ack: end}
		}
	}
	list := []*loadChange{
		{Application: "cart", ValidatedMs: reached([]int64{1000, 2000}, 2)},
		{Application: "orders", ValidatedMs: reached([]int64{2000, 3000}, 2)},
	}
	s := l.byService(list, events, done)
	assert.Equal(t, 2, s.Completed)
	assert.Equal(t, reached([]int64{2000, 3000}, 2), s.BurstToLast)
	assert.Equal(t, reached([]int64{1100, 2000}, 2), s.PushToLast)
	require.NotNil(t, list[1].PushToLastMs)
	assert.EqualValues(t, 1100, *list[1].PushToLastMs)
	list[1] = &loadChange{Application: "orders", ValidatedMs: reached([]int64{2000}, 2)}
	delete(done, "orders/"+loadID(1))
	s = l.byService(list, events, done)
	assert.Equal(t, 1, s.Completed)
	assert.Nil(t, s.BurstToLast.All)
	assert.Nil(t, s.PushToLast.All)
	assert.Nil(t, list[1].PushToLastMs)
}

// A pushed service with no available controller must stay in the denominator
// when a long benchmark is interrupted or its own deadline fires.
func TestLoadStoppedMeasurement(t *testing.T) {
	for _, mode := range []string{"interrupted", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				l := &loadRun{
					loadOptions: loadOptions{Hubs: 1, Clusters: 1, Changes: 1, PushWorkers: 1, DeadlineSec: 10},
					admin:       []string{"hub.test"}, hooks: []string{"test"}, commits: []string{"old", "new"},
				}
				l.api = &http.Client{Transport: queueTransport(func(r *http.Request) (*http.Response, error) {
					if r.Method == http.MethodPost {
						if mode == "interrupted" {
							time.AfterFunc(time.Second, cancel)
						}
						return queueReply(`{"release":"R","clusters":["site-0000"]}`), nil
					}
					assert.Equal(t, "deadline", mode, "skip readback when interrupted")
					return queueReply(`{"release":"R","application":"parcel-000","revision":"new","total":1,"queued":1}`), nil
				})}
				r := l.measure(ctx, t)
				require.Len(t, r.Changes, 1)
				assert.False(t, r.Complete)
				assert.Equal(t, 1, r.Unconfirmed)
				assert.Nil(t, r.ValidatedMs.All)
				assert.Nil(t, r.Sites[0].ValidatedMs.All)
				assert.Equal(t, "R", r.Changes[0].Release)
				if mode == "interrupted" {
					assert.Equal(t, "interrupted", r.Changes[0].Error)
					assert.Nil(t, r.Changes[0].View)
					assert.Zero(t, r.Failures["deadline_exceeded"])
				} else {
					assert.Equal(t, 1, r.Failures["deadline_exceeded"])
					require.NotNil(t, r.Changes[0].View)
					assert.Equal(t, 1, r.Changes[0].View.Queued)
				}
			})
		})
	}
}
