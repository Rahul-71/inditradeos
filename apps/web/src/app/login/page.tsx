"use client";

import { useRouter, useSearchParams } from "next/navigation";
import { Suspense, useState } from "react";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { TextInput } from "@/components/ui/text-input";
import { api, errorMessage } from "@/lib/api";
import { useUser } from "@/lib/use-user";

function LoginForm() {
  const router = useRouter();
  const params = useSearchParams();
  const { googleConfigured } = useUser();
  const [tab, setTab] = useState<"signin" | "signup">("signin");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(params.get("error"));
  const [notice, setNotice] = useState<string | null>(null);

  const submit = async () => {
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      if (tab === "signin") {
        await api.login(email, password);
      } else {
        await api.register(email, password, displayName || undefined);
      }
      router.push("/market");
      router.refresh();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="grid-glow flex min-h-screen items-center justify-center p-6">
      <Card className="w-full max-w-md">
        <CardHeader>
          <div className="mb-2 flex items-center gap-2">
            <span className="flex h-9 w-9 items-center justify-center rounded bg-profit/15 font-mono text-base font-black text-profit">
              इ
            </span>
            <span className="text-lg font-semibold tracking-tight">
              IndiTrade<span className="text-profit">OS</span>
            </span>
          </div>
          <CardTitle>{tab === "signin" ? "Sign in" : "Create your account"}</CardTitle>
          <CardDescription>
            Paper trading starts with a Dummy ₹ wallet. Use a broker connection only when you want live
            prices.
          </CardDescription>
        </CardHeader>
        <CardContent className="space-y-4">
          <div className="grid grid-cols-2 gap-1 rounded-md bg-muted p-1">
            {(["signin", "signup"] as const).map((t) => (
              <button
                key={t}
                type="button"
                onClick={() => setTab(t)}
                className={`rounded-sm px-3 py-1.5 text-xs font-medium transition-colors ${
                  tab === t ? "bg-background text-foreground shadow-sm" : "text-muted-foreground"
                }`}
              >
                {t === "signin" ? "Sign in" : "Sign up"}
              </button>
            ))}
          </div>

          {tab === "signup" && (
            <TextInput label="Display name" hideLabel={false} value={displayName} onChange={setDisplayName} placeholder="Rahul" />
          )}
          <TextInput label="Email" hideLabel={false} value={email} onChange={setEmail} type="email" placeholder="you@example.com" isRequired />
          <TextInput label="Password" hideLabel={false} value={password} onChange={setPassword} type="password" placeholder="At least 8 characters" isRequired />

          {error && <p className="text-xs text-loss" role="alert">{error}</p>}
          {notice && <p className="text-xs text-muted-foreground">{notice}</p>}

          <Button
            variant="primary"
            label={tab === "signin" ? "Sign in" : "Create account"}
            onClick={() => void submit()}
            isDisabled={busy || !email || !password}
            isLoading={busy}
            width="100%"
            className="w-full"
          >
            {tab === "signin" ? "Sign in" : "Create account"}
          </Button>

          <div className="flex items-center gap-3">
            <span className="h-px flex-1 bg-border" />
            <span className="text-[10px] uppercase tracking-wider text-muted-foreground">or</span>
            <span className="h-px flex-1 bg-border" />
          </div>

          <Button
            variant="secondary"
            label="Continue with Google"
            onClick={() => {
              if (!googleConfigured) {
                setNotice("Google sign-in is not configured on this deployment (GOOGLE_CLIENT_ID/SECRET).");
                return;
              }
              window.location.href = "/api/auth/google";
            }}
            width="100%"
            className="w-full"
          >
            Continue with Google
          </Button>
          {!googleConfigured && (
            <p className="text-[10px] text-muted-foreground">
              Google sign-in becomes available once GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET are set.
            </p>
          )}
        </CardContent>
      </Card>
    </div>
  );
}

export default function LoginPage() {
  return (
    <Suspense>
      <LoginForm />
    </Suspense>
  );
}
