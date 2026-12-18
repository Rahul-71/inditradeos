package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/execution"
)

func jsonEncode(w http.ResponseWriter, body any) error {
	return json.NewEncoder(w).Encode(body)
}

// --- accounts ---------------------------------------------------------------

type accountRow struct {
	ID             string `json:"id"`
	UserID         string `json:"user_id"`
	Name           string `json:"name"`
	Mode           string `json:"mode"`
	Broker         string `json:"broker"`
	IsActive       bool   `json:"is_active"`
	IsDefault      bool   `json:"is_default"`
	CashBalance    string `json:"cash_balance"`
	BlockedMargin  string `json:"blocked_margin"`
	RealizedPnL    string `json:"realized_pnl"`
	ChargesPaid    string `json:"charges_paid"`
	DayStartEquity string `json:"day_start_equity"`
}

func (s *Server) handleAccounts(w http.ResponseWriter, r *http.Request) {
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	rows, err := s.pool.Query(r.Context(), `
		SELECT ta.id::text, ta.user_id::text, ta.name, ta.mode::text,
		       ta.execution_broker::text, ta.is_active, ta.is_default,
		       COALESCE(pa.cash_balance, 0)::text,
		       COALESCE(pa.blocked_margin, 0)::text,
		       COALESCE(pa.realized_pnl, 0)::text,
		       COALESCE(pa.total_charges_paid, 0)::text,
		       COALESCE(pa.day_start_equity, 0)::text
		FROM trading_accounts ta
		LEFT JOIN paper_accounts pa ON pa.account_id = ta.id
		WHERE ($1 = '' OR ta.user_id::text = $1)
		ORDER BY ta.is_default DESC, ta.created_at
	`, userID)
	if err != nil {
		serverError(w, s, err)
		return
	}
	defer rows.Close()
	out := []accountRow{}
	for rows.Next() {
		var a accountRow
		if err := rows.Scan(&a.ID, &a.UserID, &a.Name, &a.Mode, &a.Broker,
			&a.IsActive, &a.IsDefault, &a.CashBalance, &a.BlockedMargin,
			&a.RealizedPnL, &a.ChargesPaid, &a.DayStartEquity); err != nil {
			serverError(w, s, err)
			return
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		serverError(w, s, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": out})
}

// --- positions --------------------------------------------------------------

func (s *Server) handlePositions(w http.ResponseWriter, r *http.Request) {
	accountID, err := parseUUIDParam(r.URL.Query().Get("account_id"), "account_id")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	rows, err := s.pool.Query(r.Context(), `
		SELECT p.instrument_id, i.tradingsymbol, i.exchange::text, i.instrument_type::text,
		       p.product_type::text, p.trade_date::text, p.net_quantity,
		       COALESCE(p.avg_price, 0)::text, COALESCE(p.last_price, 0)::text,
		       p.realized_pnl::text, p.unrealized_pnl::text, p.margin_blocked::text
		FROM positions p
		JOIN instruments i ON i.id = p.instrument_id
		WHERE p.account_id = $1::uuid
		  AND p.trade_date = (now() AT TIME ZONE 'Asia/Kolkata')::date
		ORDER BY i.tradingsymbol, p.product_type
	`, accountID)
	if err != nil {
		serverError(w, s, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var (
			instrumentID      int64
			symbol, exchange  string
			instType, product string
			tradeDate         string
			netQty            int64
			avg, last         string
			realized          string
			unrealized        string
			margin            string
		)
		if err := rows.Scan(&instrumentID, &symbol, &exchange, &instType, &product,
			&tradeDate, &netQty, &avg, &last, &realized, &unrealized, &margin); err != nil {
			serverError(w, s, err)
			return
		}
		out = append(out, map[string]any{
			"instrument_id": instrumentID, "symbol": symbol, "exchange": exchange,
			"instrument_type": instType, "product_type": product, "trade_date": tradeDate,
			"net_quantity": netQty, "avg_price": avg, "last_price": last,
			"realized_pnl": realized, "unrealized_pnl": unrealized, "margin_blocked": margin,
		})
	}
	if err := rows.Err(); err != nil {
		serverError(w, s, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"positions": out})
}

// --- orders -----------------------------------------------------------------

func (s *Server) handleOrders(w http.ResponseWriter, r *http.Request) {
	accountID, err := parseUUIDParam(r.URL.Query().Get("account_id"), "account_id")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	limit := parseIntDefault(r.URL.Query().Get("limit"), 100, 1, 500)
	rows, err := s.pool.Query(r.Context(), `
		SELECT o.id::text, o.instrument_id, i.tradingsymbol, o.side::text,
		       o.order_type::text, o.product_type::text, o.quantity, o.filled_quantity,
		       COALESCE(o.price, 0)::text, COALESCE(o.trigger_price, 0)::text,
		       COALESCE(o.protection_price, 0)::text, COALESCE(o.average_fill_price, 0)::text,
		       o.status::text, o.source::text, COALESCE(o.reject_reason, ''),
		       o.created_at, o.client_order_id
		FROM orders o
		JOIN instruments i ON i.id = o.instrument_id
		WHERE o.account_id = $1::uuid
		ORDER BY o.created_at DESC
		LIMIT $2
	`, accountID, limit)
	if err != nil {
		serverError(w, s, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var (
			id, symbol, side, orderType, product, status, source, rejectReason, clientOrderID string
			instrumentID                                                                      int64
			qty, filled                                                                       int64
			price, trigger, protection, avg                                                   string
			createdAt                                                                         time.Time
		)
		if err := rows.Scan(&id, &instrumentID, &symbol, &side, &orderType, &product,
			&qty, &filled, &price, &trigger, &protection, &avg, &status, &source,
			&rejectReason, &createdAt, &clientOrderID); err != nil {
			serverError(w, s, err)
			return
		}
		out = append(out, map[string]any{
			"id": id, "instrument_id": instrumentID, "symbol": symbol, "side": side,
			"order_type": orderType, "product_type": product, "quantity": qty,
			"filled_quantity": filled, "price": price, "trigger_price": trigger,
			"protection_price": protection, "average_fill_price": avg, "status": status,
			"source": source, "reject_reason": rejectReason, "created_at": createdAt,
			"client_order_id": clientOrderID,
		})
	}
	if err := rows.Err(); err != nil {
		serverError(w, s, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"orders": out})
}

type placeOrderRequest struct {
	UserID          string  `json:"user_id"`
	AccountID       string  `json:"account_id"`
	InstrumentID    int64   `json:"instrument_id"`
	ClientOrderID   string  `json:"client_order_id"`
	Side            string  `json:"side"`
	OrderType       string  `json:"order_type"`
	ProductType     string  `json:"product_type"`
	Validity        string  `json:"validity"`
	Quantity        int64   `json:"quantity"`
	Price           *string `json:"price"`
	TriggerPrice    *string `json:"trigger_price"`
	ProtectionPrice *string `json:"protection_price"`
	LTP             string  `json:"ltp"`
}

func (s *Server) handlePlaceOrder(w http.ResponseWriter, r *http.Request) {
	if s.exec == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "execution unavailable"})
		return
	}
	var req placeOrderRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		badRequest(w, "invalid JSON body")
		return
	}
	userID, err := parseUUIDParam(req.UserID, "user_id")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	accountID, err := parseUUIDParam(req.AccountID, "account_id")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	price, err := optDecimal(req.Price, "price")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	trigger, err := optDecimal(req.TriggerPrice, "trigger_price")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	protection, err := optDecimal(req.ProtectionPrice, "protection_price")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	ltp, err := reqDecimal(req.LTP, "ltp")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	clientID := strings.TrimSpace(req.ClientOrderID)
	if clientID == "" {
		clientID = "WEB-" + uuid.NewString()
	}
	validity := broker.Validity(strings.ToUpper(strings.TrimSpace(req.Validity)))
	if validity == "" {
		validity = broker.ValidityDAY
	}
	res, err := s.exec.Place(r.Context(), execution.PlaceRequest{
		UserID:          userID,
		AccountID:       accountID,
		InstrumentID:    req.InstrumentID,
		ClientOrderID:   clientID,
		Side:            broker.Side(strings.ToUpper(strings.TrimSpace(req.Side))),
		OrderType:       broker.OrderType(strings.ToUpper(strings.TrimSpace(req.OrderType))),
		ProductType:     broker.ProductType(strings.ToUpper(strings.TrimSpace(req.ProductType))),
		Validity:        validity,
		Quantity:        req.Quantity,
		Price:           price,
		TriggerPrice:    trigger,
		ProtectionPrice: protection,
		Source:          broker.SourceTerminal,
		LTP:             ltp,
		Now:             s.now(),
	})
	if err != nil {
		var apiErr *executionError
		if errors.As(err, &apiErr) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": apiErr.Error()})
			return
		}
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	orders := make([]map[string]any, 0, len(res.Orders))
	for _, o := range res.Orders {
		orders = append(orders, map[string]any{
			"id": o.ID.String(), "client_order_id": o.ClientOrderID,
			"broker_order_id": o.BrokerOrderID, "status": string(o.Status),
			"quantity": o.Quantity, "side": string(o.Side),
			"order_type": string(o.OrderType), "product_type": string(o.ProductType),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"orders":         orders,
		"rejected":       res.Rejected,
		"reject_reason":  res.RejectReason,
		"correlation_id": res.Correlation.String(),
		"rms_code":       res.RMS.Code,
	})
}

// executionError lets handlers map execution validation errors to 400s.
type executionError struct{ err error }

func (e *executionError) Error() string { return e.err.Error() }
func (e *executionError) Unwrap() error { return e.err }

// --- trades & ledger ---------------------------------------------------------

func (s *Server) handleTrades(w http.ResponseWriter, r *http.Request) {
	accountID, err := parseUUIDParam(r.URL.Query().Get("account_id"), "account_id")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	limit := parseIntDefault(r.URL.Query().Get("limit"), 100, 1, 500)
	rows, err := s.pool.Query(r.Context(), `
		SELECT f.id::text, f.order_id::text, i.tradingsymbol, f.side::text, f.quantity,
		       f.price::text, f.gross_value::text, f.total_charges::text,
		       f.net_cash_flow::text, f.filled_at
		FROM fills f
		JOIN orders o ON o.id = f.order_id
		JOIN instruments i ON i.id = f.instrument_id
		WHERE f.account_id = $1::uuid
		ORDER BY f.filled_at DESC
		LIMIT $2
	`, accountID, limit)
	if err != nil {
		serverError(w, s, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var (
			id, orderID, symbol, side string
			qty                       int64
			price, gross, charges     string
			net                       string
			filledAt                  time.Time
		)
		if err := rows.Scan(&id, &orderID, &symbol, &side, &qty, &price, &gross,
			&charges, &net, &filledAt); err != nil {
			serverError(w, s, err)
			return
		}
		out = append(out, map[string]any{
			"id": id, "order_id": orderID, "symbol": symbol, "side": side,
			"quantity": qty, "price": price, "gross_value": gross,
			"total_charges": charges, "net_cash_flow": net, "filled_at": filledAt,
		})
	}
	if err := rows.Err(); err != nil {
		serverError(w, s, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"trades": out})
}

func (s *Server) handleLedger(w http.ResponseWriter, r *http.Request) {
	accountID, err := parseUUIDParam(r.URL.Query().Get("account_id"), "account_id")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	limit := parseIntDefault(r.URL.Query().Get("limit"), 100, 1, 500)
	rows, err := s.pool.Query(r.Context(), `
		SELECT id, entry_type::text, amount::text, balance_after::text, description, created_at
		FROM paper_ledger_entries
		WHERE account_id = $1::uuid
		ORDER BY id DESC
		LIMIT $2
	`, accountID, limit)
	if err != nil {
		serverError(w, s, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var (
			id        int64
			entryType string
			amount    string
			balance   string
			desc      string
			createdAt time.Time
		)
		if err := rows.Scan(&id, &entryType, &amount, &balance, &desc, &createdAt); err != nil {
			serverError(w, s, err)
			return
		}
		out = append(out, map[string]any{
			"id": id, "entry_type": entryType, "amount": amount,
			"balance_after": balance, "description": desc, "created_at": createdAt,
		})
	}
	if err := rows.Err(); err != nil {
		serverError(w, s, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": out})
}

// --- instruments ------------------------------------------------------------

func (s *Server) handleInstrumentSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	exchange := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("exchange")))
	limit := parseIntDefault(r.URL.Query().Get("limit"), 25, 1, 100)
	rows, err := s.pool.Query(r.Context(), `
		SELECT id, exchange::text, tradingsymbol, instrument_type::text,
		       lot_size, tick_size::text, COALESCE(underlying, ''),
		       COALESCE(expiry_date::text, ''), COALESCE(strike_price, 0)::text,
		       COALESCE(option_type::text, '')
		FROM instruments
		WHERE is_active = TRUE
		  AND ($1 = '' OR exchange::text = $1)
		  AND ($2 = '' OR tradingsymbol ILIKE '%' || $2 || '%'
		       OR COALESCE(underlying, '') ILIKE '%' || $2 || '%')
		ORDER BY tradingsymbol
		LIMIT $3
	`, exchange, q, limit)
	if err != nil {
		serverError(w, s, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var (
			id         int64
			ex, symbol string
			instType   string
			lotSize    int64
			tick       string
			underlying string
			expiry     string
			strike     string
			optionType string
		)
		if err := rows.Scan(&id, &ex, &symbol, &instType, &lotSize, &tick,
			&underlying, &expiry, &strike, &optionType); err != nil {
			serverError(w, s, err)
			return
		}
		out = append(out, map[string]any{
			"id": id, "exchange": ex, "symbol": symbol, "instrument_type": instType,
			"lot_size": lotSize, "tick_size": tick, "underlying": underlying,
			"expiry": expiry, "strike": strike, "option_type": optionType,
		})
	}
	if err := rows.Err(); err != nil {
		serverError(w, s, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"instruments": out})
}

// --- RMS --------------------------------------------------------------------

func (s *Server) handleGetRMS(w http.ResponseWriter, r *http.Request) {
	accountID, err := parseUUIDParam(r.URL.Query().Get("account_id"), "account_id")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	var (
		maxAmount, maxPct, maxCapital string
		maxOpen                       int
		autoEnabled                   bool
		autoTime                      string
	)
	err = s.pool.QueryRow(r.Context(), `
		SELECT max_daily_loss_amount::text, max_daily_loss_pct::text,
		       max_open_positions, max_capital_per_trade::text,
		       auto_square_off_enabled, auto_square_off_time::text
		FROM risk_settings WHERE account_id = $1::uuid
	`, accountID).Scan(&maxAmount, &maxPct, &maxOpen, &maxCapital, &autoEnabled, &autoTime)
	if err != nil {
		serverError(w, s, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"account_id":              accountID.String(),
		"max_daily_loss_amount":   maxAmount,
		"max_daily_loss_pct":      maxPct,
		"max_open_positions":      maxOpen,
		"max_capital_per_trade":   maxCapital,
		"auto_square_off_enabled": autoEnabled,
		"auto_square_off_time":    autoTime,
	})
}

type rmsUpdate struct {
	AccountID            string  `json:"account_id"`
	MaxDailyLossAmount   *string `json:"max_daily_loss_amount"`
	MaxDailyLossPct      *string `json:"max_daily_loss_pct"`
	MaxOpenPositions     *int    `json:"max_open_positions"`
	MaxCapitalPerTrade   *string `json:"max_capital_per_trade"`
	AutoSquareOffEnabled *bool   `json:"auto_square_off_enabled"`
	AutoSquareOffTime    *string `json:"auto_square_off_time"`
}

func (s *Server) handlePutRMS(w http.ResponseWriter, r *http.Request) {
	var req rmsUpdate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		badRequest(w, "invalid JSON body")
		return
	}
	accountID, err := parseUUIDParam(req.AccountID, "account_id")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	tag, err := s.pool.Exec(r.Context(), `
		UPDATE risk_settings SET
		  max_daily_loss_amount = COALESCE($2::numeric, max_daily_loss_amount),
		  max_daily_loss_pct = COALESCE($3::numeric, max_daily_loss_pct),
		  max_open_positions = COALESCE($4, max_open_positions),
		  max_capital_per_trade = COALESCE($5::numeric, max_capital_per_trade),
		  auto_square_off_enabled = COALESCE($6, auto_square_off_enabled),
		  auto_square_off_time = COALESCE($7::time, auto_square_off_time)
		WHERE account_id = $1::uuid
	`, accountID, req.MaxDailyLossAmount, req.MaxDailyLossPct, req.MaxOpenPositions,
		req.MaxCapitalPerTrade, req.AutoSquareOffEnabled, req.AutoSquareOffTime)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "risk settings not found"})
		return
	}
	s.handleGetRMS(w, r)
}

