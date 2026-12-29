import React, { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useI18n } from "../i18n";
import { protectedAPIReady } from "../services/api";
import { bootstrapService } from "../services/bootstrap";
import {
  fetchAntigravityQuota,
  type AntigravityQuotaBucket,
  type AntigravityQuotaGroup,
  type AntigravityQuotaStatus,
} from "../services/antigravityQuota";

const FOCUS_REFRESH_MAX_AGE_MS = 60 * 1000;
const RESET_REFRESH_GRACE_MS = 5_000;
// The upstream quota snapshot can lag behind the advertised reset time, so
// keep polling briefly when a fetched bucket still carries an elapsed reset.
const RESET_RETRY_INTERVAL_MS = 5_000;
const RESET_RETRY_MAX_ATTEMPTS = 36;
const MAX_TIMEOUT_DELAY_MS = 2_147_000_000;
const THIRD_PARTY_MODEL_PATTERN = /(claude|gpt|openai|anthropic|\bo1\b|\bo3\b|\bo4\b)/i;

type Props = {
  agent: string;
  model?: string;
  refreshToken?: number;
  compact?: boolean;
  onStatusChange?: (status: AntigravityQuotaStatus | null) => void;
};

function isAntigravityAgentName(agent: string): boolean {
  return agent.trim().toLowerCase() === "antigravity";
}

function isThirdPartyAntigravityModel(model?: string): boolean {
  return THIRD_PARTY_MODEL_PATTERN.test((model || "").trim());
}

export function buildAntigravityQuotaLoadingSizer({
  model,
  fiveHourShort,
  weeklyShort,
}: {
  model?: string;
  fiveHourShort: string;
  weeklyShort: string;
}): string {
  const prefix = isThirdPartyAntigravityModel(model) ? "Claude/GPT " : "";
  return `${prefix}${fiveHourShort} 99% · ${weeklyShort} 99%`;
}

function bucketPercent(bucket: AntigravityQuotaBucket | undefined): number | null {
  if (!bucket) return null;
  if (typeof bucket.remaining_percent === "number" && Number.isFinite(bucket.remaining_percent)) {
    return Math.max(0, Math.min(100, Math.round(bucket.remaining_percent)));
  }
  if (typeof bucket.remaining_fraction === "number" && Number.isFinite(bucket.remaining_fraction)) {
    return Math.max(0, Math.min(100, Math.round(bucket.remaining_fraction * 100)));
  }
  return null;
}

function findBucketByWindow(
  buckets: AntigravityQuotaBucket[] | undefined,
  windowName: "5h" | "weekly",
): AntigravityQuotaBucket | undefined {
  if (!buckets?.length) return undefined;
  return buckets.find((bucket) => {
    const w = (bucket.window || "").trim().toLowerCase();
    const id = (bucket.id || "").trim().toLowerCase();
    const name = (bucket.name || "").trim().toLowerCase();
    if (windowName === "5h") {
      return w === "5h" || id.endsWith("-5h") || name.includes("five hour") || name.includes("5-hour");
    }
    return w === "weekly" || id.endsWith("-weekly") || name.includes("weekly");
  });
}

export function selectPrimaryAntigravityGroup(
  groups: AntigravityQuotaGroup[] | undefined,
  model?: string,
): AntigravityQuotaGroup | null {
  if (!groups?.length) return null;
  const normalizedModel = (model || "").trim().toLowerCase();
  if (normalizedModel) {
    const wantsThirdParty = isThirdPartyAntigravityModel(normalizedModel);
    const wantsGemini = /(gemini|orchestrator|neon|carbon|hydrogen|helium)/i.test(normalizedModel);
    if (wantsThirdParty) {
      const match = groups.find((group) => {
        const text = `${group.name} ${group.description || ""}`.toLowerCase();
        const has3pBucket = (group.buckets || []).some((bucket) => (bucket.id || "").toLowerCase().startsWith("3p-"));
        return text.includes("claude") || text.includes("gpt") || has3pBucket;
      });
      if (match) return match;
    }
    if (wantsGemini) {
      const match = groups.find((group) => {
        const text = `${group.name} ${group.description || ""}`.toLowerCase();
        const hasGeminiBucket = (group.buckets || []).some((bucket) => (bucket.id || "").toLowerCase().startsWith("gemini-"));
        return text.includes("gemini") || hasGeminiBucket;
      });
      if (match) return match;
    }
  }
  return groups[0];
}

