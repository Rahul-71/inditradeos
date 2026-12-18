package broker

// ValidatePlaceRequest normalises defaults on req (validity, source) and
// validates the broker-neutral order shape. It is the shared entry point used
// by the live broker adapters so PAPER and LIVE routes enforce identical
// rules before any persistence or broker REST call.
//
// It does NOT check instrument-level constraints (lot size, tick alignment,
// account state); those are enforced by the individual adapters.
func ValidatePlaceRequest(req *PlaceOrderRequest) error {
	return normalizeAndValidatePlaceRequest(req)
}
