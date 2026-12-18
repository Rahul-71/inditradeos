package egress_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/egress"
)

type spyWaiter struct {
	scopes []string
	err    error
}

func (s *spyWaiter) Wait(_ context.Context, scope string) error {
	s.scopes = append(s.scopes, scope)
	return s.err
}

type spyAdapter struct {
	broker     broker.Broker
	placed     int
	modified   int
	cancelled  int
	orderInstr int64
}

func (s *spyAdapter) Broker() broker.Broker { return s.broker }
func (s *spyAdapter) PlaceOrder(context.Context, broker.PlaceOrderRequest) (broker.Order, error) {
	s.placed++
	return broker.Order{ID: uuid.New()}, nil
}
func (s *spyAdapter) ModifyOrder(context.Context, broker.ModifyOrderRequest) (broker.Order, error) {
	s.modified++
	return broker.Order{ID: uuid.New()}, nil
}
func (s *spyAdapter) CancelOrder(context.Context, broker.CancelOrderRequest) (broker.Order, error) {
	s.cancelled++
	return broker.Order{ID: uuid.New()}, nil
}
func (s *spyAdapter) GetOrder(context.Context, uuid.UUID, uuid.UUID) (broker.Order, error) {
	return broker.Order{InstrumentID: s.orderInstr}, nil
}
func (s *spyAdapter) GetFunds(context.Context, uuid.UUID) (broker.Funds, error) {
	return broker.Funds{}, nil
}
func (s *spyAdapter) GetPositions(context.Context, uuid.UUID, time.Time) ([]broker.Position, error) {
	return nil, nil
}

func TestAdapterWrapperAppliesLimiterPerBrokerExchange(t *testing.T) {
	inner := &spyAdapter{broker: broker.BrokerZerodha, orderInstr: 77}
	waiter := &spyWaiter{}
	wrapper := egress.NewAdapterWrapper(inner, waiter, func(_ context.Context, instrumentID int64) (string, error) {
		if instrumentID == 77 {
			return "NFO", nil
		}
		return "NSE", nil
	})
	ctx := context.Background()
	if _, err := wrapper.PlaceOrder(ctx, broker.PlaceOrderRequest{InstrumentID: 77}); err != nil {
		t.Fatalf("PlaceOrder: %v", err)
	}
	if _, err := wrapper.ModifyOrder(ctx, broker.ModifyOrderRequest{OrderID: uuid.New()}); err != nil {
		t.Fatalf("ModifyOrder: %v", err)
	}
	if _, err := wrapper.CancelOrder(ctx, broker.CancelOrderRequest{OrderID: uuid.New()}); err != nil {
		t.Fatalf("CancelOrder: %v", err)
	}
	if inner.placed != 1 || inner.modified != 1 || inner.cancelled != 1 {
		t.Fatalf("inner calls = %+v", inner)
	}
	want := []string{"ZERODHA:NFO", "ZERODHA:NFO", "ZERODHA:NFO"}
	if len(waiter.scopes) != 3 {
		t.Fatalf("scopes = %v", waiter.scopes)
	}
	for i := range want {
		if waiter.scopes[i] != want[i] {
			t.Fatalf("scope %d = %s, want %s", i, waiter.scopes[i], want[i])
		}
	}
}

func TestAdapterWrapperNeverCallsInnerWhenLimiterFails(t *testing.T) {
	inner := &spyAdapter{broker: broker.BrokerDhan, orderInstr: 5}
	waiter := &spyWaiter{err: context.DeadlineExceeded}
	wrapper := egress.NewAdapterWrapper(inner, waiter, func(context.Context, int64) (string, error) {
		return "NSE", nil
	})
	if _, err := wrapper.PlaceOrder(context.Background(), broker.PlaceOrderRequest{InstrumentID: 5}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("PlaceOrder err = %v", err)
	}
	if inner.placed != 0 {
		t.Fatalf("inner placed despite limiter failure")
	}

	// Exchange resolution errors also block dispatch.
	wrapper2 := egress.NewAdapterWrapper(inner, &spyWaiter{}, func(context.Context, int64) (string, error) {
		return "", errors.New("no such instrument")
	})
	if _, err := wrapper2.PlaceOrder(context.Background(), broker.PlaceOrderRequest{InstrumentID: 5}); err == nil {
		t.Fatal("expected resolver error")
	}
	if inner.placed != 0 {
		t.Fatalf("inner placed despite resolver failure")
	}
}
