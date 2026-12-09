//go:build unit

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestQualityProbeLeaseOwnership(t *testing.T) {
	server := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer rdb.Close()
	a := NewConcurrencyCache(rdb, 15, 60).(*concurrencyCache)
	b := NewConcurrencyCache(rdb, 15, 60).(*concurrencyCache)
	ctx := context.Background()
	ok, err := a.AcquireQualityProbeLease(ctx, 42, "first", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = b.AcquireQualityProbeLease(ctx, 42, "second", time.Minute)
	require.NoError(t, err)
	require.False(t, ok)
	require.NoError(t, b.ReleaseQualityProbeLease(ctx, 42, "second"))
	require.True(t, server.Exists("quality_probe:account:42"))
	server.FastForward(time.Minute)
	ok, err = b.AcquireQualityProbeLease(ctx, 42, "second", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, a.ReleaseQualityProbeLease(ctx, 42, "first"))
	require.True(t, server.Exists("quality_probe:account:42"))
	require.NoError(t, b.ReleaseQualityProbeLease(ctx, 42, "second"))
	require.False(t, server.Exists("quality_probe:account:42"))
}
