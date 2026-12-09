package repository

import (
	"context"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

var releaseQualityProbeLease = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
 return redis.call('DEL', KEYS[1])
end
return 0
`)

func (c *concurrencyCache) AcquireQualityProbeLease(ctx context.Context, id int64, owner string, ttl time.Duration) (bool, error) {
	return c.rdb.SetNX(ctx, "quality_probe:account:"+strconv.FormatInt(id, 10), owner, ttl).Result()
}
func (c *concurrencyCache) ReleaseQualityProbeLease(ctx context.Context, id int64, owner string) error {
	return releaseQualityProbeLease.Run(ctx, c.rdb, []string{"quality_probe:account:" + strconv.FormatInt(id, 10)}, owner).Err()
}
