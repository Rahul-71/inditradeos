// Package reconcile resolves live order state against the broker REST
// orderbooks (Kite Connect v3 / DhanHQ v2) and posts every newly confirmed
// fill through the unified accounting processor.
//
// It runs both as a background loop (PENDING_SUBMIT / OPEN / PARTIALLY_FILLED
// live orders) and on demand after a broker postback. Postback bodies are
// never trusted as the source of truth for terminal state: Kite checksums are
// verified and then the REST orderbook is read; Dhan postbacks are unsigned,
// so only an allowlisted source plus a REST corroboration is accepted.
package reconcile

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/accounting"
	"inditradeos/oms-go/internal/audit"
	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/broker/dhan"
	"inditradeos/oms-go/internal/broker/kite"
	"inditradeos/oms-go/internal/broker/live"
	"inditradeos/oms-go/internal/instruments"
	"inditradeos/oms-go/internal/vault"
)

// ErrNotFound signals the broker has no record of the order (yet).
var ErrNotFound = errors.New("reconcile: broker order not found")

// BrokerOrderState is the canonical snapshot read from a broker REST API.
type BrokerOrderState struct {
	BrokerOrderID string
	ClientOrderID string
	Status        broker.OrderStatus
	FilledQty     int64
	AvgPrice      *decimal.Decimal
	RejectReason  string
	Terminal      bool
}

// Lookup fetches the authoritative broker state for one local order.
type Lookup interface {
	FetchOrder(ctx context.Context, accountID uuid.UUID, brokerName broker.Broker, brokerOrderID, clientOrderID string) (BrokerOrderState, error)
}

// RESTLookup implements Lookup with the Kite and Dhan REST clients, decrypting
// broker credentials through live.Loader (vault AAD-bound).
type RESTLookup struct {
	Pool        *pgxpool.Pool
	Vault       *vault.Vault
	Loader      *live.Loader
	KiteOptions []kite.Option
	DhanOptions []dhan.Option
}

func NewRESTLookup(pool *pgxpool.Pool, v *vault.Vault, opts ...func(*RESTLookup)) *RESTLookup {
	l := &RESTLookup{Pool: pool, Vault: v, Loader: &live.Loader{Pool: pool, Vault: v}}
	for _, opt := range opts {
		opt(l)
	}
	return l
}

func (l *RESTLookup) loader() *live.Loader {
	if l.Loader != nil {
		return l.Loader
	}
	return &live.Loader{Pool: l.Pool, Vault: l.Vault}
}

