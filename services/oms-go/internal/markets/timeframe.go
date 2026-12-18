package markets

import (
	"errors"
	"fmt"
	"time"
)

// Timeframe values match the candle_timeframe PostgreSQL enum (lowercase).
type Timeframe string

const (
	TF1m  Timeframe = "1m"
	TF3m  Timeframe = "3m"
	TF5m  Timeframe = "5m"
	TF15m Timeframe = "15m"
	TF1h  Timeframe = "1h"
	TF1d  Timeframe = "1d"
)

// AllTimeframes is the full supported set, in ascending duration order.
var AllTimeframes = []Timeframe{TF1m, TF3m, TF5m, TF15m, TF1h, TF1d}

var (
	ErrInvalidTimeframe = errors.New("markets: invalid timeframe")
	ErrOutsideSession   = errors.New("markets: tick outside trading session")
)

// ist is India Standard Time, fixed UTC+05:30 (no DST).
var ist = time.FixedZone("IST", 5*60*60+30*60)

// ValidateTimeframe reports whether tf is a supported candle timeframe.
func ValidateTimeframe(tf Timeframe) error {
	_, err := timeframeDuration(tf)
	return err
}

func timeframeDuration(tf Timeframe) (time.Duration, error) {
	switch tf {
	case TF1m:
		return time.Minute, nil
	case TF3m:
		return 3 * time.Minute, nil
	case TF5m:
		return 5 * time.Minute, nil
	case TF15m:
		return 15 * time.Minute, nil
	case TF1h:
		return time.Hour, nil
	case TF1d:
		return 0, nil // session-length bucket, special-cased
	default:
		return 0, fmt.Errorf("%w: %q", ErrInvalidTimeframe, string(tf))
	}
}

// sessionDay returns the IST calendar day containing t plus that day's
// [09:15:00, 15:30:00] session bounds, all in IST.
func sessionDay(t time.Time) (dayOpen, dayClose time.Time) {
	y, m, d := t.In(ist).Date()
	return time.Date(y, m, d, 9, 15, 0, 0, ist),
		time.Date(y, m, d, 15, 30, 0, 0, ist)
}

// BucketStart returns the start of the candle bucket containing t for tf.
//
// Intraday buckets are anchored to the 09:15:00 IST session open, not to UTC
// or wall-clock hours: 1m buckets are [09:15,09:16), [09:16,09:17), ...; 1h
// buckets are [09:15,10:15), [10:15,11:15), ... with the final 1h bucket
// [15:15,15:30) shortened by the session close. A tick exactly at 15:30:00
// IST joins the session's last bucket. Daily buckets start at 09:15:00 IST of
// the trading day. Ticks outside [09:15:00, 15:30:00] IST yield
// ErrOutsideSession.
func BucketStart(tf Timeframe, t time.Time) (time.Time, error) {
	dur, err := timeframeDuration(tf)
	if err != nil {
		return time.Time{}, err
	}
	in := t.In(ist)
	dayOpen, dayClose := sessionDay(in)
	if in.Before(dayOpen) || in.After(dayClose) {
		return time.Time{}, fmt.Errorf("%w: %s", ErrOutsideSession, t)
	}
	if tf == TF1d {
		return dayOpen, nil
	}
	elapsed := in.Sub(dayOpen)
	if in.Equal(dayClose) {
		// Map the closing tick onto the last bucket of the session.
		elapsed = dayClose.Sub(dayOpen) - 1
	}
	n := int(elapsed / dur)
	return dayOpen.Add(time.Duration(n) * dur), nil
}

// BucketEnd returns the effective end of the bucket starting at start for tf:
// start plus the timeframe duration, capped at the session close of the
// bucket's IST day. For 1d this is 15:30:00 IST of the bucket's day.
func BucketEnd(tf Timeframe, start time.Time) (time.Time, error) {
	if _, err := timeframeDuration(tf); err != nil {
		return time.Time{}, err
	}
	_, dayClose := sessionDay(start)
	if tf == TF1d {
		return dayClose, nil
	}
	dur, _ := timeframeDuration(tf)
	end := start.Add(dur)
	if end.After(dayClose) {
		return dayClose, nil
	}
	return end, nil
}