// --- kill switch ------------------------------------------------------------

func (s *Server) handleGetKillSwitch(w http.ResponseWriter, r *http.Request) {
	userID, err := parseUUIDParam(r.URL.Query().Get("user_id"), "user_id")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	var userActive bool
	var userReason *string
	var userAt *time.Time
	err = s.pool.QueryRow(r.Context(), `
		SELECT is_active, reason, activated_at FROM kill_switch_state WHERE user_id = $1::uuid
	`, userID).Scan(&userActive, &userReason, &userAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		serverError(w, s, err)
		return
	}
	rows, err := s.pool.Query(r.Context(), `
		SELECT account_id::text, is_active, COALESCE(reason, ''), activated_at
		FROM account_kill_switch_state WHERE user_id = $1::uuid
	`, userID)
	if err != nil {
		serverError(w, s, err)
		return
	}
	defer rows.Close()
	accounts := []map[string]any{}
	for rows.Next() {
		var (
			acctID string
			active bool
			reason string
			at     *time.Time
		)
		if err := rows.Scan(&acctID, &active, &reason, &at); err != nil {
			serverError(w, s, err)
			return
		}
		accounts = append(accounts, map[string]any{
			"account_id": acctID, "is_active": active, "reason": reason, "activated_at": at,
		})
	}
	if err := rows.Err(); err != nil {
		serverError(w, s, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user":     map[string]any{"is_active": userActive, "reason": userReason, "activated_at": userAt},
		"accounts": accounts,
	})
}

