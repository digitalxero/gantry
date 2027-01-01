package gantry_test

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRolloutConfiguration(t *testing.T) {
	hub, err := os.ReadFile("../../examples/rollout/hub.yaml")
	require.NoError(t, err)
	controller, err := os.ReadFile("../../examples/rollout/controller.yaml")
	require.NoError(t, err)
	for _, valid := range []string{string(hub), strings.Replace(string(hub), "strategy: ab", "strategy: blueGreen", 1), string(controller)} {
		app, err := build(t, "check", valid)
		require.NoError(t, err)
		assert.NoError(t, app.Run(t.Context()))
	}
	for _, tc := range []struct{ from, to string }{
		{"strategy: ab", "strategy: gradual"},
		{"timeout: 4m", "timeout: 20s"},
		{"interval: 15s", "interval: -1s"},
		// No observation could start between the drain and the deadline.
		{"drainDelay: 2m30s", "drainDelay: 3m50s"},
		{"successThreshold: 3", "successThreshold: 50"},
		{"failureThreshold: 2", "failureThreshold: -1"},
		{"{{candidate}}", "{{unknown}}"},
		{"{{candidate}}", "constant"},
		{"name: requests", "name: http-errors"},
		{"type: prometheus", "type: file"},
		{"operator: lte", "operator: min"},
		{"unit: ratio", "unit: milliseconds"},
		{`threshold: "0.01"`, `threshold: "10"`},
		{`threshold: "0.01"`, `threshold: "NaN"`},
		{`threshold: "200"`, `threshold: "+Inf"`},
		{"https://metrics.example.org", "http://metrics.example.org"},
		{"https://metrics.example.org", "https://token@metrics.example.org"},
		{"https://metrics.example.org", "https://metrics.example.org?data=true"},
		{"GANTRY_PROMETHEUS_TOKEN", "GANTRY_DEV_0"},
		{"kind: Controller", "kind: Controller\nrenderWorkers: 65"},
		{"kind: Controller", "kind: Controller\nkubernetesQPS: -1"},
		{"kind: Controller", "kind: Controller\nkubernetesBurst: -1"},
	} {
		t.Run(tc.to, func(t *testing.T) {
			config := string(hub)
			if !strings.Contains(config, tc.from) {
				config = string(controller)
			}
			require.Contains(t, config, tc.from)
			_, err := build(t, "check", strings.ReplaceAll(config, tc.from, tc.to))
			assert.Error(t, err)
		})
	}
}

func TestAutoscaledRolloutConfiguration(t *testing.T) {
	hub, err := os.ReadFile("../../examples/rollout/hub.yaml")
	require.NoError(t, err)
	agent, err := os.ReadFile("../../examples/rollout/controller.yaml")
	require.NoError(t, err)
	policy := func(strategy, scaling string) string {
		return strings.Replace(string(hub), "strategy: ab", "strategy: "+strategy+"\n      autoscaling: {"+scaling+"}", 1)
	}
	binding := strings.Replace(string(agent), "chart: chart", "chart: chart\n    scaleTarget: parcel", 1)
	for _, config := range []string{binding, policy("ab", "maxReplicas: 12, previewPercent: 25"), policy("blueGreen", "maxReplicas: 12")} {
		app, err := build(t, "check", config)
		require.NoError(t, err)
		require.NoError(t, app.Run(t.Context()))
	}
	for _, config := range []string{
		policy("ab", "maxReplicas: 12"), policy("ab", "maxReplicas: 12, previewPercent: 100"),
		policy("blueGreen", "maxReplicas: 12, previewPercent: 25"), policy("blueGreen", "maxReplicas: 100001"),
		policy("blueGreen", "maxReplicas: 0"), policy("ab", "previewPercent: 5"),
		strings.Replace(binding, "scaleTarget: parcel", "scaleTarget: shipping/parcel", 1),
		strings.Replace(binding, "prometheus:\n  url: https://metrics.example.org\n  bearerTokenEnv: GANTRY_PROMETHEUS_TOKEN\n", "", 1),
		binding + strings.Replace(binding[strings.Index(binding, "  parcel:"):], "  parcel:", "  another:", 1),
	} {
		_, err = build(t, "check", config)
		assert.Error(t, err)
	}
}