function shortGroupPrefix(group: AntigravityQuotaGroup | null, totalGroups: number): string {
  if (!group || totalGroups <= 1) return "";
  const lower = group.name.trim().toLowerCase();
  if (lower.includes("claude") || lower.includes("gpt")) return "Claude/GPT";
  return "";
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

// Returns the earliest reset timestamp that is already in the past, which
// means the fetched quota snapshot has not rolled over yet.
export function findOverdueResetAt(status: AntigravityQuotaStatus | null, nowMs: number): number {
  let earliest = 0;
  for (const group of status?.groups || []) {
    for (const bucket of group.buckets || []) {
      const ts = bucket.resets_at || 0;
      if (ts <= 0 || ts * 1000 > nowMs) continue;
      if (earliest === 0 || ts < earliest) earliest = ts;
    }
  }
  return earliest;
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

function toneForPercent(percent: number | null): {
  color: string;
  border: string;
  background: string;
  bar: string;
} {
  if (percent !== null && percent <= 5) {
    return {
      color: "#dc2626",
      border: "1px solid rgba(220, 38, 38, 0.28)",
      background: "linear-gradient(rgba(220, 38, 38, 0.10), rgba(220, 38, 38, 0.10)), var(--mobile-overlay-bg)",
      bar: "#dc2626",
    };
  }
  if (percent !== null && percent <= 20) {
    return {
      color: "#b45309",
      border: "1px solid rgba(180, 83, 9, 0.26)",
      background: "linear-gradient(rgba(245, 158, 11, 0.10), rgba(245, 158, 11, 0.10)), var(--mobile-overlay-bg)",
      bar: "#d97706",
    };
  }
  return {
    color: "#2563eb",
    border: "1px solid rgba(37, 99, 235, 0.22)",
    background: "linear-gradient(rgba(37, 99, 235, 0.10), rgba(37, 99, 235, 0.10)), var(--mobile-overlay-bg)",
    bar: "#2563eb",
  };
}

export function AntigravityQuotaIndicator({ agent, model = "", refreshToken = 0, compact = false, onStatusChange }: Props) {
  const { t } = useI18n();
  const [status, setStatus] = useState<AntigravityQuotaStatus | null>(null);
  const [loading, setLoading] = useState(false);
  const [settledAgent, setSettledAgent] = useState("");
  const [open, setOpen] = useState(false);
  const [error, setError] = useState("");
  const [nowMs, setNowMs] = useState(() => Date.now());
  const [apiReady, setAPIReady] = useState(protectedAPIReady);
  const requestRef = useRef(0);
  const activeRequestsRef = useRef(0);
  const lastSuccessfulFetchAtRef = useRef(0);
  const lastTriggeredResetAtRef = useRef(0);
  const pendingExpiryResetAtRef = useRef(0);

  const normalizedAgent = agent.trim().toLowerCase();
  const active = isAntigravityAgentName(agent);

  const refresh = async (forceRefresh = false) => {
    if (!active || !apiReady) return;
    const request = ++requestRef.current;
    activeRequestsRef.current += 1;
    setLoading(true);
    setError("");
    try {
      const next = await fetchAntigravityQuota(agent, { refresh: forceRefresh });
      if (request !== requestRef.current) return;
      lastSuccessfulFetchAtRef.current = Date.now();
      setStatus(next);
      onStatusChange?.(next);
    } catch (err) {
      if (request !== requestRef.current) return;
      setError(String((err as Error)?.message || t("antigravityQuota.loadFailed")));
      if (!forceRefresh) {
        setStatus(null);
        onStatusChange?.(null);
      }
    } finally {
      activeRequestsRef.current = Math.max(0, activeRequestsRef.current - 1);
      if (request === requestRef.current) {
        setLoading(false);
        setSettledAgent(normalizedAgent);
      }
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
      lastSuccessfulFetchAtRef.current = 0;
      lastTriggeredResetAtRef.current = 0;
      pendingExpiryResetAtRef.current = 0;
      setLoading(false);
      setSettledAgent("");
      setStatus(null);
      setError("");
      setOpen(false);
      onStatusChange?.(null);
      return;
    }
    if (!apiReady) return;
    void refresh(true);
    // Keep message_done-triggered refresh alongside focus staleness checks.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active, agent, apiReady, refreshToken]);

  useEffect(() => {
    if (!active || !apiReady) return;
    const maybeRefreshOnReturn = () => {
      if (typeof document !== "undefined" && document.visibilityState === "hidden") return;
      const age = Date.now() - lastSuccessfulFetchAtRef.current;
      if (age < FOCUS_REFRESH_MAX_AGE_MS || activeRequestsRef.current > 0) return;
      void refresh(true);
    };
    window.addEventListener("focus", maybeRefreshOnReturn);
    document.addEventListener("visibilitychange", maybeRefreshOnReturn);
    return () => {
      window.removeEventListener("focus", maybeRefreshOnReturn);
      document.removeEventListener("visibilitychange", maybeRefreshOnReturn);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active, agent, apiReady]);

  const overdueResetAt = useMemo(() => findOverdueResetAt(status, Date.now()), [status]);

  useEffect(() => {
    if (!active || !apiReady || !overdueResetAt) return;
    let cancelled = false;
    let attempts = 0;
    let timer: number | undefined;

    const scheduleNext = () => {
      if (cancelled || attempts >= RESET_RETRY_MAX_ATTEMPTS) return;
      attempts += 1;
      timer = window.setTimeout(() => {
        if (cancelled) return;
        if (activeRequestsRef.current > 0) {
          scheduleNext();
          return;
        }
        void refresh(true);
        scheduleNext();
      }, RESET_RETRY_INTERVAL_MS);
    };

    scheduleNext();
    return () => {
      cancelled = true;
      if (timer !== undefined) window.clearTimeout(timer);
    };
    // Poll until the fetched quota no longer reports an elapsed reset
    // boundary. The effect only re-runs when the overdue boundary changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active, agent, apiReady, overdueResetAt]);

  useEffect(() => {
    if (!open) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") setOpen(false);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open]);

  const hasAnyReset = useMemo(
    () => (status?.groups || []).some((group) => (group.buckets || []).some((bucket) => Boolean(bucket.resets_at))),
    [status?.groups],
  );

  const nextResetAt = useMemo(() => {
    const fetchedAtMs = lastSuccessfulFetchAtRef.current;
    let earliest = 0;
    for (const group of status?.groups || []) {
      for (const bucket of group.buckets || []) {
        const ts = bucket.resets_at || 0;
        if (ts <= 0) continue;
        if (ts <= lastTriggeredResetAtRef.current) continue;
        if (fetchedAtMs > 0 && ts * 1000 <= fetchedAtMs) continue;
        if (earliest === 0 || ts < earliest) {
          earliest = ts;
        }
      }
    }
    return earliest;
  }, [status]);

  useEffect(() => {
    if (!hasAnyReset) return;
    setNowMs(Date.now());
    const timer = window.setInterval(() => setNowMs(Date.now()), 60_000);
    return () => window.clearInterval(timer);
  }, [hasAnyReset]);

  useEffect(() => {
    if (!active || !apiReady || !nextResetAt) return;
    if (nextResetAt <= lastTriggeredResetAtRef.current) return;
    const fetchedAtMs = lastSuccessfulFetchAtRef.current;
    if (fetchedAtMs > 0 && nextResetAt * 1000 <= fetchedAtMs) return;

    let timer: number | undefined;
    const triggerRefresh = () => {
      if (activeRequestsRef.current > 0) return;
      if (typeof document !== "undefined" && document.visibilityState === "hidden") {
        pendingExpiryResetAtRef.current = nextResetAt;
        return;
      }
      lastTriggeredResetAtRef.current = nextResetAt;
      pendingExpiryResetAtRef.current = 0;
      void refresh(true);
    };

    const schedule = () => {
      const remainingMs = nextResetAt * 1000 + RESET_REFRESH_GRACE_MS - Date.now();
      if (remainingMs <= 0) {
        triggerRefresh();
        return;
      }
      const delayMs = Math.min(remainingMs, MAX_TIMEOUT_DELAY_MS);
      timer = window.setTimeout(() => {
        if (Date.now() >= nextResetAt * 1000) {
          triggerRefresh();
        } else {
          schedule();
        }
      }, delayMs);
    };

    const onVisibilityChange = () => {
      if (document.visibilityState !== "visible") return;
      const pending = pendingExpiryResetAtRef.current;
      if (pending > lastTriggeredResetAtRef.current && Date.now() >= pending * 1000) {
        triggerRefresh();
      }
    };

    schedule();
    document.addEventListener("visibilitychange", onVisibilityChange);
    return () => {
      if (timer !== undefined) window.clearTimeout(timer);
      document.removeEventListener("visibilitychange", onVisibilityChange);
    };
    // Re-arm when the earliest upcoming reset timestamp changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active, agent, apiReady, nextResetAt]);

  const groups = status?.groups || [];
  const primaryGroup = useMemo(() => selectPrimaryAntigravityGroup(groups, model), [groups, model]);
  const fiveHourBucket = useMemo(() => findBucketByWindow(primaryGroup?.buckets, "5h"), [primaryGroup]);
  const weeklyBucket = useMemo(() => findBucketByWindow(primaryGroup?.buckets, "weekly"), [primaryGroup]);

  const pendingInitialLoad = active && apiReady && !status && !error && settledAgent !== normalizedAgent;
  const showLoadingPlaceholder = loading || pendingInitialLoad;

  if (!active || !apiReady) return null;
  if (!showLoadingPlaceholder && (!status?.available || !primaryGroup)) return null;

  const fiveHourPercent = bucketPercent(fiveHourBucket);
  const weeklyPercent = bucketPercent(weeklyBucket);
  const fallbackBucket = !fiveHourBucket && !weeklyBucket ? primaryGroup?.buckets?.[0] : undefined;
  const fallbackPercent = bucketPercent(fallbackBucket);

  const visiblePercents = [fiveHourPercent, weeklyPercent, fallbackPercent].filter(
    (value): value is number => value !== null,
  );
  const minPercent = visiblePercents.length > 0 ? Math.min(...visiblePercents) : null;
  const tone = toneForPercent(minPercent);
  const groupPrefix = shortGroupPrefix(primaryGroup, groups.length);
  const weeklyLabel = compact ? t("antigravityQuota.weeklyCompact") : t("antigravityQuota.weeklyShort");

  const pillParts: string[] = [];
  if (fiveHourPercent !== null) {
    pillParts.push(`${t("antigravityQuota.fiveHourShort")} ${fiveHourPercent}%`);
  }
  if (weeklyPercent !== null) {
    pillParts.push(`${weeklyLabel} ${weeklyPercent}%`);
  }
  if (pillParts.length === 0 && fallbackPercent !== null) {
    pillParts.push(`${fallbackPercent}%`);
  }

  const pillText = pillParts.length > 0
    ? `${groupPrefix ? `${groupPrefix} ` : ""}${pillParts.join(" · ")}`
    : `${t("antigravityQuota.badge")} ··`;
  const loadingSizingText = pillParts.length === 0
    ? buildAntigravityQuotaLoadingSizer({
        model,
        fiveHourShort: t("antigravityQuota.fiveHourShort"),
        weeklyShort: weeklyLabel,
      })
    : "";

  const tooltipLines: string[] = [];
  if (primaryGroup) {
    tooltipLines.push(primaryGroup.name);
    for (const bucket of primaryGroup.buckets || []) {
      const pct = bucketPercent(bucket);
      const label = bucket.window === "5h"
        ? t("antigravityQuota.fiveHour")
        : bucket.window === "weekly"
          ? t("antigravityQuota.weekly")
          : (bucket.name || bucket.window || "");
      const resetText = formatResetTime(bucket.resets_at);
      tooltipLines.push(
        resetText
          ? t("antigravityQuota.bucketLineWithReset", { label, percent: pct ?? "—", time: resetText })
          : t("antigravityQuota.bucketLine", { label, percent: pct ?? "—" }),
      );
    }
    tooltipLines.push(t("antigravityQuota.clickForDetails"));
  } else {
    tooltipLines.push(t("antigravityQuota.loading"));
  }

  const fetchedTime = formatResetTime(status?.fetched_at);

  const modal = open && typeof document !== "undefined" ? createPortal(
    <div
      role="presentation"
      onMouseDown={(event) => {
        if (event.target === event.currentTarget) setOpen(false);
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
        aria-labelledby="antigravity-quota-title"
        style={{
          width: "min(440px, calc(100vw - 32px))",
          maxHeight: "min(80vh, 620px)",
          overflowY: "auto",
          borderRadius: "16px",
          border: "1px solid var(--panel-border)",
          background: "var(--panel-bg)",
          boxShadow: "0 24px 70px rgba(15, 23, 42, 0.28)",
          padding: "20px",
        }}
      >
        <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: "12px" }}>
          <h2 id="antigravity-quota-title" style={{ margin: 0, fontSize: "16px", lineHeight: 1.35, color: "var(--text-primary)" }}>
            {t("antigravityQuota.title")}
          </h2>
          {fetchedTime ? (
            <span style={{ fontSize: "11px", color: "var(--text-secondary)", whiteSpace: "nowrap" }}>
              {t("antigravityQuota.updatedAt", { time: fetchedTime })}
            </span>
          ) : null}
        </div>

        <div style={{ display: "flex", flexDirection: "column", gap: "12px", marginTop: "14px" }}>
          {groups.map((group) => {
            const isActiveGroup = primaryGroup?.name === group.name;
            return (
              <div
                key={group.name}
                style={{
                  borderRadius: "12px",
                  border: isActiveGroup ? "1px solid rgba(37, 99, 235, 0.32)" : "1px solid var(--panel-border)",
                  background: isActiveGroup ? "rgba(37, 99, 235, 0.04)" : "transparent",
                  padding: "12px",
                }}
              >
                <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: "8px" }}>
                  <div style={{ fontSize: "13px", fontWeight: 700, color: "var(--text-primary)" }}>
                    {group.name}
                  </div>
                  {isActiveGroup && groups.length > 1 ? (
                    <span style={{ fontSize: "10px", fontWeight: 700, color: "#2563eb", background: "rgba(37, 99, 235, 0.12)", padding: "2px 6px", borderRadius: "999px" }}>
                      {t("antigravityQuota.activeGroup")}
                    </span>
                  ) : null}
                </div>
                {group.description ? (
                  <p style={{ margin: "4px 0 0", fontSize: "11px", lineHeight: 1.45, color: "var(--text-secondary)" }}>
                    {group.description}
                  </p>
                ) : null}
                <div style={{ display: "flex", flexDirection: "column", gap: "10px", marginTop: "10px" }}>
                  {(group.buckets || []).map((bucket, idx) => {
                    const pct = bucketPercent(bucket) ?? 0;
                    const bucketTone = toneForPercent(pct);
                    const label = bucket.window === "5h"
                      ? t("antigravityQuota.fiveHour")
                      : bucket.window === "weekly"
                        ? t("antigravityQuota.weekly")
                        : (bucket.name || bucket.window || `#${idx + 1}`);
                    const resetTime = formatResetTime(bucket.resets_at);
                    const countdown = formatResetCountdown(bucket.resets_at, nowMs);
                    return (
                      <div key={bucket.id || `${group.name}-${idx}`}>
                        <div style={{ display: "flex", alignItems: "baseline", justifyContent: "space-between", gap: "8px", fontSize: "12px" }}>
                          <span style={{ color: "var(--text-primary)", fontWeight: 600 }}>{label}</span>
                          <span style={{ color: bucketTone.color, fontWeight: 700, fontVariantNumeric: "tabular-nums" }}>
                            {pct}%
                          </span>
                        </div>
                        <div
                          style={{
                            marginTop: "5px",
                            height: "6px",
                            borderRadius: "999px",
                            background: "rgba(148, 163, 184, 0.22)",
                            overflow: "hidden",
                          }}
                        >
                          <div
                            style={{
                              width: `${pct}%`,
                              height: "100%",
                              borderRadius: "999px",
                              background: bucketTone.bar,
                              transition: "width 200ms ease",
                            }}
                          />
                        </div>
                        {resetTime ? (
                          <div style={{ marginTop: "4px", fontSize: "11px", color: "var(--text-secondary)" }}>
                            {t("antigravityQuota.resetsAt", { time: resetTime })}
                            {countdown ? ` (${countdown})` : ""}
                          </div>
                        ) : null}
                      </div>
                    );
                  })}
                </div>
              </div>
            );
          })}
        </div>

        {error ? (
          <div style={{ marginTop: "12px", padding: "9px 11px", borderRadius: "9px", background: "rgba(220, 38, 38, 0.09)", color: "#dc2626", fontSize: "12px", overflowWrap: "anywhere" }}>
            {error}
          </div>
        ) : null}

        <div style={{ display: "flex", justifyContent: "flex-end", gap: "8px", marginTop: "16px" }}>
          <button
            type="button"
            onClick={() => void refresh(true)}
            disabled={loading}
            style={{
              height: "32px",
              padding: "0 12px",
              borderRadius: "9px",
              border: "1px solid var(--panel-border)",
              background: "transparent",
              color: "var(--text-primary)",
              cursor: loading ? "wait" : "pointer",
              fontSize: "12px",
              fontWeight: 650,
              opacity: loading ? 0.65 : 1,
            }}
          >
            {loading ? t("antigravityQuota.refreshing") : t("antigravityQuota.refresh")}
          </button>
          <button
            type="button"
            onClick={() => setOpen(false)}
            autoFocus
            style={{
              height: "32px",
              padding: "0 14px",
              borderRadius: "9px",
              border: "none",
              background: "var(--accent-color, #2563eb)",
              color: "#fff",
              cursor: "pointer",
              fontSize: "12px",
              fontWeight: 700,
            }}
          >
            {t("common.close")}
          </button>
        </div>
      </div>
    </div>,
    document.body,
  ) : null;

  return (
    <>
      <button
        type="button"
        className="mindfs-overlay-pill-btn"
        data-mindfs-antigravity-quota="1"
        onClick={() => setOpen(true)}
        disabled={!status?.available}
        title={tooltipLines.join("\n")}
        aria-label={tooltipLines.join(" ")}
        style={{
          display: "inline-flex",
          flex: "0 0 auto",
          alignItems: "center",
          justifyContent: "center",
          height: "20px",
          padding: compact ? "0 7px" : "0 8px",
          borderRadius: "999px",
          border: status?.available ? tone.border : "1px solid var(--border-color)",
          background: status?.available
            ? tone.background
            : "linear-gradient(rgba(100, 116, 139, 0.08), rgba(100, 116, 139, 0.08)), var(--mobile-overlay-bg)",
          color: status?.available ? tone.color : "var(--text-secondary)",
          fontSize: "11px",
          fontWeight: 700,
          lineHeight: 1,
          whiteSpace: "nowrap",
          fontVariantNumeric: "tabular-nums",
          cursor: status?.available ? "pointer" : "default",
          opacity: loading && status?.available ? 0.78 : 1,
        }}
      >
        <span style={{ display: "inline-grid", alignItems: "center", justifyItems: "center" }}>
          <span style={{ gridArea: "1 / 1" }}>{pillText}</span>
          {loadingSizingText ? (
            <span
              aria-hidden="true"
              style={{
                gridArea: "1 / 1",
                visibility: "hidden",
                pointerEvents: "none",
                userSelect: "none",
              }}
            >
              {loadingSizingText}
            </span>
          ) : null}
        </span>
      </button>
      {modal}
    </>
  );
}
