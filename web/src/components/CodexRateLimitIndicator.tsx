import React, { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useI18n } from "../i18n";
import { protectedAPIReady } from "../services/api";
import { bootstrapService } from "../services/bootstrap";
import { sessionService } from "../services/session";
import {
  consumeCodexRateLimitReset,
  fetchCodexRateLimits,
  type CodexRateLimitStatus,
} from "../services/codexRateLimits";

type Props = {
  agent: string;
};

function remainingPercent(status: CodexRateLimitStatus | null): number | null {
  const used = status?.weekly?.used_percent;
  if (typeof used !== "number" || !Number.isFinite(used)) return null;
  return Math.max(0, Math.min(100, Math.round(100 - used)));
}

function formatResetTime(unixSeconds: number | undefined): string {
  if (!unixSeconds) return "";
  return new Intl.DateTimeFormat(undefined, {
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  }).format(new Date(unixSeconds * 1000));
}

function formatResetCountdown(unixSeconds: number | undefined, nowMs: number): string {
  if (!unixSeconds) return "";
  const diffMs = unixSeconds * 1000 - nowMs;
  if (diffMs <= 0) return "";
  const remainingMinutes = Math.max(1, Math.ceil(diffMs / 60_000));
  const days = Math.floor(remainingMinutes / (24 * 60));
  const hours = Math.floor((remainingMinutes % (24 * 60)) / 60);
  const minutes = remainingMinutes % 60;
  if (days > 0) return `${days}d·${hours}h`;
  if (hours > 0) return `${hours}h·${minutes}m`;
  return `${minutes}m`;
}

