// Package egress implements the SEBI 8 OPS order egress rate limiter and the
// Adapter wrapper that routes every live place/modify/cancel through it.
//
// The token bucket lives in Redis so the 8 OPS ceiling is shared across all
// oms-go replicas for a given broker + exchange.
package egress

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"inditradeos/oms-go/internal/broker"
)

// MaxOpsPerSecond is the hard SEBI-aligned ceiling per broker/exchange. It is
// intentionally not configurable above 8.
const MaxOpsPerSecond = 8

// Limiter is a Redis-backed token bucket.
type Limiter struct {
	rdb          redis.Cmdable
	capacity     int64
	refillPerSec int64
	prefix       string
	poll         time.Duration
}

// Option customises Limiter.
type Option func(*Limiter)

// WithKeyPrefix changes the Redis key prefix (tests use unique prefixes).
func WithKeyPrefix(prefix string) Option {
	return func(l *Limiter) {
		if prefix != "" {
			l.prefix = prefix
		}
	}
}

// WithBucket overrides capacity/refill (clamped to MaxOpsPerSecond). It exists
// for tests and must never exceed the 8 OPS hard ceiling.
func WithBucket(capacity, refillPerSec int64) Option {
	return func(l *Limiter) {
		if capacity > 0 {
			if capacity > MaxOpsPerSecond {
				capacity = MaxOpsPerSecond
			}
			l.capacity = capacity
		}
		if refillPerSec > 0 {
			if refillPerSec > MaxOpsPerSecond {
				refillPerSec = MaxOpsPerSecond
			}
			l.refillPerSec = refillPerSec
		}
	}
}

func NewLimiter(rdb redis.Cmdable, opts ...Option) *Limiter {
	l := &Limiter{
		rdb:          rdb,
		capacity:     MaxOpsPerSecond,
		refillPerSec: MaxOpsPerSecond,
		prefix:       "oms:",
		poll:         20 * time.Millisecond,
	}
	for _, opt := range opts {
		opt(l)
	}
	return l
}

var tokenBucketScript = redis.NewScript(`
local key = KEYS[1]
local capacity = tonumber(ARGV[1])
local rate = tonumber(ARGV[2])
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000000 + tonumber(t[2])
local data = redis.call('HMGET', key, 'tokens', 'ts')
local tokens = tonumber(data[1])
local ts = tonumber(data[2])
if tokens == nil then
  tokens = capacity
  ts = now
end
local elapsed = now - ts
if elapsed < 0 then elapsed = 0 end
tokens = math.min(capacity, tokens + (elapsed / 1000000.0) * rate)
local allowed = 0
if tokens >= 1.0 then
  tokens = tokens - 1.0
  allowed = 1
end
if allowed == 1 then
  redis.call('HSET', key, 'tokens', tostring(tokens), 'ts', tostring(now))
  redis.call('PEXPIRE', key, 10000)
end
return allowed
`)

func (l *Limiter) key(scope string) string {
	return l.prefix + "egress:" + scope
}

// Acquire attempts to consume one token without waiting.
func (l *Limiter) Acquire(ctx context.Context, scope string) (bool, error) {
	if l == nil || l.rdb == nil {
		return false, errors.New("egress: limiter is not configured")
	}
	if scope == "" {
		return false, errors.New("egress: scope is required")
	}
	res, err := tokenBucketScript.Run(ctx, l.rdb, []string{l.key(scope)},
		l.capacity, l.refillPerSec).Int()
	if err != nil {
		return false, fmt.Errorf("egress: token bucket: %w", err)
	}
	return res == 1, nil
}

