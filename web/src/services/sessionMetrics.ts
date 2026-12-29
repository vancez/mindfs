export type ContextBreakdownItem = {
  name: string;
  tokens: number;
  detail?: string;
  items?: ContextBreakdownItem[];
};

export type ContextBreakdownCategory = {
  key: string;
  tokens: number;
  items?: ContextBreakdownItem[];
};

export type ContextBreakdown = {
  totalTokens: number;
  modelContextWindow: number;
  autoCompactThreshold?: number;
  categories: ContextBreakdownCategory[];
};

export type ContextWindowMetrics = {
  totalTokens: number;
  modelContextWindow: number;
  breakdown?: ContextBreakdown;
};

export type SessionTokenUsage = {
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens?: number;
  cacheWriteTokens?: number;
};

type ExchangeMetricsSource = {
  model?: string;
  model_display_name?: string;
  effort?: string;
  context_window?: ContextWindowMetrics;
  token_usage?: SessionTokenUsage;
};

export type SessionMetricsSource = {
  model?: string;
  effort?: string;
  context_window?: ContextWindowMetrics;
  exchanges?: ExchangeMetricsSource[];
};

export type SessionMetrics = {
  contextWindow?: ContextWindowMetrics;
  tokenUsage?: SessionTokenUsage;
  model?: string;
  effort?: string;
};

function positiveNumber(value: unknown): number {
  const number = Number(value);
  return Number.isFinite(number) && number > 0 ? number : 0;
}

function normalizeBreakdownItems(
  raw: unknown,
): ContextBreakdownItem[] | undefined {
  if (!Array.isArray(raw) || raw.length === 0) {
    return undefined;
  }
  const items: ContextBreakdownItem[] = [];
  for (const entry of raw) {
    if (!entry || typeof entry !== "object") continue;
    const record = entry as Record<string, unknown>;
    const tokens = positiveNumber(record.tokens);
    if (!tokens) continue;
    const name = `${record.name || ""}`.trim();
    if (!name) continue;
    const detail = `${record.detail || ""}`.trim();
    const children = normalizeBreakdownItems(record.items);
    items.push({
      name,
      tokens,
      ...(detail ? { detail } : {}),
      ...(children ? { items: children } : {}),
    });
  }
  return items.length > 0 ? items : undefined;
}

export function normalizeContextBreakdown(
  value: unknown,
): ContextBreakdown | undefined {
  if (!value || typeof value !== "object") {
    return undefined;
  }
  const record = value as Record<string, unknown>;
  const rawCategories = Array.isArray(record.categories) ? record.categories : [];
  const categories: ContextBreakdownCategory[] = [];
  let sumTokens = 0;
  for (const entry of rawCategories) {
    if (!entry || typeof entry !== "object") continue;
    const item = entry as Record<string, unknown>;
    const key = `${item.key || ""}`.trim();
    const tokens = positiveNumber(item.tokens);
    if (!key || !tokens) continue;
    sumTokens += tokens;
    const children = normalizeBreakdownItems(item.items);
    categories.push({
      key,
      tokens,
      ...(children ? { items: children } : {}),
    });
  }
  if (categories.length === 0) {
    return undefined;
  }
  const totalTokens = positiveNumber(record.totalTokens) || sumTokens;
  const modelContextWindow = positiveNumber(record.modelContextWindow);
  const autoCompactThreshold = positiveNumber(record.autoCompactThreshold);
  return {
    totalTokens,
    modelContextWindow,
    ...(autoCompactThreshold ? { autoCompactThreshold } : {}),
    categories,
  };
}

function normalizeContextWindow(
  value: ContextWindowMetrics | undefined,
): ContextWindowMetrics | undefined {
  // The model's maximum window is only known after the first turn reports its
  // result. Keep used tokens on their own so the status badge can still show a
  // count (without a percentage) while that is pending.
  const totalTokens = positiveNumber(value?.totalTokens);
  if (!totalTokens) {
    return undefined;
  }
  const breakdown = normalizeContextBreakdown(value?.breakdown);
  return {
    totalTokens,
    modelContextWindow: positiveNumber(value?.modelContextWindow),
    ...(breakdown ? { breakdown } : {}),
  };
}

