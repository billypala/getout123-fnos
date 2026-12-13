package cloud

import (
	"context"
	"sync"
	"time"
)

// bucket 是最小实现的令牌桶（每秒 rate 个，最多攒 rate 个）。
type bucket struct {
	mu     sync.Mutex
	rate   float64
	cap    float64
	tokens float64
	last   time.Time
}

func newBucket(perSec float64) *bucket {
	return newBucketBurst(perSec, perSec)
}

// newBucketBurst 指定容量。capacity=1 时就是"严格匀速"：
// 每次都要等满 1/rate 秒才能拿下一个令牌，不会出现开头连发一串。
func newBucketBurst(perSec, capacity float64) *bucket {
	if capacity < 1 {
		capacity = 1
	}
	return &bucket{rate: perSec, cap: capacity, tokens: 1, last: time.Now()}
}

// Wait 阻塞到拿到一个令牌为止。
func (b *bucket) Wait(ctx context.Context) error {
	for {
		b.mu.Lock()
		now := time.Now()
		b.tokens += now.Sub(b.last).Seconds() * b.rate
		if b.tokens > b.cap {
			b.tokens = b.cap
		}
		b.last = now
		if b.tokens >= 1 {
			b.tokens--
			b.mu.Unlock()
			return nil
		}
		needSec := (1 - b.tokens) / b.rate
		b.mu.Unlock()
		if needSec < 0.02 {
			needSec = 0.02
		}
		t := time.NewTimer(time.Duration(needSec * float64(time.Second)))
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}
