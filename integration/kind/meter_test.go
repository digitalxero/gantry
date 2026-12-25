package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMeterMaintainsRateAcrossDelayedTicks(t *testing.T) {
	start := time.Unix(1798180000, 0)
	service := serviceLoad{last: start}
	require.Zero(t, service.due(start.Add(time.Second)))
	service.rate = 36
	for _, rate := range []int64{36, 72} {
		service.rate = rate
		var sent int64
		for _, ms := range []int{10, 70, 310, 312, 620, 783, 800, 900, 901, 945, 1000} {
			sent += service.due(start.Add(time.Duration(ms) * time.Millisecond))
		}
		assert.Equal(t, rate, sent)
		start = start.Add(time.Second)
	}
	assert.Zero(t, service.lost)
	assert.EqualValues(t, 72, service.due(start.Add(2*time.Second)))
	assert.EqualValues(t, 72, service.lost)
}
