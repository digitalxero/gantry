package gantry

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

// Policies belong to the reviewed application. Only the controller knows
// where to query Prometheus and how to authenticate to it.
type scalePolicy struct {
	MaxReplicas    int64 `yaml:"maxReplicas" json:"maxReplicas"`
	PreviewPercent int64 `yaml:"previewPercent,omitempty" json:"previewPercent,omitempty"`
}

type rolloutPolicy struct {
	Autoscaling      *scalePolicy  `yaml:"autoscaling,omitempty" json:"autoscaling,omitempty"`
	Strategy         string        `yaml:"strategy" json:"strategy"`
	Interval         time.Duration `yaml:"interval" json:"interval"`
	InitialDelay     time.Duration `yaml:"initialDelay" json:"initialDelay"`
	Timeout          time.Duration `yaml:"timeout" json:"timeout"`
	DrainDelay       time.Duration `yaml:"drainDelay" json:"drainDelay"`
	SuccessThreshold int           `yaml:"successThreshold" json:"successThreshold"`
	FailureThreshold int           `yaml:"failureThreshold" json:"failureThreshold"`
	Triggers         []trigger     `yaml:"triggers" json:"triggers"`
}

type trigger struct {
	Name     string          `yaml:"name" json:"name"`
	Type     string          `yaml:"type" json:"type"`
	Metadata triggerMetadata `yaml:"metadata" json:"metadata"`
}

type triggerMetadata struct {
	Query     string `yaml:"query" json:"query"`
	Unit      string `yaml:"unit,omitempty" json:"unit,omitempty"`
	Operator  string `yaml:"operator" json:"operator"`
	Threshold string `yaml:"threshold" json:"threshold"`
}

const (
	blueGreen = "blueGreen"
	ab        = "ab"
)

func (p *rolloutPolicy) strategy() string {
	if p == nil {
		return ""
	}
	return p.Strategy
}

var candidateMatcher = regexp.MustCompile(`[a-zA-Z_][a-zA-Z0-9_]*\s*=\s*"\{\{candidate\}\}"`)

func (p *rolloutPolicy) validate() error {
	if p == nil {
		return nil
	}
	if p.Interval == 0 {
		p.Interval = 15 * time.Second
	}
	if p.Timeout == 0 {
		p.Timeout = 3 * time.Minute
	}
	if p.SuccessThreshold == 0 {
		p.SuccessThreshold = 3
	}
	if p.FailureThreshold == 0 {
		p.FailureThreshold = 2
	}
	if p.Strategy != blueGreen && p.Strategy != ab {
		return errors.New("use strategy blueGreen or ab")
	}
	if s := p.Autoscaling; s != nil {
		if s.MaxReplicas < 1 || s.MaxReplicas > 100000 {
			return errors.New("autoscaling requires maxReplicas between 1 and 100000")
		}
		if p.Strategy == ab && (s.PreviewPercent < 1 || s.PreviewPercent > 99) || p.Strategy == blueGreen && s.PreviewPercent != 0 {
			return errors.New("autoscaling requires previewPercent from 1 to 99 for ab and no previewPercent for blueGreen")
		}
	}
	if p.SuccessThreshold < 1 || p.SuccessThreshold > 60 || p.FailureThreshold < 1 || p.FailureThreshold > 60 ||
		p.Interval < time.Second || p.Interval > time.Minute || p.Timeout < 3*time.Second || p.Timeout > 5*time.Minute ||
		p.InitialDelay < 0 || p.InitialDelay >= p.Timeout || p.DrainDelay < 0 || p.DrainDelay >= p.Timeout ||
		p.InitialDelay+p.Interval*time.Duration(p.SuccessThreshold-1) >= p.Timeout {
		return errors.New("invalid analysis timing or thresholds, allow enough time for consecutive observations within five minutes per phase")
	}
	// The observation that follows the drain must still start inside the
	// window. Otherwise a healthy release could only ever time out.
	if p.DrainDelay > 0 && p.DrainDelay+p.Interval >= p.Timeout {
		return errors.New("drainDelay plus one interval must be shorter than timeout")
	}
	if len(p.Triggers) < 1 || len(p.Triggers) > 8 {
		return errors.New("provide one to eight Prometheus checks")
	}
	seen := map[string]bool{}
	scoped := false
	for _, t := range p.Triggers {
		m := t.Metadata
		if !nameOK(t.Name) || seen[t.Name] || t.Type != "prometheus" || strings.TrimSpace(m.Query) == "" || len(m.Query) > 8192 {
			return errors.New("each Prometheus check needs a unique DNS label and a query up to 8192 bytes")
		}
		seen[t.Name] = true
		threshold, ok := number(m.Threshold)
		if !ok || len(m.Threshold) > 64 {
			return fmt.Errorf("%s needs a finite threshold", t.Name)
		}
		if m.Unit != "" && (m.Unit != "ratio" || threshold < 0 || threshold > 1) {
			return fmt.Errorf("%s may specify unit ratio with a threshold between zero and one", t.Name)
		}
		switch m.Operator {
		case "gt", "gte", "lt", "lte":
		default:
			return fmt.Errorf("%s needs operator gt, gte, lt or lte", t.Name)
		}
		expanded := expandQuery(m.Query, work{}, "")
		if strings.Contains(expanded, "{{") || strings.Contains(expanded, "}}") {
			return errors.New("unknown query variable")
		}
		scoped = scoped || candidateMatcher.MatchString(m.Query)
	}
	if !scoped {
		return errors.New(`at least one query must select the candidate, for example release="{{candidate}}"`)
	}
	return nil
}

