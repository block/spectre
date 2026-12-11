package proxy_test

import (
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/proxy"
)

func TestChildBudgetReservesFromBoth(t *testing.T) {
	parent := proxy.NewBudget(10)
	first, second := parent.Child(6), parent.Child(6)
	assert.True(t, first.Reserve(6))
	assert.False(t, first.Reserve(1), "child limit")
	assert.False(t, second.Reserve(5), "parent limit")
	assert.True(t, second.Reserve(4))
	first.Release(6)
	assert.True(t, second.Reserve(2))
	assert.True(t, parent.Reserve(4))
	assert.False(t, parent.Reserve(1))
}
