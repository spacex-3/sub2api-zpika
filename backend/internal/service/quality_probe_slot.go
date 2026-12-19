package service

import (
	"context"
	"errors"
	"time"
)

// The exclusive probe lease is separate from, and additional to, business slots.
// Its TTL outlives the hard probe deadline, including cancellation cleanup.
type qualityProbeLeaseCache interface {
	AcquireQualityProbeLease(context.Context, int64, string, time.Duration) (bool, error)
	ReleaseQualityProbeLease(context.Context, int64, string) error
}

func (s *ConcurrencyService) acquireQualityProbe(ctx context.Context, id int64, limit int, timeout time.Duration) (*AcquireResult, error) {
	if s == nil {
		return nil, errors.New("concurrency unavailable")
	}
	cache, ok := s.cache.(qualityProbeLeaseCache)
	if !ok {
		return nil, errors.New("probe lease unavailable")
	}
	owner := generateRequestID()
	acquired, err := cache.AcquireQualityProbeLease(ctx, id, owner, timeout+30*time.Second)
	if err != nil || !acquired {
		return &AcquireResult{Acquired: false}, err
	}
	releaseLease := func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = cache.ReleaseQualityProbeLease(cleanup, id, owner)
	}
	result, err := s.AcquireAccountSlot(ctx, id, limit)
	if err != nil || !result.Acquired {
		releaseLease()
		return result, err
	}
	releaseSlot := result.ReleaseFunc
	result.ReleaseFunc = func() { releaseSlot(); releaseLease() }
	return result, nil
}