func expandQuery(q string, item work, namespace string) string {
	// Substitutions are identifiers supplied by the hub or validated binding.
	// There is no general-purpose template language or access to environment.
	return strings.NewReplacer("{{candidate}}", item.Release, "{{revision}}", item.Revision,
		"{{cluster}}", item.Cluster, "{{application}}", item.Application, "{{namespace}}", namespace).Replace(q)
}

func number(s string) (float64, bool) {
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
}

func (m triggerMetadata) accepts(value float64) bool {
	target, ok := number(m.Threshold)
	if !ok {
		return false
	}
	switch m.Operator {
	case "gt":
		return value > target
	case "gte":
		return value >= target
	case "lt":
		return value < target
	case "lte":
		return value <= target
	}
	return false
}

type prometheusConfig struct {
	URL      string `yaml:"url"`
	TokenEnv string `yaml:"bearerTokenEnv"`
	token    string
	client   *http.Client
}

func (p *prometheusConfig) setup(c *controllerConfig, load bool) error {
	if p == nil {
		return nil
	}
	if !publicURL(p.URL, true) {
		return errors.New("prometheus.url must be HTTPS or loopback HTTP without credentials or query parameters")
	}
	if p.TokenEnv != "" {
		var err error
		p.token, err = readEnv(p.TokenEnv, load, 1)
		if err != nil {
			return err
		}
		if p.TokenEnv == c.TokenEnv || load && p.token == c.token {
			return errors.New("use a dedicated Prometheus credential")
		}
		for _, binding := range c.Applications {
			if binding.GitTokenEnv == p.TokenEnv || load && binding.gitToken == p.token {
				return errors.New("do not reuse Git credentials for Prometheus")
			}
		}
	}
	// Keep a small pool across the gaps while other services persist their
	// checks. Release it well before the shortest supported round interval.
	// The expected result is a single scalar or series per query.
	p.client = &http.Client{Timeout: 5 * time.Second, CheckRedirect: noRedirect, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true,
		MaxConnsPerHost: 8, MaxIdleConnsPerHost: 8, IdleConnTimeout: 100 * time.Millisecond,
		MaxResponseHeaderBytes: 32 << 10, DisableCompression: true,
	}}
	return nil
}

// Values and times are the only data we send to the hub. Never send arbitrary
// Prometheus response text, series labels, credentials, or the expanded query.
type observation struct {
	Value *float64 `json:"value,omitempty"`
	At    int64    `json:"at,omitempty"`
}

func (p *prometheusConfig) observe(ctx context.Context, item work, namespace string) []observation {
	out := make([]observation, len(item.Rollout.Triggers))
	var group errgroup.Group
	for i, t := range item.Rollout.Triggers {
		group.Go(func() error {
			out[i] = p.query(ctx, expandQuery(t.Metadata.Query, item, namespace))
			return nil
		})
	}
	_ = group.Wait()
	return out
}

func (p *prometheusConfig) query(ctx context.Context, q string) observation {
	body := url.Values{"query": {q}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(p.URL, "/")+"/api/v1/query", strings.NewReader(body))
	if err != nil {
		return observation{}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return observation{}
	}
	defer closeResource(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return observation{}
	}
	const limit = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) > limit {
		return observation{}
	}
	return parseObservation(raw)
}

func parseObservation(raw []byte) observation {
	var reply struct {
		Status   string   `json:"status"`
		Warnings []string `json:"warnings"`
		Error    string   `json:"error"`
		Data     struct {
			Type   string          `json:"resultType"`
			Result json.RawMessage `json:"result"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &reply) != nil || reply.Status != "success" || reply.Error != "" || len(reply.Warnings) > 0 {
		return observation{}
	}
	var sample []json.RawMessage
	switch reply.Data.Type {
	case "scalar":
		if json.Unmarshal(reply.Data.Result, &sample) != nil {
			return observation{}
		}
	case "vector":
		var series []struct {
			Value []json.RawMessage `json:"value"`
		}
		if json.Unmarshal(reply.Data.Result, &series) != nil || len(series) != 1 {
			return observation{}
		}
		sample = series[0].Value
	default:
		return observation{}
	}
	if len(sample) != 2 {
		return observation{}
	}
	var stamp float64
	var rawValue string
	if json.Unmarshal(sample[0], &stamp) != nil || stamp <= 0 || stamp >= 1e12 || json.Unmarshal(sample[1], &rawValue) != nil {
		return observation{}
	}
	v, ok := number(rawValue)
	if !ok {
		return observation{}
	}
	return observation{Value: &v, At: int64(stamp * 1000)}
}

// Reviews expose the decision rules without copying raw queries into the
// browser or making operators interpret internal duration units.
type gateRule struct {
	Name      string `json:"name"`
	Operator  string `json:"operator"`
	Threshold string `json:"threshold"`
	Unit      string `json:"unit,omitempty"`
}

type gateReview struct {
	Autoscaling  *scalePolicy `json:"autoscaling,omitempty"`
	Checks       []gateRule   `json:"checks"`
	Passes       int          `json:"passes"`
	Failures     int          `json:"failures"`
	Interval     string       `json:"interval"`
	InitialDelay string       `json:"initialDelay"`
	Timeout      string       `json:"timeout"`
	DrainDelay   string       `json:"drainDelay"`
}

func (p *rolloutPolicy) review() *gateReview {
	if p == nil {
		return nil
	}
	v := &gateReview{Autoscaling: p.Autoscaling, Passes: p.SuccessThreshold, Failures: p.FailureThreshold, Interval: p.Interval.String(),
		InitialDelay: p.InitialDelay.String(), Timeout: p.Timeout.String(), DrainDelay: p.DrainDelay.String()}
	for _, t := range p.Triggers {
		v.Checks = append(v.Checks, gateRule{t.Name, t.Metadata.Operator, t.Metadata.Threshold, t.Metadata.Unit})
	}
	return v
}