// FetchOrder reads the broker orderbook entry for the order.
func (l *RESTLookup) FetchOrder(ctx context.Context, accountID uuid.UUID, brokerName broker.Broker,
	brokerOrderID, clientOrderID string) (BrokerOrderState, error) {
	if l == nil || l.Pool == nil {
		return BrokerOrderState{}, errors.New("reconcile: lookup is not configured")
	}
	ld := l.loader()
	acct, err := ld.LoadAccount(ctx, l.Pool, accountID, string(brokerName))
	if err != nil {
		return BrokerOrderState{}, err
	}
	creds, err := ld.LoadCredentials(ctx, l.Pool, acct)
	if err != nil {
		return BrokerOrderState{}, err
	}
	switch brokerName {
	case broker.BrokerZerodha:
		client := kite.NewClient(creds.APIKey, creds.AccessToken, l.KiteOptions...)
		var ko kite.Order
		if strings.TrimSpace(brokerOrderID) != "" {
			ko, err = client.GetOrder(ctx, brokerOrderID)
			if err != nil {
				return BrokerOrderState{}, mapBrokerError("kite", err)
			}
		} else {
			orders, listErr := client.GetOrders(ctx)
			if listErr != nil {
				return BrokerOrderState{}, mapBrokerError("kite", listErr)
			}
			tag := kite.KiteTag(clientOrderID)
			found := false
			for _, candidate := range orders {
				if tag != "" && candidate.Tag == tag {
					ko = candidate
					found = true
					break
				}
			}
			if !found {
				return BrokerOrderState{}, fmt.Errorf("%w: kite order tagged %q for client order %q", ErrNotFound, tag, clientOrderID)
			}
		}
		status := kite.MapKiteStatus(ko.Status, ko.FilledQuantity, ko.Quantity)
		state := BrokerOrderState{
			BrokerOrderID: ko.OrderID,
			Status:        status,
			FilledQty:     int64(ko.FilledQuantity),
			RejectReason:  strings.TrimSpace(ko.StatusMessage),
			Terminal:      isTerminal(status),
		}
		if ko.AveragePrice.IsPositive() {
			avg := ko.AveragePrice.Round(4)
			state.AvgPrice = &avg
		}
		return state, nil
	case broker.BrokerDhan:
		client := dhan.NewClient(creds.APIKey, creds.AccessToken, l.DhanOptions...)
		var od dhan.OrderDetail
		if strings.TrimSpace(brokerOrderID) != "" {
			od, err = client.GetOrder(ctx, brokerOrderID)
			if err != nil {
				return BrokerOrderState{}, mapBrokerError("dhan", err)
			}
		} else if strings.TrimSpace(clientOrderID) != "" {
			od, err = client.GetOrderByCorrelationID(ctx, clientOrderID)
			if err != nil {
				// Fall back to the full orderbook by correlationId.
				orders, listErr := client.GetOrders(ctx)
				if listErr != nil {
					return BrokerOrderState{}, mapBrokerError("dhan", err)
				}
				found := false
				for _, candidate := range orders {
					if candidate.CorrelationID == clientOrderID {
						od = candidate
						found = true
						break
					}
				}
				if !found {
					return BrokerOrderState{}, mapBrokerError("dhan", err)
				}
			}
		} else {
			return BrokerOrderState{}, fmt.Errorf("%w: dhan lookup needs broker order id or correlation id", ErrNotFound)
		}
		filled := od.FilledQty
		if filled == 0 && od.TradedQuantity > 0 {
			filled = od.TradedQuantity
		}
		status := dhan.MapDhanStatus(od.OrderStatus)
		reason := strings.TrimSpace(od.OmsErrorDescription)
		if reason == "" {
			reason = strings.TrimSpace(od.OmsErrorCode)
		}
		state := BrokerOrderState{
			BrokerOrderID: string(od.OrderID),
			ClientOrderID: od.CorrelationID,
			Status:        status,
			FilledQty:     filled,
			RejectReason:  reason,
			Terminal:      od.IsTerminal() || isTerminal(status),
		}
		if od.TradedPrice.IsPositive() {
			avg := od.TradedPrice.Round(4)
			state.AvgPrice = &avg
		}
		return state, nil
	default:
		return BrokerOrderState{}, fmt.Errorf("reconcile: unsupported broker %q", brokerName)
	}
}

func mapBrokerError(name string, err error) error {
	switch name {
	case "kite":
		var apiErr *kite.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == 404 {
			return fmt.Errorf("%w: %v", ErrNotFound, err)
		}
	case "dhan":
		var apiErr *dhan.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == 404 {
			return fmt.Errorf("%w: %v", ErrNotFound, err)
		}
	}
	return err
}

func isTerminal(status broker.OrderStatus) bool {
	switch status {
	case broker.StatusFilled, broker.StatusRejected, broker.StatusCancelled, broker.StatusExpired:
		return true
	}
	return false
}

// Reconciler applies broker orderbook state to local orders/fills.
type Reconciler struct {
	pool      *pgxpool.Pool
	lookup    Lookup
	auditor   *audit.Writer
	processor *accounting.Processor
	interval  time.Duration
	now       func() time.Time
	logger    *slog.Logger
	dayEquity func(ctx context.Context, accountID uuid.UUID, tradeDate string) (decimal.Decimal, error)
}

// Option customises Reconciler.
type Option func(*Reconciler)

func WithClock(clock func() time.Time) Option {
	return func(r *Reconciler) {
		if clock != nil {
			r.now = clock
		}
	}
}

func WithInterval(interval time.Duration) Option {
	return func(r *Reconciler) {
		if interval > 0 {
			r.interval = interval
		}
	}
}

func WithLogger(logger *slog.Logger) Option {
	return func(r *Reconciler) {
		if logger != nil {
			r.logger = logger
		}
	}
}

// WithDayStartEquity injects day-start equity for live fills when the broker
// account has neither daily stats nor risk settings that imply it.
func WithDayStartEquity(fn func(ctx context.Context, accountID uuid.UUID, tradeDate string) (decimal.Decimal, error)) Option {
	return func(r *Reconciler) { r.dayEquity = fn }
}

// WithKiteBaseURL overrides the Kite client base URL (tests use mock servers).
func WithKiteBaseURL(u string) func(*RESTLookup) {
	return func(l *RESTLookup) {
		l.KiteOptions = append(l.KiteOptions, kite.WithBaseURL(u))
	}
}