// Wait blocks until one token is available for scope or ctx is done.
func (l *Limiter) Wait(ctx context.Context, scope string) error {
	for {
		ok, err := l.Acquire(ctx, scope)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		timer := time.NewTimer(l.poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// Reset removes the bucket for a scope (useful in tests).
func (l *Limiter) Reset(ctx context.Context, scope string) error {
	if l == nil || l.rdb == nil {
		return nil
	}
	return l.rdb.Del(ctx, l.key(scope)).Err()
}

// Waiter is the subset used by AdapterWrapper.
type Waiter interface {
	Wait(ctx context.Context, scope string) error
}

// ExchangeResolver maps an instrument id to its canonical exchange code.
type ExchangeResolver func(ctx context.Context, instrumentID int64) (string, error)

// DBExchangeResolver resolves canonical exchanges from the instruments table.
func DBExchangeResolver(pool *pgxpool.Pool) ExchangeResolver {
	return func(ctx context.Context, instrumentID int64) (string, error) {
		if pool == nil {
			return "", errors.New("egress: nil pool for exchange resolution")
		}
		var exchange string
		err := pool.QueryRow(ctx, `SELECT exchange::text FROM instruments WHERE id = $1`, instrumentID).Scan(&exchange)
		if err != nil {
			return "", fmt.Errorf("egress: resolve exchange for instrument %d: %w", instrumentID, err)
		}
		return exchange, nil
	}
}

// AdapterWrapper wraps a live broker.Adapter so every PlaceOrder,
// ModifyOrder and CancelOrder call waits for a token in the bucket keyed by
// broker + canonical exchange.
type AdapterWrapper struct {
	inner      broker.Adapter
	waiter     Waiter
	exchangeOf ExchangeResolver
}

func NewAdapterWrapper(inner broker.Adapter, waiter Waiter, exchangeOf ExchangeResolver) *AdapterWrapper {
	return &AdapterWrapper{inner: inner, waiter: waiter, exchangeOf: exchangeOf}
}

var _ broker.Adapter = (*AdapterWrapper)(nil)

func (w *AdapterWrapper) Broker() broker.Broker { return w.inner.Broker() }

func (w *AdapterWrapper) wait(ctx context.Context, instrumentID int64) error {
	if w.waiter == nil {
		return errors.New("egress: wrapper has no limiter")
	}
	if w.exchangeOf == nil {
		return errors.New("egress: wrapper has no exchange resolver")
	}
	exchange, err := w.exchangeOf(ctx, instrumentID)
	if err != nil {
		return err
	}
	scope := string(w.inner.Broker()) + ":" + exchange
	return w.waiter.Wait(ctx, scope)
}

func (w *AdapterWrapper) PlaceOrder(ctx context.Context, req broker.PlaceOrderRequest) (broker.Order, error) {
	if err := w.wait(ctx, req.InstrumentID); err != nil {
		return broker.Order{}, err
	}
	return w.inner.PlaceOrder(ctx, req)
}

func (w *AdapterWrapper) ModifyOrder(ctx context.Context, req broker.ModifyOrderRequest) (broker.Order, error) {
	order, err := w.inner.GetOrder(ctx, req.AccountID, req.OrderID)
	if err != nil {
		return broker.Order{}, err
	}
	if err := w.wait(ctx, order.InstrumentID); err != nil {
		return broker.Order{}, err
	}
	return w.inner.ModifyOrder(ctx, req)
}

func (w *AdapterWrapper) CancelOrder(ctx context.Context, req broker.CancelOrderRequest) (broker.Order, error) {
	order, err := w.inner.GetOrder(ctx, req.AccountID, req.OrderID)
	if err != nil {
		return broker.Order{}, err
	}
	if err := w.wait(ctx, order.InstrumentID); err != nil {
		return broker.Order{}, err
	}
	return w.inner.CancelOrder(ctx, req)
}

func (w *AdapterWrapper) GetOrder(ctx context.Context, accountID, orderID uuid.UUID) (broker.Order, error) {
	return w.inner.GetOrder(ctx, accountID, orderID)
}

func (w *AdapterWrapper) GetFunds(ctx context.Context, accountID uuid.UUID) (broker.Funds, error) {
	return w.inner.GetFunds(ctx, accountID)
}

func (w *AdapterWrapper) GetPositions(ctx context.Context, accountID uuid.UUID, tradeDate time.Time) ([]broker.Position, error) {
	return w.inner.GetPositions(ctx, accountID, tradeDate)
}