function normalizeTokenUsage(
  value: SessionTokenUsage | undefined,
): SessionTokenUsage | undefined {
  if (!value) {
    return undefined;
  }
  const inputTokens = Math.max(0, Number(value.inputTokens) || 0);
  const outputTokens = Math.max(0, Number(value.outputTokens) || 0);
  if (!inputTokens && !outputTokens) {
    return undefined;
  }
  return {
    inputTokens,
    outputTokens,
    ...(Number.isFinite(value.cacheReadTokens)
      ? { cacheReadTokens: Math.max(0, Number(value.cacheReadTokens)) }
      : {}),
    ...(Number.isFinite(value.cacheWriteTokens)
      ? { cacheWriteTokens: Math.max(0, Number(value.cacheWriteTokens)) }
      : {}),
  };
}

// Prefer session-level metadata (kept current by live context updates and turn
// completion) and fall back to the newest exchange that carries per-turn
// metrics. Only the latest values are used: the status bar is a live
// indicator, not a history view.
export function deriveSessionMetrics(
  session: SessionMetricsSource | null | undefined,
): SessionMetrics | null {
  if (!session) {
    return null;
  }
  let contextWindow = normalizeContextWindow(session.context_window);
  let tokenUsage: SessionTokenUsage | undefined;
  let model = `${session.model || ""}`.trim();
  let effort = `${session.effort || ""}`.trim();

  const exchanges = Array.isArray(session.exchanges) ? session.exchanges : [];
  for (let index = exchanges.length - 1; index >= 0; index -= 1) {
    const exchange = exchanges[index];
    contextWindow ||= normalizeContextWindow(exchange?.context_window);
    tokenUsage ||= normalizeTokenUsage(exchange?.token_usage);
    if (!model) {
      model = `${exchange?.model_display_name || exchange?.model || ""}`.trim();
    }
    if (!effort) {
      effort = `${exchange?.effort || ""}`.trim();
    }
    if (contextWindow && tokenUsage && model && effort) {
      break;
    }
  }

  if (!contextWindow && !tokenUsage && !model) {
    return null;
  }
  return {
    ...(contextWindow ? { contextWindow } : {}),
    ...(tokenUsage ? { tokenUsage } : {}),
    ...(model ? { model } : {}),
    ...(effort ? { effort } : {}),
  };
}

export function contextUsagePercent(
  contextWindow: ContextWindowMetrics | undefined,
): number | null {
  const used = positiveNumber(contextWindow?.totalTokens);
  const total = positiveNumber(contextWindow?.modelContextWindow);
  if (!used || !total) {
    return null;
  }
  return Math.round(Math.max(0, Math.min(1, used / total)) * 100);
}

export function cacheHitPercent(
  usage: SessionTokenUsage | undefined,
): number | null {
  if (!usage || !Number.isFinite(usage.cacheReadTokens)) {
    return null;
  }
  const input = Math.max(0, Number(usage.inputTokens) || 0);
  if (!input) {
    return null;
  }
  return Math.round(
    Math.min(1, Math.max(0, Number(usage.cacheReadTokens) || 0) / input) * 100,
  );
}

export function formatContextTokens(value: number): string {
  const tokens = Math.max(0, Number(value) || 0);
  if (tokens >= 1_000_000) {
    return `${Math.round(tokens / 1_000_000)}M`;
  }
  if (tokens >= 1_000) {
    return `${Math.round(tokens / 1_000)}K`;
  }
  return String(Math.round(tokens));
}

export function formatTurnTokens(value: number): string {
  const tokens = Math.max(0, Number(value) || 0);
  const compact = (amount: number, suffix: string) => {
    const digits = amount >= 100 ? 0 : amount >= 10 ? 1 : 2;
    return `${Number(amount.toFixed(digits))}${suffix}`;
  };
  if (tokens >= 1_000_000) {
    return compact(tokens / 1_000_000, "m");
  }
  if (tokens >= 1_000) {
    return compact(tokens / 1_000, "k");
  }
  return String(Math.round(tokens));
}