type killSwitchRequest struct {
	Action    string `json:"action"` // activate | deactivate
	Scope     string `json:"scope"`  // user | account
	UserID    string `json:"user_id"`
	AccountID string `json:"account_id"`
	ActorID   string `json:"actor_id"`
	Reason    string `json:"reason"`
}

func (s *Server) handlePostKillSwitch(w http.ResponseWriter, r *http.Request) {
	if s.kill == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "kill switch unavailable"})
		return
	}
	var req killSwitchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		badRequest(w, "invalid JSON body")
		return
	}
	userID, err := parseUUIDParam(req.UserID, "user_id")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	actorID := userID
	if strings.TrimSpace(req.ActorID) != "" {
		if actorID, err = parseUUIDParam(req.ActorID, "actor_id"); err != nil {
			badRequest(w, err.Error())
			return
		}
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if scope == "" {
		scope = "user"
	}
	ctx := r.Context()
	switch {
	case scope == "user" && action == "activate":
		outcome, err := s.kill.ActivateUser(ctx, userID, actorID, req.Reason, uuid.Nil)
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "activated", "scope": "user", "outcome": outcome})
	case scope == "user" && action == "deactivate":
		if err := s.kill.DeactivateUser(ctx, userID, actorID, req.Reason); err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "deactivated", "scope": "user"})
	case scope == "account":
		accountID, err := parseUUIDParam(req.AccountID, "account_id")
		if err != nil {
			badRequest(w, err.Error())
			return
		}
		if action == "activate" {
			outcome, err := s.kill.ActivateAccount(ctx, accountID, userID, actorID, req.Reason, uuid.Nil)
			if err != nil {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "activated", "scope": "account", "outcome": outcome})
			return
		}
		if action == "deactivate" {
			if err := s.kill.DeactivateAccount(ctx, accountID, userID, actorID, req.Reason); err != nil {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "deactivated", "scope": "account"})
			return
		}
	default:
		badRequest(w, "action must be activate or deactivate")
		return
	}
	badRequest(w, "unsupported scope/action combination")
}

// --- small parsing helpers ---------------------------------------------------

func parseIntDefault(raw string, def, min, max int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return def
	}
	if n < min {
		return min
	}
	if n > max {
		return max
	}
	return n
}

func optDecimal(raw *string, name string) (*decimal.Decimal, error) {
	if raw == nil || strings.TrimSpace(*raw) == "" {
		return nil, nil
	}
	d, err := decimal.NewFromString(strings.TrimSpace(*raw))
	if err != nil {
		return nil, errors.New(name + " must be a decimal")
	}
	return &d, nil
}

func reqDecimal(raw, name string) (decimal.Decimal, error) {
	if strings.TrimSpace(raw) == "" {
		return decimal.Zero, nil
	}
	d, err := decimal.NewFromString(strings.TrimSpace(raw))
	if err != nil {
		return decimal.Zero, errors.New(name + " must be a decimal")
	}
	return d, nil
}
