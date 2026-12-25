package selector_test

import (
	"os"
	"strings"
	"testing"

	"gantry/internal/selector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTargeting(t *testing.T) {
	input := []byte("selector:\n  environment: [dev, qa, dev]\n  cluster_type: worker")
	q, err := selector.New().WithYAML(input).Build()
	require.NoError(t, err)
	rules := q.Requirements()
	assert.Equal(t, []string{"dev", "qa"}, rules["environment"])
	rules["environment"][0] = "prod"
	for _, env := range []string{"dev", "qa"} {
		assert.True(t, q.Matches(map[string]string{"environment": env, "cluster_type": "worker"}))
	}
	assert.False(t, q.Matches(map[string]string{"environment": "prod", "cluster_type": "worker"}))
	assert.False(t, q.Matches(map[string]string{"environment": "dev"}))
}

func TestShipping(t *testing.T) {
	b, err := os.ReadFile("../../examples/shipping/tracking-targets.yaml")
	require.NoError(t, err)
	q, err := selector.New().WithYAML(b).Build()
	require.NoError(t, err)
	raw := map[string]string{"cluster_type": "worker", "environment": "lab-v2-standard"}
	suffixes := []string{"-standard", "-v2"}
	labels, err := selector.Labels("dev-1", raw, suffixes)
	require.NoError(t, err)
	assert.Equal(t, "lab-v2-standard", labels["environment"])
	assert.Equal(t, "dev-1", labels["cluster"])
	assert.True(t, q.Matches(labels))
	raw["project"] = "sandbox"
	labels, err = selector.Labels("dev-1", raw, suffixes)
	require.NoError(t, err)
	assert.False(t, q.Matches(labels))
	raw["cluster"] = "dev-2"
	_, err = selector.Labels("dev-1", raw, nil)
	require.Error(t, err)
}

func TestMalformedSelectorsNeverSelectTheFleet(t *testing.T) {
	for _, s := range []string{"", "{}", "team: shipping", "selector: {}", "selector: {x: []}", "selector: {x: null}", "selector: {x: 1}", "selector: {x: true}", "selector: {x: ''}", "selector: {x: [dev, {}]}", "selector: {x: dev, x: prod}", "selector: {x: &x dev, y: *x}", "selector: {x: dev}\n---\n", "selector: {x: dev}\nother: true", "selector: {x: dev}\n---\nfoo: [", "selector: {x: " + strings.Repeat("a", 65537) + "}"} {
		q, err := selector.New().WithYAML([]byte(s)).Build()
		require.Error(t, err)
		assert.Nil(t, q)
	}
}