export function CodexRateLimitIndicator({ agent }: Props) {
  const { t } = useI18n();
  const [status, setStatus] = useState<CodexRateLimitStatus | null>(null);
  const [loading, setLoading] = useState(false);
  const [confirmOpen, setConfirmOpen] = useState(false);
  const [resetting, setResetting] = useState(false);
  const [resetOutcome, setResetOutcome] = useState("");
  const [error, setError] = useState("");
  const [nowMs, setNowMs] = useState(() => Date.now());
  const [apiReady, setAPIReady] = useState(protectedAPIReady);
  const requestRef = useRef(0);
  const idempotencyKeyRef = useRef("");

  const normalizedAgent = agent.trim().toLowerCase();
  const active = normalizedAgent === "codex";

  const refresh = async () => {
    if (!active || !apiReady) return;
    const request = ++requestRef.current;
    setLoading(true);
    setError("");
    try {
      const next = await fetchCodexRateLimits(agent);
      if (request !== requestRef.current) return;
      setStatus(next);
      setNowMs(Date.now());
    } catch (err) {
      if (request !== requestRef.current) return;
      setError(String((err as Error)?.message || t("codexLimit.loadFailed")));
      setStatus(null);
    } finally {
      if (request === requestRef.current) setLoading(false);
    }
  };

  useEffect(() => {
    return bootstrapService.subscribe(() => {
      setAPIReady(protectedAPIReady());
    });
  }, []);

  useEffect(() => {
    if (!active) {
      requestRef.current += 1;
      setLoading(false);
      setStatus(null);
      setError("");
      setConfirmOpen(false);
      return;
    }
    if (!apiReady) return;
    void refresh();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active, agent, apiReady]);

  useEffect(() => {
    if (!active || !apiReady) return;
    return sessionService.subscribeEvents((event) => {
      if (event.type !== "codex.rate_limits.updated") return;
      const payload = event.payload as { agent?: unknown; status?: unknown } | undefined;
      const eventAgent = typeof payload?.agent === "string" ? payload.agent.trim().toLowerCase() : "";
      if (eventAgent && eventAgent !== normalizedAgent) return;
      const next = payload?.status as CodexRateLimitStatus | undefined;
      if (!next || typeof next !== "object") return;
      setStatus(next);
      setError("");
      setNowMs(Date.now());
    });
  }, [active, apiReady, normalizedAgent]);

  useEffect(() => {
    if (!confirmOpen) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape" && !resetting) setConfirmOpen(false);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [confirmOpen, resetting]);

  useEffect(() => {
    if (!status?.weekly?.resets_at) return;
    setNowMs(Date.now());
    const timer = window.setInterval(() => setNowMs(Date.now()), 60_000);
    return () => window.clearInterval(timer);
  }, [status?.weekly?.resets_at]);

  const remaining = remainingPercent(status);
  const resetCount = Math.max(0, status?.reset_credits?.available_count ?? 0);
  const resetTime = formatResetTime(status?.weekly?.resets_at);
  const resetCountdown = formatResetCountdown(status?.weekly?.resets_at, nowMs);
  const canReset = resetCount > 0 && !loading;
  const firstCredit = useMemo(
    () => status?.reset_credits?.credits?.find((credit) => credit.status === "available") || status?.reset_credits?.credits?.[0],
    [status],
  );

  if (!active || !apiReady) return null;
  if (!status?.uses_chatgpt_plan) return null;

  const handleReset = async () => {
    if (!canReset || resetting) return;
    if (!idempotencyKeyRef.current) idempotencyKeyRef.current = crypto.randomUUID();
    setResetting(true);
    setError("");
    setResetOutcome("");
    try {
      const result = await consumeCodexRateLimitReset(
        idempotencyKeyRef.current,
        firstCredit?.id,
        agent,
      );
      setStatus(result.status);
      setNowMs(Date.now());
      setResetOutcome(result.outcome);
      idempotencyKeyRef.current = "";
      if (result.outcome === "reset" || result.outcome === "alreadyRedeemed") {
        setConfirmOpen(false);
      }
    } catch (err) {
      setError(String((err as Error)?.message || t("codexLimit.resetFailed")));
    } finally {
      setResetting(false);
    }
  };

  const modal = confirmOpen && typeof document !== "undefined" ? createPortal(
    <div
      role="presentation"
      onMouseDown={(event) => {
        if (event.target === event.currentTarget && !resetting) setConfirmOpen(false);
      }}
      style={{
        position: "fixed",
        inset: 0,
        zIndex: 10050,
        display: "grid",
        placeItems: "center",
        padding: "20px",
        background: "rgba(15, 23, 42, 0.44)",
        backdropFilter: "blur(5px)",
      }}
    >
      <div
        role="dialog"
        aria-modal="true"
        aria-labelledby="codex-reset-title"
        style={{
          width: "min(390px, calc(100vw - 32px))",
          borderRadius: "16px",
          border: "1px solid var(--panel-border)",
          background: "var(--panel-bg)",
          boxShadow: "0 24px 70px rgba(15, 23, 42, 0.28)",
          padding: "20px",
        }}
      >
        <div>
          <div style={{ minWidth: 0 }}>
            <h2 id="codex-reset-title" style={{ margin: 0, fontSize: "16px", lineHeight: 1.35, color: "var(--text-primary)" }}>{t("codexLimit.confirmTitle")}</h2>
            <p style={{ margin: "7px 0 0", fontSize: "13px", lineHeight: 1.6, color: "var(--text-secondary)" }}>
              {t("codexLimit.confirmDescription", { count: resetCount })}
            </p>
            {firstCredit?.description ? <p style={{ margin: "8px 0 0", fontSize: "12px", lineHeight: 1.5, color: "var(--text-secondary)" }}>{firstCredit.description}</p> : null}
          </div>
        </div>
        {resetOutcome === "nothingToReset" ? <div style={{ marginTop: "14px", padding: "9px 11px", borderRadius: "9px", background: "rgba(245, 158, 11, 0.10)", color: "#b45309", fontSize: "12px" }}>{t("codexLimit.nothingToReset")}</div> : null}
        {resetOutcome === "noCredit" ? <div style={{ marginTop: "14px", padding: "9px 11px", borderRadius: "9px", background: "rgba(220, 38, 38, 0.09)", color: "#dc2626", fontSize: "12px" }}>{t("codexLimit.noCredit")}</div> : null}
        {error ? <div style={{ marginTop: "14px", padding: "9px 11px", borderRadius: "9px", background: "rgba(220, 38, 38, 0.09)", color: "#dc2626", fontSize: "12px", overflowWrap: "anywhere" }}>{error}</div> : null}
        <div style={{ display: "flex", justifyContent: "flex-end", gap: "8px", marginTop: "18px" }}>
          <button type="button" onClick={() => setConfirmOpen(false)} disabled={resetting} autoFocus style={{ height: "34px", padding: "0 14px", borderRadius: "9px", border: "1px solid var(--panel-border)", background: "transparent", color: "var(--text-primary)", cursor: resetting ? "not-allowed" : "pointer", fontWeight: 650 }}>{t("common.cancel")}</button>
          <button type="button" onClick={() => void handleReset()} disabled={resetting || !canReset} style={{ height: "34px", padding: "0 14px", borderRadius: "9px", border: "none", background: "#b45309", color: "#fff", cursor: resetting ? "wait" : "pointer", fontWeight: 750, opacity: resetting || !canReset ? 0.55 : 1 }}>{resetting ? t("codexLimit.resetting") : t("codexLimit.confirmAction")}</button>
        </div>
      </div>
    </div>,
    document.body,
  ) : null;

  return (
    <>
      <div style={{ display: "inline-flex", flex: "0 0 auto", alignItems: "flex-end", gap: "5px" }}>
        <div title={resetTime ? t("codexLimit.weeklyTitleWithReset", { percent: remaining ?? "—", time: resetTime }) : t("codexLimit.weeklyTitle", { percent: remaining ?? "—" })} style={{ display: "inline-flex", alignItems: "center", height: "20px", padding: "0 8px", borderRadius: "999px", border: "1px solid rgba(37, 99, 235, 0.24)", background: "linear-gradient(rgba(37, 99, 235, 0.10), rgba(37, 99, 235, 0.10)), var(--mobile-overlay-bg)", color: "#2563eb", fontSize: "11px", fontWeight: 700, lineHeight: 1, whiteSpace: "nowrap" }}>
          {t("codexLimit.weekly")} {loading && remaining === null ? "··" : remaining === null ? "—" : `${remaining}%`}
        </div>
        <button type="button" className="mindfs-overlay-pill-btn" disabled={!canReset} onClick={() => { setResetOutcome(""); setError(""); setConfirmOpen(true); }} title={canReset ? t("codexLimit.resetAvailable", { count: resetCount }) : error || t("codexLimit.resetUnavailable")} aria-label={canReset ? t("codexLimit.resetAvailable", { count: resetCount }) : t("codexLimit.resetUnavailable")} style={{ ...({ "--pill-color": "#b45309", "--pill-tint": "#f59e0b" } as React.CSSProperties), display: "inline-flex", alignItems: "center", height: "20px", padding: "0 8px", borderRadius: "999px", fontSize: "11px", fontWeight: 700, lineHeight: 1, whiteSpace: "nowrap", cursor: canReset ? "pointer" : "default" }}>
          {t("codexLimit.reset")} {loading && !status ? "·" : resetCount}{resetCountdown ? ` · ${resetCountdown}` : ""}
        </button>
      </div>
      {modal}
    </>
  );
}
