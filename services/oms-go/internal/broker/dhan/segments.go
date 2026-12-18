// Package dhan implements the DhanHQ v2 integration: little-endian binary
// WebSocket market-feed parser, REST client, unsigned postback parsing and
// the live broker.Adapter.
//
// Wire formats here were verified line-by-line against the official DhanHQ
// Python SDK (marketfeed.py, _order.py, dhan_http.py). All wire prices are
// binary float32 and are converted to decimal at parse time via the shortest
// round-trip f32 representation; no binary float ever reaches the aggregator.
package dhan

// Exchange segment codes on the Dhan v2 wire (u8 in feed packets).
const (
	SegmentIndex        uint8 = 0 // IDX_I
	SegmentNSEEquities  uint8 = 1 // NSE_EQ
	SegmentNSEFNO       uint8 = 2 // NSE_FNO
	SegmentNSECurrency  uint8 = 3 // NSE_CURRENCY
	SegmentBSEEquities  uint8 = 4 // BSE_EQ
	SegmentMCXCommodity uint8 = 5 // MCX_COMM
	SegmentBSECurrency  uint8 = 7 // BSE_CURRENCY
	SegmentBSEFNO       uint8 = 8 // BSE_FNO
)

// SegmentName maps a wire segment code to its Dhan API name (used in
// subscription messages, which carry the name as a string).
func SegmentName(code uint8) string {
	switch code {
	case SegmentIndex:
		return "IDX_I"
	case SegmentNSEEquities:
		return "NSE_EQ"
	case SegmentNSEFNO:
		return "NSE_FNO"
	case SegmentNSECurrency:
		return "NSE_CURRENCY"
	case SegmentBSEEquities:
		return "BSE_EQ"
	case SegmentMCXCommodity:
		return "MCX_COMM"
	case SegmentBSECurrency:
		return "BSE_CURRENCY"
	case SegmentBSEFNO:
		return "BSE_FNO"
	default:
		return ""
	}
}

// Feed request codes (v2): subscribe/unsubscribe pairs and disconnect.
const (
	RequestCodeDisconnect   = 12
	RequestCodeSubscribeLTP = 15 // ticker feed
	RequestCodeUnsubLTP     = 16
	RequestCodeSubscribeQTE = 17 // quote feed
	RequestCodeUnsubQTE     = 18
	RequestCodeSubscribeFUT = 21 // full feed (quote + OI + depth)
	RequestCodeUnsubFUT     = 22
)

// Server disconnect codes carried by feed packet code 50 (u16 at offset 8).
const (
	DisconnectConnLimitExceeded = 805
	DisconnectSubscribeRequired = 806
	DisconnectTokenExpired      = 807
	DisconnectInvalidClientID   = 808
	DisconnectAuthFailed        = 809
)

// Postback order statuses (v2, unsigned JSON).
const (
	OrderStatusTransit    = "TRANSIT"
	OrderStatusPending    = "PENDING"
	OrderStatusRejected   = "REJECTED"
	OrderStatusCancelled  = "CANCELLED"
	OrderStatusTraded     = "TRADED"
	OrderStatusExpired    = "EXPIRED"
	OrderStatusPartTraded = "PART_TRADED"
)
