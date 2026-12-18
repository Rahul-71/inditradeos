"use client";

import { Badge } from "@/components/ui/badge";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { formatDateTime, formatINR, formatPrice, formatQty, pnlClass } from "@/lib/format";
import { useTradingStore } from "@/stores/trading-store";

function statusVariant(status: string) {
  switch (status) {
    case "FILLED":
      return "profit" as const;
    case "REJECTED":
    case "RISK_REJECTED":
      return "loss" as const;
    case "OPEN":
    case "PARTIALLY_FILLED":
    case "PENDING_SUBMIT":
      return "paper" as const;
    case "CANCELLED":
    case "EXPIRED":
      return "muted" as const;
    default:
      return "secondary" as const;
  }
}

export function BottomDock() {
  const positions = useTradingStore((s) => s.positions);
  const orders = useTradingStore((s) => s.orders);
  const trades = useTradingStore((s) => s.trades);
  const ledger = useTradingStore((s) => s.ledger);

  const openOrders = orders.filter((o) =>
    ["OPEN", "PARTIALLY_FILLED", "PENDING_SUBMIT", "CREATED"].includes(o.status),
  );

  return (
    <div className="flex h-full min-h-0 flex-col" data-testid="bottom-dock">
      <Tabs defaultValue="positions" className="flex h-full min-h-0 flex-col">
        <div className="flex items-center gap-3 border-b border-border px-3 py-1.5">
          <TabsList>
            <TabsTrigger value="positions">Positions ({positions.length})</TabsTrigger>
            <TabsTrigger value="orders">Open Orders ({openOrders.length})</TabsTrigger>
            <TabsTrigger value="tradebook">Tradebook</TabsTrigger>
            <TabsTrigger value="ledger">Dummy ₹ Ledger</TabsTrigger>
          </TabsList>
        </div>

        <div className="min-h-0 flex-1 overflow-auto scrollbar-thin">
          <TabsContent value="positions" className="m-0">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Symbol</TableHead>
                  <TableHead>Product</TableHead>
                  <TableHead className="text-right">Net Qty</TableHead>
                  <TableHead className="text-right">Avg</TableHead>
                  <TableHead className="text-right">LTP</TableHead>
                  <TableHead className="text-right">Unrealized</TableHead>
                  <TableHead className="text-right">Realized</TableHead>
                  <TableHead className="text-right">Margin</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {positions.map((p) => (
                  <TableRow key={`${p.instrument_id}-${p.product_type}`}>
                    <TableCell className="font-mono">{p.symbol}</TableCell>
                    <TableCell>
                      <Badge variant="secondary">{p.product_type}</Badge>
                    </TableCell>
                    <TableCell className={`text-right ${p.net_quantity >= 0 ? "text-profit" : "text-loss"}`}>
                      {formatQty(p.net_quantity)}
                    </TableCell>
                    <TableCell className="text-right">{formatPrice(p.avg_price)}</TableCell>
                    <TableCell className="text-right">{formatPrice(p.last_price)}</TableCell>
                    <TableCell className={`text-right ${pnlClass(p.unrealized_pnl)}`}>
                      {formatINR(p.unrealized_pnl)}
                    </TableCell>
                    <TableCell className={`text-right ${pnlClass(p.realized_pnl)}`}>
                      {formatINR(p.realized_pnl)}
                    </TableCell>
                    <TableCell className="text-right text-muted-foreground">
                      {formatINR(p.margin_blocked)}
                    </TableCell>
                  </TableRow>
                ))}
                {positions.length === 0 && <EmptyRow colSpan={8} text="No open positions" />}
              </TableBody>
            </Table>
          </TabsContent>

          <TabsContent value="orders" className="m-0">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Time</TableHead>
                  <TableHead>Symbol</TableHead>
                  <TableHead>Side</TableHead>
                  <TableHead>Type</TableHead>
                  <TableHead className="text-right">Qty / Filled</TableHead>
                  <TableHead className="text-right">Price</TableHead>
                  <TableHead>Status</TableHead>
                  <TableHead>Source</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {openOrders.map((o) => (
                  <TableRow key={o.id}>
                    <TableCell className="text-muted-foreground">{formatDateTime(o.created_at)}</TableCell>
                    <TableCell className="font-mono">{o.symbol}</TableCell>
                    <TableCell className={o.side === "BUY" ? "text-profit" : "text-loss"}>{o.side}</TableCell>
                    <TableCell>{o.order_type}</TableCell>
                    <TableCell className="text-right">
                      {o.quantity} / {o.filled_quantity}
                    </TableCell>
                    <TableCell className="text-right">
                      {formatPrice(o.price !== "0" ? o.price : o.protection_price)}
                    </TableCell>
                    <TableCell>
                      <Badge variant={statusVariant(o.status)}>{o.status}</Badge>
                    </TableCell>
                    <TableCell className="text-muted-foreground">{o.source}</TableCell>
                  </TableRow>
                ))}
                {openOrders.length === 0 && <EmptyRow colSpan={8} text="No open orders" />}
              </TableBody>
            </Table>
          </TabsContent>

          <TabsContent value="tradebook" className="m-0">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Time</TableHead>
                  <TableHead>Symbol</TableHead>
                  <TableHead>Side</TableHead>
                  <TableHead className="text-right">Qty</TableHead>
                  <TableHead className="text-right">Price</TableHead>
                  <TableHead className="text-right">Gross</TableHead>
                  <TableHead className="text-right">Charges</TableHead>
                  <TableHead className="text-right">Net Cash</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {trades.map((t) => (
                  <TableRow key={t.id}>
                    <TableCell className="text-muted-foreground">{formatDateTime(t.filled_at)}</TableCell>
                    <TableCell className="font-mono">{t.symbol}</TableCell>
                    <TableCell className={t.side === "BUY" ? "text-profit" : "text-loss"}>{t.side}</TableCell>
                    <TableCell className="text-right">{formatQty(t.quantity)}</TableCell>
                    <TableCell className="text-right">{formatPrice(t.price)}</TableCell>
                    <TableCell className="text-right">{formatINR(t.gross_value)}</TableCell>
                    <TableCell className="text-right text-muted-foreground">{formatINR(t.total_charges)}</TableCell>
                    <TableCell className={`text-right ${pnlClass(t.net_cash_flow)}`}>{formatINR(t.net_cash_flow)}</TableCell>
                  </TableRow>
                ))}
                {trades.length === 0 && <EmptyRow colSpan={8} text="No trades yet" />}
              </TableBody>
            </Table>
          </TabsContent>

          <TabsContent value="ledger" className="m-0">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Time</TableHead>
                  <TableHead>Type</TableHead>
                  <TableHead className="text-right">Amount</TableHead>
                  <TableHead className="text-right">Balance After</TableHead>
                  <TableHead>Description</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {ledger.map((e) => (
                  <TableRow key={e.id}>
                    <TableCell className="text-muted-foreground">{formatDateTime(e.created_at)}</TableCell>
                    <TableCell>
                      <Badge variant="secondary">{e.entry_type}</Badge>
                    </TableCell>
                    <TableCell className={`text-right ${pnlClass(e.amount)}`}>{formatINR(e.amount)}</TableCell>
                    <TableCell className="text-right">{formatINR(e.balance_after)}</TableCell>
                    <TableCell className="text-muted-foreground">{e.description}</TableCell>
                  </TableRow>
                ))}
                {ledger.length === 0 && <EmptyRow colSpan={5} text="No ledger entries" />}
              </TableBody>
            </Table>
          </TabsContent>
        </div>
      </Tabs>
    </div>
  );
}

function EmptyRow({ colSpan, text }: { colSpan: number; text: string }) {
  return (
    <TableRow>
      <TableCell colSpan={colSpan} className="py-6 text-center text-muted-foreground">
        {text}
      </TableCell>
    </TableRow>
  );
}
