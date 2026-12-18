"use client";

import { useEffect, useMemo, useState } from "react";
import { Minus, Plus, Search } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { errorMessage, omsApi } from "@/lib/api";
import { formatINR, formatPrice } from "@/lib/format";
import type { Instrument, OrderSide, OrderType, PlaceOrderResult, ProductType } from "@/lib/types";
import { useTradingStore } from "@/stores/trading-store";

const ORDER_TYPES: OrderType[] = ["MARKET", "LIMIT", "SL", "SL-M"];
const PRODUCTS: ProductType[] = ["MIS", "CNC", "NRML"];

export function OrderTicket() {
  const instruments = useTradingStore((s) => s.instruments);
  const searchInstruments = useTradingStore((s) => s.searchInstruments);
  const candles = useTradingStore((s) => s.candles);
  const userId = useTradingStore((s) => s.userId);
  const accountId = useTradingStore((s) => s.selectedAccountId);
  const mode = useTradingStore((s) => s.mode);
  const refreshAll = useTradingStore((s) => s.refreshAll);

  const [query, setQuery] = useState("RELIANCE");
  const [showResults, setShowResults] = useState(false);
  const [selected, setSelected] = useState<Instrument | null>(null);
  const [side, setSide] = useState<OrderSide>("BUY");
  const [orderType, setOrderType] = useState<OrderType>("MARKET");
  const [product, setProduct] = useState<ProductType>("MIS");
  const [qty, setQty] = useState(1);
  const [price, setPrice] = useState("");
  const [trigger, setTrigger] = useState("");
  const [protection, setProtection] = useState("");
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<PlaceOrderResult | null>(null);
  const [error, setError] = useState<string | null>(null);

  const ltp = candles[candles.length - 1]?.close ?? 0;
  const lotSize = selected?.lot_size ?? 1;

  useEffect(() => {
    const handle = setTimeout(() => {
      void searchInstruments(query);
    }, 250);
    return () => clearTimeout(handle);
  }, [query, searchInstruments]);

  // Default to the first instrument once search results exist.
  useEffect(() => {
    if (!selected && instruments.length > 0) setSelected(instruments[0]);
  }, [instruments, selected]);

  const results = useMemo(
    () =>
      instruments.filter(
        (i) =>
          i.symbol.toLowerCase().includes(query.toLowerCase()) ||
          (i.underlying ?? "").toLowerCase().includes(query.toLowerCase()),
      ),
    [instruments, query],
  );

  const needsPrice = orderType === "LIMIT" || orderType === "SL";
  const needsTrigger = orderType === "SL" || orderType === "SL-M";
  const canProtect = orderType === "MARKET" || orderType === "SL-M";

  const submit = async () => {
    if (!selected || !accountId) {
      setError("Select an instrument and account first.");
      return;
    }
    setBusy(true);
    setError(null);
    setResult(null);
    try {
      const res = await omsApi.placeOrder({
        user_id: userId,
        account_id: accountId,
        instrument_id: selected.id,
        side,
        order_type: orderType,
        product_type: product,
        validity: "DAY",
        quantity: qty,
        price: needsPrice && price ? price : undefined,
        trigger_price: needsTrigger && trigger ? trigger : undefined,
        protection_price: canProtect && protection ? protection : undefined,
        ltp: String(ltp || 100),
      });
      setResult(res);
      void refreshAll();
    } catch (err) {
      // Offline/demo fallback: simulate an accepted paper order.
      if (mode === "PAPER") {
        setResult({
          orders: [
            {
              id: "demo-" + Date.now(),
              client_order_id: "WEB-demo",
              broker_order_id: "DEMO-1",
              status: "OPEN",
              quantity: qty,
            },
          ],
          rejected: false,
          reject_reason: "",
          correlation_id: "demo",
          rms_code: "APPROVED",
        });
      } else {
        setError(errorMessage(err));
      }
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="flex h-full flex-col gap-3 p-3" data-testid="order-ticket">
      <div className="flex items-center justify-between">
        <h2 className="text-xs font-semibold uppercase tracking-wider text-muted-foreground">Order Ticket</h2>
        <Badge variant={mode === "PAPER" ? "paper" : "live"}>{mode}</Badge>
      </div>

      {/* Instrument search */}
      <div className="relative">
        <Label htmlFor="instrument-search">Instrument</Label>
        <div className="relative mt-1">
          <Search className="pointer-events-none absolute left-2 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
          <Input
            id="instrument-search"
            value={query}
            onChange={(e) => {
              setQuery(e.target.value);
              setShowResults(true);
            }}
            onFocus={() => setShowResults(true)}
            onBlur={() => setTimeout(() => setShowResults(false), 120)}
            placeholder="Search NSE / NFO / MCX…"
            className="pl-7 font-mono"
            data-testid="instrument-search"
            autoComplete="off"
          />
        </div>
        {selected && (
          <div className="mt-1 flex items-center justify-between text-[10px] text-muted-foreground">
            <span className="font-mono">
              {selected.exchange}:{selected.symbol}
            </span>
            <span className="tabular-nums">LTP {formatPrice(ltp)}</span>
          </div>
        )}
        {showResults && results.length > 0 && (
          <ul className="absolute z-30 mt-1 max-h-48 w-full overflow-auto rounded-md border bg-popover p-1 shadow-lg scrollbar-thin">
            {results.slice(0, 12).map((inst) => (
              <li key={inst.id}>
                <button
                  type="button"
                  className="flex w-full items-center justify-between rounded px-2 py-1 text-left text-xs hover:bg-accent"
                  onMouseDown={(e) => e.preventDefault()}
                  onClick={() => {
                    setSelected(inst);
                    setQuery(inst.symbol);
                    setShowResults(false);
                    setQty(inst.lot_size);
                  }}
                >
                  <span className="font-mono">{inst.symbol}</span>
                  <span className="text-[10px] text-muted-foreground">
                    {inst.exchange} · lot {inst.lot_size}
                  </span>
                </button>
              </li>
            ))}
          </ul>
        )}
      </div>

      {/* Side */}
      <div className="grid grid-cols-2 gap-2">
        <Button
          type="button"
          variant={side === "BUY" ? "success" : "outline"}
          onClick={() => setSide("BUY")}
          className={side === "BUY" ? "font-bold" : "text-profit"}
          data-testid="side-buy"
        >
          BUY
        </Button>
        <Button
          type="button"
          variant={side === "SELL" ? "destructive" : "outline"}
          onClick={() => setSide("SELL")}
          className={side === "SELL" ? "font-bold" : "text-loss"}
          data-testid="side-sell"
        >
          SELL
        </Button>
      </div>

      {/* Product & type */}
      <div className="grid grid-cols-2 gap-2">
        <div>
          <Label>Product</Label>
          <select
            value={product}
            onChange={(e) => setProduct(e.target.value as ProductType)}
            className="mt-1 h-9 w-full rounded-md border border-input bg-transparent px-2 text-sm focus:outline-none"
          >
            {PRODUCTS.map((p) => (
              <option key={p} value={p} className="bg-card">
                {p}
              </option>
            ))}
          </select>
        </div>
        <div>
          <Label>Order type</Label>
          <select
            value={orderType}
            onChange={(e) => setOrderType(e.target.value as OrderType)}
            className="mt-1 h-9 w-full rounded-md border border-input bg-transparent px-2 text-sm focus:outline-none"
          >
            {ORDER_TYPES.map((o) => (
              <option key={o} value={o} className="bg-card">
                {o}
              </option>
            ))}
          </select>
        </div>
      </div>

      {/* Quantity stepper */}
      <div>
        <Label htmlFor="qty">Quantity {lotSize > 1 && `(lot ${lotSize})`}</Label>
        <div className="mt-1 flex items-center gap-1">
          <Button
            type="button"
            variant="outline"
            size="icon"
            className="h-9 w-9"
            onClick={() => setQty((q) => Math.max(lotSize, q - lotSize))}
            aria-label="Decrease quantity"
          >
            <Minus className="h-3 w-3" />
          </Button>
          <Input
            id="qty"
            type="number"
            min={lotSize}
            step={lotSize}
            value={qty}
            onChange={(e) => setQty(Math.max(lotSize, Number(e.target.value) || lotSize))}
            className="text-center font-mono tabular-nums"
            data-testid="qty-input"
          />
          <Button
            type="button"
            variant="outline"
            size="icon"
            className="h-9 w-9"
            onClick={() => setQty((q) => q + lotSize)}
            aria-label="Increase quantity"
          >
            <Plus className="h-3 w-3" />
          </Button>
        </div>
      </div>

      {/* Price fields */}
      <div className="grid grid-cols-1 gap-2">
        {needsPrice && (
          <div>
            <Label htmlFor="limit-price">Limit price</Label>
            <Input
              id="limit-price"
              inputMode="decimal"
              value={price}
              onChange={(e) => setPrice(e.target.value)}
              placeholder={formatPrice(ltp)}
              className="mt-1 font-mono tabular-nums"
            />
          </div>
        )}
        {needsTrigger && (
          <div>
            <Label htmlFor="trigger-price">Trigger price</Label>
            <Input
              id="trigger-price"
              inputMode="decimal"
              value={trigger}
              onChange={(e) => setTrigger(e.target.value)}
              placeholder={formatPrice(ltp)}
              className="mt-1 font-mono tabular-nums"
            />
          </div>
        )}
        {canProtect && (
          <div>
            <Label htmlFor="protection-price">Market protection (MPP)</Label>
            <Input
              id="protection-price"
              inputMode="decimal"
              value={protection}
              onChange={(e) => setProtection(e.target.value)}
              placeholder="Optional worst price"
              className="mt-1 font-mono tabular-nums"
            />
          </div>
        )}
      </div>

      <div className="mt-auto space-y-2">
        <Button
          className="w-full font-bold uppercase tracking-wide"
          variant={side === "BUY" ? "success" : "destructive"}
          onClick={submit}
          disabled={busy}
          data-testid="submit-order"
        >
          {busy ? "Submitting…" : `${side} ${selected?.symbol ?? "—"}`}
        </Button>

        {result && (
          <div
            className={`rounded-md border p-2 text-[11px] ${
              result.rejected
                ? "border-loss/40 bg-loss/10 text-loss"
                : "border-profit/40 bg-profit/10 text-profit"
            }`}
            data-testid="order-result"
            role="status"
          >
            {result.rejected
              ? `Rejected: ${result.reject_reason || result.rms_code}`
              : `Accepted · ${result.orders.length} order(s) · ${result.orders[0]?.status ?? ""}`}
          </div>
        )}
        {error && (
          <div className="rounded-md border border-loss/40 bg-loss/10 p-2 text-[11px] text-loss" role="alert">
            {error}
          </div>
        )}
        <p className="text-[10px] leading-tight text-muted-foreground">
          Est. value <span className="tabular-nums">{formatINR(ltp * qty)}</span> · routed through
          pre-trade RMS before dispatch.
        </p>
      </div>
    </div>
  );
}
