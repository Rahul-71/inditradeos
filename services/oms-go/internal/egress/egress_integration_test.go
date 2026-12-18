package egress_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/egress"
)

func testRedis(t *testing.T) *redis.Client {
	t.Helper()
	addr := strings.TrimSpace(os.Getenv("OMS_TEST_REDIS_ADDR"))
	if addr == "" {
		t.Skip("set OMS_TEST_REDIS_ADDR to run Redis integration tests")
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		client.Close()
		t.Fatalf("ping redis: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestLimiterCapsAtEightOpsPerSecondPerScope(t *testing.T) {
	rdb := testRedis(t)
	ctx := context.Background()
	prefix := "test:" + uuid.NewString() + ":"
	limiter := egress.NewLimiter(rdb, egress.WithKeyPrefix(prefix))
	scope := "ZERODHA:NSE"

	for i := 0; i < egress.MaxOpsPerSecond; i++ {
		ok, err := limiter.Acquire(ctx, scope)
		if err != nil {
			t.Fatalf("Acquire %d: %v", i, err)
		}
		if !ok {
			t.Fatalf("Acquire %d denied within burst capacity", i)
		}
	}
	// 9th immediate call must be throttled.
	if ok, err := limiter.Acquire(ctx, scope); err != nil || ok {
		t.Fatalf("9th Acquire = %v, %v; want false, nil", ok, err)
	}
	// A different scope has an independent bucket.
	if ok, err := limiter.Acquire(ctx, "DHAN:NSE"); err != nil || !ok {
		t.Fatalf("other scope Acquire = %v, %v", ok, err)
	}
	// Waiting for the next token takes roughly 1/8s at 8 OPS.
	start := time.Now()
	if err := limiter.Wait(ctx, scope); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed < 70*time.Millisecond {
		t.Fatalf("Wait returned after %s; token bucket refilled too fast", elapsed)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("Wait took too long: %s", elapsed)
	}

	// WithBucket cannot raise the hard ceiling above 8.
	clamped := egress.NewLimiter(rdb, egress.WithKeyPrefix(prefix), egress.WithBucket(100, 100))
	scope2 := "DHAN:BSE"
	allowed := 0
	for i := 0; i < 12; i++ {
		ok, err := clamped.Acquire(ctx, scope2)
		if err != nil {
			t.Fatalf("clamped Acquire: %v", err)
		}
		if ok {
			allowed++
		}
	}
	if allowed != 8 {
		t.Fatalf("clamped bucket allowed %d immediate ops, want 8", allowed)
	}

	// Reset clears the bucket.
	if err := limiter.Reset(ctx, scope); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if ok, err := limiter.Acquire(ctx, scope); err != nil || !ok {
		t.Fatalf("Acquire after Reset = %v, %v", ok, err)
	}
}

func TestAdapterWrapperThrottlesNinthCallViaRedis(t *testing.T) {
	rdb := testRedis(t)
	prefix := "test:" + uuid.NewString() + ":"
	limiter := egress.NewLimiter(rdb, egress.WithKeyPrefix(prefix))
	inner := &spyAdapter{broker: broker.BrokerZerodha, orderInstr: 1}
	wrapper := egress.NewAdapterWrapper(inner, limiter, func(context.Context, int64) (string, error) {
		return "NSE", nil
	})
	ctx := context.Background()
	for i := 0; i < 8; i++ {
		if _, err := wrapper.PlaceOrder(ctx, broker.PlaceOrderRequest{InstrumentID: 1}); err != nil {
			t.Fatalf("place %d: %v", i, err)
		}
	}
	// The ninth call must not reach the adapter while the bucket is empty.
	shortCtx, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := wrapper.PlaceOrder(shortCtx, broker.PlaceOrderRequest{InstrumentID: 1}); err == nil {
		t.Fatal("ninth place should be throttled")
	}
	if time.Since(start) < 15*time.Millisecond {
		t.Fatalf("ninth place failed without waiting for a token: %s", time.Since(start))
	}
	if inner.placed != 8 {
		t.Fatalf("adapter placed %d orders, want 8", inner.placed)
	}
}
