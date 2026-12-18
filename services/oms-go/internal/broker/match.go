package broker

import (
	"fmt"

	"github.com/shopspring/decimal"
)

// MatchInput is the pure input to paper matching for one order against one
// last-traded price.
type MatchInput struct {
	Side            Side
	OrderType       OrderType
	Price           *decimal.Decimal // LIMIT/SL limit price
	TriggerPrice    *decimal.Decimal // SL/SL-M trigger
	ProtectionPrice *decimal.Decimal // optional MPP cap for MARKET/SL-M
	Triggered       bool
	Quote           decimal.Decimal
	TickSize        decimal.Decimal
	SlippageBps     decimal.Decimal
}

// MatchDecision is the deterministic matching outcome for one quote:
// whether a stop has been triggered and whether the order fills at Price.
type MatchDecision struct {
	Triggered bool
	Filled    bool
	Price     decimal.Decimal
}

// EvaluateOrder applies PaperBroker matching rules:
//
//   - MARKET and triggered SL-M execute at last price moved adversely by
//     SlippageBps, rounded to the tick (up for BUY, down for SELL). If a
//     ProtectionPrice is present it acts as a hard limit: BUY does not fill
//     above it, SELL does not fill below it, and fills are capped/floored there.
//   - LIMIT fills when quote <= limit (BUY) or quote >= limit (SELL), at the
//     quote rounded favorably to tick (price improvement allowed).
//   - SL/SL-M trigger when quote >= trigger (BUY) or quote <= trigger (SELL).
//     A triggered SL then behaves as a limit order at Price; a triggered SL-M
//     behaves as a protected/unprotected market order. Triggered state is
//     returned so callers can persist it across ticks.
func EvaluateOrder(in MatchInput) (MatchDecision, error) {
	if in.Side != SideBuy && in.Side != SideSell {
		return MatchDecision{}, fmt.Errorf("%w: invalid side %q", ErrInvalidOrder, in.Side)
	}
	if !in.Quote.IsPositive() {
		return MatchDecision{}, fmt.Errorf("%w: quote must be positive", ErrNoQuote)
	}
	if !in.TickSize.IsPositive() {
		return MatchDecision{}, fmt.Errorf("%w: tick size must be positive", ErrInvalidOrder)
	}
	if in.SlippageBps.IsNegative() || in.SlippageBps.GreaterThanOrEqual(decimal.NewFromInt(10000)) {
		return MatchDecision{}, fmt.Errorf("%w: slippage must be in [0, 10000) bps", ErrInvalidOrder)
	}

	out := MatchDecision{Triggered: in.Triggered}

	switch in.OrderType {
	case OrderTypeMarket:
		return matchMarket(in, out)
	case OrderTypeLimit:
		if in.Price == nil {
			return MatchDecision{}, fmt.Errorf("%w: LIMIT requires price", ErrInvalidOrder)
		}
		return matchLimit(in, out)
	case OrderTypeSL, OrderTypeSLM:
		if in.TriggerPrice == nil {
			return MatchDecision{}, fmt.Errorf("%w: %s requires trigger price", ErrInvalidOrder, in.OrderType)
		}
		if !out.Triggered {
			buyTriggered := in.Side == SideBuy && in.Quote.GreaterThanOrEqual(*in.TriggerPrice)
			sellTriggered := in.Side == SideSell && in.Quote.LessThanOrEqual(*in.TriggerPrice)
			out.Triggered = buyTriggered || sellTriggered
		}
		if !out.Triggered {
			return out, nil
		}
		if in.OrderType == OrderTypeSLM {
			return matchMarket(in, out)
		}
		if in.Price == nil {
			return MatchDecision{}, fmt.Errorf("%w: SL requires limit price", ErrInvalidOrder)
		}
		return matchLimit(in, out)
	default:
		return MatchDecision{}, fmt.Errorf("%w: unsupported order type %q", ErrInvalidOrder, in.OrderType)
	}
}

func matchMarket(in MatchInput, out MatchDecision) (MatchDecision, error) {
	rate := in.SlippageBps.Div(decimal.NewFromInt(10000))
	var slipped decimal.Decimal
	if in.Side == SideBuy {
		slipped = in.Quote.Mul(decimal.NewFromInt(1).Add(rate))
		slipped = roundToTick(slipped, in.TickSize, true) // adverse: round up
	} else {
		slipped = in.Quote.Mul(decimal.NewFromInt(1).Sub(rate))
		slipped = roundToTick(slipped, in.TickSize, false) // adverse: round down
	}
	if !slipped.IsPositive() {
		return out, nil
	}

	price := slipped
	if in.ProtectionPrice != nil {
		protection := *in.ProtectionPrice
		if in.Side == SideBuy {
			if in.Quote.GreaterThan(protection) {
				return out, nil
			}
			if price.GreaterThan(protection) {
				price = protection
			}
		} else {
			if in.Quote.LessThan(protection) {
				return out, nil
			}
			if price.LessThan(protection) {
				price = protection
			}
		}
	}
	if !price.IsPositive() {
		return out, nil
	}
	out.Filled = true
	out.Price = price
	return out, nil
}

func matchLimit(in MatchInput, out MatchDecision) (MatchDecision, error) {
	limit := *in.Price
	if in.Side == SideBuy {
		if in.Quote.GreaterThan(limit) {
			return out, nil
		}
		exec := roundToTick(in.Quote, in.TickSize, false) // favorable/at quote
		if exec.GreaterThan(limit) {
			exec = limit
		}
		if !exec.IsPositive() {
			return out, nil
		}
		out.Filled = true
		out.Price = exec
		return out, nil
	}
	if in.Quote.LessThan(limit) {
		return out, nil
	}
	exec := roundToTick(in.Quote, in.TickSize, true)
	if exec.LessThan(limit) {
		exec = limit
	}
	if !exec.IsPositive() {
		return out, nil
	}
	out.Filled = true
	out.Price = exec
	return out, nil
}

func roundToTick(price, tick decimal.Decimal, up bool) decimal.Decimal {
	steps := price.Div(tick)
	if up {
		steps = steps.Ceil()
	} else {
		steps = steps.Floor()
	}
	return steps.Mul(tick).Round(4)
}

func isTickAligned(price, tick decimal.Decimal) bool {
	if !price.IsPositive() || !tick.IsPositive() {
		return false
	}
	return price.Div(tick).Equal(price.Div(tick).Truncate(0))
}
