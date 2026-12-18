"use client";

import { useEffect, useState } from "react";

import { api } from "@/lib/api";
import type { User } from "@/lib/types";

export interface UserState {
  user: User | null;
  googleConfigured: boolean;
  loading: boolean;
}

export function useUser(): UserState {
  const [state, setState] = useState<UserState>({ user: null, googleConfigured: false, loading: true });
  useEffect(() => {
    let alive = true;
    api
      .me()
      .then((res) => {
        if (alive) setState({ user: res.user, googleConfigured: res.googleConfigured, loading: false });
      })
      .catch(() => {
        if (alive) setState((s) => ({ ...s, loading: false }));
      });
    return () => {
      alive = false;
    };
  }, []);
  return state;
}
