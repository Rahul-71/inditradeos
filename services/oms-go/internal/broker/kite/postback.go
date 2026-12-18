package kite

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/shopspring/decimal"
)

// Kite postback statuses (verified against the v3 order postback docs).
const (
	PostbackStatusComplete  = "COMPLETE"
	PostbackStatusCancelled = "CANCELLED"
	PostbackStatusRejected  = "REJECTED"
	PostbackStatusUpdate    = "UPDATE"
)

// ErrChecksumMismatch is returned when a postback checksum fails verification.
var ErrChecksumMismatch = errors.New("kite: postback checksum mismatch")

// Postback is the order-update payload Zerodha POSTs to the configured
// webhook URL. The payload itself is unsigned JSON; authenticity comes from
// the checksum field, which must be SHA-256(order_id + order_timestamp +
// api_secret) in hex.
type Postback struct {
	OrderID           string          `json:"order_id"`
	Status            string          `json:"status"`
	StatusMessage     string          `json:"status_message"`
	Tradingsymbol     string          `json:"tradingsymbol"`
	InstrumentToken   int64           `json:"instrument_token"`
	Exchange          string          `json:"exchange"`
	OrderType         string          `json:"order_type"`
	TransactionType   string          `json:"transaction_type"`
	Validity          string          `json:"validity"`
	Product           string          `json:"product"`
	AveragePrice      decimal.Decimal `json:"average_price"`
	Price             decimal.Decimal `json:"price"`
	TriggerPrice      decimal.Decimal `json:"trigger_price"`
	Quantity          int32           `json:"quantity"`
	FilledQuantity    int32           `json:"filled_quantity"`
	PendingQuantity   int32           `json:"pending_quantity"`
	CancelledQuantity int32           `json:"cancelled_quantity"`
	OrderTimestamp    string          `json:"order_timestamp"`
	Checksum          string          `json:"checksum"`
	Meta              string          `json:"meta"`
}

// ComputeChecksum returns the hex SHA-256 of orderID+orderTimestamp+apiSecret,
// matching Kite's postback checksum algorithm.
func ComputeChecksum(apiSecret, orderID, orderTimestamp string) string {
	sum := sha256.Sum256([]byte(orderID + orderTimestamp + apiSecret))
	return hex.EncodeToString(sum[:])
}

// ParsePostback decodes a raw postback body without verifying it.
func ParsePostback(body []byte) (*Postback, error) {
	var p Postback
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("kite: decode postback: %w", err)
	}
	if p.OrderID == "" {
		return nil, errors.New("kite: postback missing order_id")
	}
	return &p, nil
}

// VerifyPostback decodes and verifies a raw postback body in one step. The
// checksum comparison is constant-time.
func VerifyPostback(body []byte, apiSecret string) (*Postback, error) {
	p, err := ParsePostback(body)
	if err != nil {
		return nil, err
	}
	if p.Checksum == "" {
		return nil, fmt.Errorf("%w: empty checksum", ErrChecksumMismatch)
	}
	expected := ComputeChecksum(apiSecret, p.OrderID, p.OrderTimestamp)
	if subtle.ConstantTimeCompare([]byte(expected), []byte(strings.ToLower(p.Checksum))) != 1 {
		return nil, ErrChecksumMismatch
	}
	return p, nil
}
