"use client";

import { create } from "zustand";

import {
  DEMO_USER_ID,
  demoAccounts,
  demoCandles,
  demoInstruments,
  demoLedger,
  demoOrders,
  demoPositions,
  demoTrades,
} from "@/lib/demo-data";
import { errorMessage, omsApi } from "@/lib/api";
import type {
  Account,
  Candle,
  Instrument,
  LedgerEntry,
  Order,
  Position,
  Trade,
  TradingMode,
} from "@/lib/types";

export type LoadState = "idle" | "loading" | "ready" | "demo" | "error";

interface TradingState {
  userId: string;
  mode: TradingMode;
  accounts: Account[];
  selectedAccountId: string | null;
  positions: Position[];
  orders: Order[];
  trades: Trade[];
  ledger: LedgerEntry[];
  instruments: Instrument[];
  candles: Candle[];
  candlesState: LoadState;
  dataState: LoadState;
  lastError: string | null;

  setMode: (mode: TradingMode) => void;
  setSelectedAccount: (id: string) => void;
  setCandles: (candles: Candle[]) => void;
  upsertCandle: (candle: Candle) => void;
  searchInstruments: (q: string) => Promise<Instrument[]>;
  refreshAll: () => Promise<void>;
  refreshPositions: () => Promise<void>;
}

export const useTradingStore = create<TradingState>((set, get) => ({
  userId: process.env.NEXT_PUBLIC_DEMO_USER_ID ?? DEMO_USER_ID,
  mode: "PAPER",
  accounts: demoAccounts,
  selectedAccountId: demoAccounts[0]?.id ?? null,
  positions: demoPositions,
  orders: demoOrders,
  trades: demoTrades,
  ledger: demoLedger,
  instruments: demoInstruments,
  candles: demoCandles(),
  candlesState: "demo",
  dataState: "demo",
  lastError: null,

  setMode: (mode) => set({ mode }),

  setSelectedAccount: (id) => {
    set({ selectedAccountId: id });
    void get().refreshAll();
  },

  setCandles: (candles) => set({ candles, candlesState: "ready" }),

  upsertCandle: (candle) => {
    const current = get().candles;
    const last = current[current.length - 1];
    if (last && last.time === candle.time) {
      set({ candles: [...current.slice(0, -1), candle] });
      return;
    }
    if (!last || candle.time > last.time) {
      set({ candles: [...current.slice(-499), candle] });
    }
  },

  searchInstruments: async (q) => {
    try {
      const res = await omsApi.instruments(q);
      set({ instruments: res.instruments });
      return res.instruments;
    } catch {
      const filtered = demoInstruments.filter(
        (i) =>
          i.symbol.toLowerCase().includes(q.toLowerCase()) ||
          (i.underlying ?? "").toLowerCase().includes(q.toLowerCase()),
      );
      set({ instruments: filtered });
      return filtered;
    }
  },

  refreshAll: async () => {
    const { selectedAccountId, userId } = get();
    set({ dataState: "loading", lastError: null });
    try {
      const accounts = await omsApi.accounts(userId || undefined);
      const accountId = selectedAccountId ?? accounts.accounts[0]?.id;
      if (!accountId) throw new Error("no trading accounts");
      const [positions, orders, trades, ledger] = await Promise.all([
        omsApi.positions(accountId),
        omsApi.orders(accountId),
        omsApi.trades(accountId),
        omsApi.ledger(accountId),
      ]);
      set({
        accounts: accounts.accounts,
        selectedAccountId: accountId,
        positions: positions.positions,
        orders: orders.orders,
        trades: trades.trades,
        ledger: ledger.entries,
        dataState: "ready",
      });
    } catch (err) {
      // Keep demo data so the terminal stays usable offline.
      set({ dataState: "demo", lastError: errorMessage(err) });
    }
  },

  refreshPositions: async () => {
    const { selectedAccountId } = get();
    if (!selectedAccountId) return;
    try {
      const res = await omsApi.positions(selectedAccountId);
      set({ positions: res.positions });
    } catch {
      // offline: keep current data
    }
  },
}));

export function selectSelectedAccount(state: TradingState): Account | undefined {
  return state.accounts.find((a) => a.id === state.selectedAccountId);
}