// WithDhanBaseURL overrides the Dhan client base URL (tests use mock servers).
func WithDhanBaseURL(u string) func(*RESTLookup) {
	return func(l *RESTLookup) {
		l.DhanOptions = append(l.DhanOptions, dhan.WithBaseURL(u))
	}
}

func NewReconciler(pool *pgxpool.Pool, lookup Lookup, auditor *audit.Writer, opts ...Option) *Reconciler {
	r := &Reconciler{
		pool:      pool,
		lookup:    lookup,
		auditor:   auditor,
		processor: accounting.NewProcessor(pool),
		interval:  5 * time.Second,
		now:       time.Now,
		logger:    slog.Default(),
	}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// Run polls until ctx is cancelled.
func (r *Reconciler) Run(ctx context.Context) {
	if r == nil || r.pool == nil {
		return
	}
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		if _, err := r.ReconcileOnce(ctx); err != nil && ctx.Err() == nil && r.logger != nil {
			r.logger.Warn("reconcile pass failed", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type liveOrderRef struct {
	id        uuid.UUID
	accountID uuid.UUID
}

// ReconcileOnce reconciles all non-terminal live orders. Returns the number
// of orders inspected.
func (r *Reconciler) ReconcileOnce(ctx context.Context) (int, error) {
	if r == nil || r.pool == nil || r.lookup == nil {
		return 0, errors.New("reconcile: reconciler is not configured")
	}
	rows, err := r.pool.Query(ctx, `
		SELECT o.id::text, o.account_id::text
		FROM orders o
		JOIN trading_accounts ta ON ta.id = o.account_id
		WHERE ta.mode = 'LIVE'
		  AND o.status IN ('PENDING_SUBMIT', 'OPEN', 'PARTIALLY_FILLED')
		ORDER BY o.created_at, o.id
		LIMIT 500
	`)
	if err != nil {
		return 0, fmt.Errorf("reconcile: list live orders: %w", err)
	}
	var refs []liveOrderRef
	for rows.Next() {
		var idText, acctText string
		if err := rows.Scan(&idText, &acctText); err != nil {
			rows.Close()
			return 0, err
		}
		id, err1 := uuid.Parse(idText)
		acct, err2 := uuid.Parse(acctText)
		if err1 != nil || err2 != nil {
			rows.Close()
			return 0, errors.New("reconcile: invalid order/account id")
		}
		refs = append(refs, liveOrderRef{id: id, accountID: acct})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, ref := range refs {
		if _, err := r.ReconcileOrder(ctx, ref.accountID, ref.id); err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if r.logger != nil {
				r.logger.Warn("reconcile order failed", "order_id", ref.id, "error", err.Error())
			}
		}
	}
	return len(refs), nil
}

type localOrder struct {
	id              uuid.UUID
	userID          uuid.UUID
	accountID       uuid.UUID
	instrumentID    int64
	brokerName      broker.Broker
	brokerOrderID   string
	clientOrderID   string
	side            broker.Side
	orderType       broker.OrderType
	productType     broker.ProductType
	quantity        int64
	filledQuantity  int64
	cancelledQty    int64
	price           *decimal.Decimal
	protectionPrice *decimal.Decimal
	avgFillPrice    *decimal.Decimal
	status          broker.OrderStatus
	rejectReason    string
}

// ReconcileOrder fetches the broker REST state for one live order and applies
// any transition/fill. It is safe to call after a postback.
func (r *Reconciler) ReconcileOrder(ctx context.Context, accountID, orderID uuid.UUID) (BrokerOrderState, error) {
	if r == nil || r.pool == nil || r.lookup == nil {
		return BrokerOrderState{}, errors.New("reconcile: reconciler is not configured")
	}
	local, err := r.loadLocalOrder(ctx, accountID, orderID)
	if err != nil {
		return BrokerOrderState{}, err
	}
	if local.brokerName == "" || local.brokerName == broker.BrokerPaper {
		return BrokerOrderState{}, fmt.Errorf("reconcile: order %s is not a live broker order", orderID)
	}
	state, err := r.lookup.FetchOrder(ctx, local.accountID, local.brokerName, local.brokerOrderID, local.clientOrderID)
	if err != nil {
		return BrokerOrderState{}, err
	}
	if state.FilledQty > local.quantity {
		state.FilledQty = local.quantity
	}
	if err := r.applyState(ctx, local, state); err != nil {
		return BrokerOrderState{}, err
	}
	return state, nil
}

func (r *Reconciler) loadLocalOrder(ctx context.Context, accountID, orderID uuid.UUID) (localOrder, error) {
	var (
		o                                                                                   localOrder
		idText, userText, acctText, brokerText, sideText, typeText, productText, statusText string
		price, protection, avg                                                              sql.NullString
	)
	err := r.pool.QueryRow(ctx, `
		SELECT o.id::text, o.user_id::text, o.account_id::text, o.execution_broker::text,
		       o.instrument_id, COALESCE(o.broker_order_id, ''), o.client_order_id,
		       o.side::text, o.order_type::text, o.product_type::text,
		       o.quantity, o.filled_quantity, o.cancelled_quantity,
		       o.price::text, o.protection_price::text, o.average_fill_price::text,
		       o.status::text, COALESCE(o.reject_reason, '')
		FROM orders o
		WHERE o.id = $1::uuid AND ($2::uuid IS NULL OR o.account_id = $2::uuid)
	`, orderID.String(), nullableUUID(accountID)).Scan(
		&idText, &userText, &acctText, &brokerText,
		&o.instrumentID, &o.brokerOrderID, &o.clientOrderID,
		&sideText, &typeText, &productText,
		&o.quantity, &o.filledQuantity, &o.cancelledQty,
		&price, &protection, &avg,
		&statusText, &o.rejectReason,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return localOrder{}, broker.ErrOrderNotFound
	}
	if err != nil {
		return localOrder{}, fmt.Errorf("reconcile: load order: %w", err)
	}
	o.id = orderID
	o.accountID = accountID
	if acctText != "" {
		o.accountID, _ = uuid.Parse(acctText)
	}
	o.userID, _ = uuid.Parse(userText)
	o.brokerName = broker.Broker(brokerText)
	o.side = broker.Side(sideText)
	o.orderType = broker.OrderType(typeText)
	o.productType = broker.ProductType(productText)
	o.status = broker.OrderStatus(statusText)
	if price.Valid {
		if d, err := decimal.NewFromString(price.String); err == nil {
			o.price = &d
		}
	}
	if protection.Valid {
		if d, err := decimal.NewFromString(protection.String); err == nil {
			o.protectionPrice = &d
		}
	}
	if avg.Valid {
		if d, err := decimal.NewFromString(avg.String); err == nil {
			o.avgFillPrice = &d
		}
	}
	return o, nil
}

func (r *Reconciler) applyState(ctx context.Context, local localOrder, state BrokerOrderState) error {
	now := r.now().UTC()
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("reconcile: begin apply: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock the order row and re-read live values.
	var (
		oldStatusText, oldBrokerID, oldClientID, sideText, productText string
		oldFilled, oldCancelled, quantity                              int64
		oldReason                                                      string
	)
	err = tx.QueryRow(ctx, `
		SELECT status::text, COALESCE(broker_order_id, ''), client_order_id,
		       filled_quantity, cancelled_quantity, quantity,
		       side::text, product_type::text, COALESCE(reject_reason, '')
		FROM orders WHERE id = $1::uuid AND account_id = $2::uuid
		FOR UPDATE
	`, local.id.String(), local.accountID.String()).Scan(
		&oldStatusText, &oldBrokerID, &oldClientID, &oldFilled, &oldCancelled, &quantity,
		&sideText, &productText, &oldReason,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return broker.ErrOrderNotFound
	}
	if err != nil {
		return fmt.Errorf("reconcile: lock order: %w", err)
	}
	oldStatus := broker.OrderStatus(oldStatusText)

	// Account for any new quantity as one cumulative-avg fill entry.
	var accountedText string
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(SUM(quantity), 0)::text FROM fills WHERE order_id = $1::uuid
	`, local.id.String()).Scan(&accountedText); err != nil {
		return fmt.Errorf("reconcile: sum accounted fills: %w", err)
	}
	accounted, err := decimal.NewFromString(accountedText)
	if err != nil {
		return fmt.Errorf("reconcile: parse accounted fill quantity: %w", err)
	}
	accountedQty := accounted.IntPart()

	newFilled := state.FilledQty
	if newFilled < oldFilled {
		// Broker reports less than what we already accounted; keep local fill
		// count authoritative and only update status/broker metadata.
		newFilled = oldFilled
	}
	delta := newFilled - accountedQty
	if delta > 0 {
		fillPrice := state.AvgPrice
		if fillPrice == nil || !fillPrice.IsPositive() {
			fillPrice = local.avgFillPrice
		}
		if (fillPrice == nil || !fillPrice.IsPositive()) && local.price != nil && local.price.IsPositive() {
			fillPrice = local.price
		}
		if (fillPrice == nil || !fillPrice.IsPositive()) && local.protectionPrice != nil && local.protectionPrice.IsPositive() {
			fillPrice = local.protectionPrice
		}
		if fillPrice == nil || !fillPrice.IsPositive() {
			return fmt.Errorf("reconcile: no fill price available for order %s", local.id)
		}
		charges, err := r.calculateCharges(ctx, tx, local.instrumentID, local.productType, local.side, *fillPrice, delta)
		if err != nil {
			return err
		}
		brokerOrderRef := state.BrokerOrderID
		if brokerOrderRef == "" {
			brokerOrderRef = oldBrokerID
		}
		if brokerOrderRef == "" {
			brokerOrderRef = local.id.String()
		}
		brokerFillID := fmt.Sprintf("RECON-%s-%d", brokerOrderRef, newFilled)
		req := accounting.FillRequest{
			OrderID:      local.id,
			AccountID:    local.accountID,
			InstrumentID: local.instrumentID,
			BrokerFillID: brokerFillID,
			Side:         accounting.Side(sideText),
			Quantity:     delta,
			Price:        *fillPrice,
			Charges:      charges,
			FilledAt:     now,
		}
		if r.dayEquity != nil {
			equity, eqErr := r.dayEquity(ctx, local.accountID, now.In(istZone).Format("2006-01-02"))
			if eqErr != nil {
				return eqErr
			}
			if equity.IsPositive() {
				req.DayStartEquity = &equity
			}
		}
		if _, err := r.processor.ApplyFill(ctx, tx, req); err != nil {
			return fmt.Errorf("reconcile: apply fill for order %s: %w", local.id, err)
		}
	}

	// Ensure filled_quantity/average_fill_price stay consistent with the
	// orders_filled_price_chk constraint.
	avg := state.AvgPrice
	if avg == nil || !avg.IsPositive() {
		avg = local.avgFillPrice
	}
	if (avg == nil || !avg.IsPositive()) && local.price != nil && local.price.IsPositive() && newFilled > 0 {
		avg = local.price
	}
	if newFilled > 0 && (avg == nil || !avg.IsPositive()) {
		return fmt.Errorf("reconcile: filled order %s has no average price", local.id)
	}
	var avgParam any
	if avg != nil && newFilled > 0 {
		avgParam = avg.StringFixed(4)
	}
	brokerID := state.BrokerOrderID
	if brokerID == "" {
		brokerID = oldBrokerID
	}
	var brokerIDParam any
	if brokerID != "" {
		brokerIDParam = brokerID
	}

	newStatus := state.Status
	if newStatus == "" {
		newStatus = oldStatus
	}
	// Never downgrade a terminal status to a non-terminal one.
	if isTerminal(oldStatus) && !isTerminal(newStatus) {
		newStatus = oldStatus
	}
	if newStatus == broker.StatusRejected && strings.TrimSpace(state.RejectReason) == "" {
		state.RejectReason = "rejected by broker"
	}

	newCancelled := oldCancelled
	if newStatus == broker.StatusCancelled || newStatus == broker.StatusExpired {
		rem := quantity - newFilled
		if rem < 0 {
			rem = 0
		}
		newCancelled = rem
	}
	if newFilled+newCancelled > quantity {
		newCancelled = quantity - newFilled
	}
	var rejectReasonParam any
	if newStatus == broker.StatusRejected {
		reason := strings.TrimSpace(state.RejectReason)
		if reason == "" {
			reason = "rejected by broker"
		}
		rejectReasonParam = reason
		state.RejectReason = reason
	}
	var ackedParam any
	if brokerID != "" || newStatus != broker.StatusPendingSubmit {
		ackedParam = now
	}
	var completedParam any
	if isTerminal(newStatus) {
		completedParam = now
	}
	statusChanged := newStatus != oldStatus
	brokerIDChanged := brokerID != oldBrokerID && brokerID != ""
	fillChanged := delta > 0
	reasonChanged := newStatus == broker.StatusRejected && state.RejectReason != oldReason

	if statusChanged || brokerIDChanged || fillChanged || reasonChanged || newFilled != oldFilled {
		_, err = tx.Exec(ctx, `
			UPDATE orders
			SET status = $2::order_status,
			    broker_order_id = $3,
			    filled_quantity = $4,
			    cancelled_quantity = $5,
			    average_fill_price = $6::numeric,
			    reject_reason = $7,
			    acked_at = COALESCE(acked_at, $8),
			    completed_at = COALESCE(completed_at, $9)
			WHERE id = $1::uuid AND account_id = $10::uuid
		`, local.id.String(), string(newStatus), brokerIDParam, newFilled, newCancelled,
			avgParam, rejectReasonParam, ackedParam, completedParam, local.accountID.String())
		if err != nil {
			return fmt.Errorf("reconcile: update order %s: %w", local.id, err)
		}
	}

	if statusChanged || fillChanged || brokerIDChanged {
		eventType := audit.EventOrderReconciled
		severity := audit.SeverityInfo
		summary := fmt.Sprintf("order reconciled: %s -> %s", oldStatus, newStatus)
		notify := false
		if statusChanged {
			switch newStatus {
			case broker.StatusFilled:
				eventType = audit.EventOrderFilled
				severity = audit.SeverityInfo
				summary = fmt.Sprintf("order filled qty %d @ %s", newFilled, formatAvg(avg))
				notify = true
			case broker.StatusRejected:
				eventType = audit.EventOrderRejected
				severity = audit.SeverityError
				summary = "order rejected by broker: " + strings.TrimSpace(state.RejectReason)
				notify = true
			case broker.StatusCancelled, broker.StatusExpired:
				eventType = audit.EventOrderCancelled
				severity = audit.SeverityWarning
				summary = fmt.Sprintf("order %s", strings.ToLower(string(newStatus)))
				notify = true
			}
		}
		payload := map[string]any{
			"broker":          string(local.brokerName),
			"old_status":      string(oldStatus),
			"new_status":      string(newStatus),
			"broker_order_id": brokerID,
			"filled_quantity": newFilled,
			"fill_delta":      delta,
			"cancelled_qty":   newCancelled,
			"terminal":        isTerminal(newStatus),
			"client_order_id": oldClientID,
		}
		if avg != nil && avg.IsPositive() {
			payload["average_fill_price"] = avg
		}
		if local.side != "" {
			payload["side"] = string(local.side)
		}
		uid, aid := local.userID, local.accountID
		oid := local.id
		if r.auditor != nil {
			_, auditErr := r.auditor.Record(ctx, tx, audit.Event{
				CorrelationID:    uuid.New(),
				UserID:           &uid,
				AccountID:        &aid,
				OrderID:          &oid,
				EventType:        eventType,
				ActorType:        audit.ActorBroker,
				Severity:         severity,
				Summary:          summary,
				Payload:          payload,
				NotifyRecipients: notify,
				OccurredAt:       now,
			})
			if auditErr != nil {
				return fmt.Errorf("reconcile: audit transition: %w", auditErr)
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("reconcile: commit: %w", err)
	}
	return nil
}

func formatAvg(avg *decimal.Decimal) string {
	if avg == nil {
		return "0"
	}
	return avg.StringFixed(4)
}

func (r *Reconciler) calculateCharges(ctx context.Context, q accounting.DBTX, instrumentID int64,
	product broker.ProductType, side broker.Side, price decimal.Decimal, qty int64) (accounting.Charges, error) {
	var exchangeText, instTypeText string
	err := q.QueryRow(ctx, `
		SELECT exchange::text, instrument_type::text FROM instruments WHERE id = $1
	`, instrumentID).Scan(&exchangeText, &instTypeText)
	if err != nil {
		return accounting.Charges{}, fmt.Errorf("reconcile: load instrument for charges: %w", err)
	}
	schedule := broker.DefaultIndianFeeSchedule()
	charges, err := schedule.Calculate(instruments.Exchange(exchangeText), instruments.InstrumentType(instTypeText),
		product, side, price, qty)
	if err != nil {
		return accounting.Charges{}, fmt.Errorf("reconcile: calculate charges: %w", err)
	}
	return accounting.Charges{
		Brokerage:    charges.Brokerage,
		STTCTT:       charges.STTCTT,
		ExchangeTxn:  charges.ExchangeTxn,
		SEBIFee:      charges.SEBIFee,
		GST:          charges.GST,
		StampDuty:    charges.StampDuty,
		TotalCharges: charges.TotalCharges,
	}, nil
}

func nullableUUID(id uuid.UUID) any {
	if id == uuid.Nil {
		return nil
	}
	return id.String()
}

var istZone = time.FixedZone("IST", 5*60*60+30*60)
