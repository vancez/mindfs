import { appURL } from "./base";
import { protectedJSON } from "./api";

export type CandidateType = "file" | "skill" | "prompt" | "command";
export type CandidateItemType = CandidateType | "slash_command";

export type CandidateItem = {
  type: CandidateItemType;
  name: string;
  description?: string;
};

export type CandidateSearchResult = {
  items: CandidateItem[];
  total: number;
  truncated: boolean;
};

export type FetchCandidatesParams = {
  rootId: string;
  type: CandidateType;
  query: string;
  agent?: string;
  sessionKey?: string;
  limit?: number;
  signal?: AbortSignal;
};

function buildCandidatesURL(params: FetchCandidatesParams, includeMeta: boolean): string {
  const search = new URLSearchParams();
  search.set("root", params.rootId);
  search.set("type", params.type);
  if (params.query) {
    search.set("q", params.query);
  }
  if (params.type === "skill" && params.agent) {
    search.set("agent", params.agent);
  }
  if (params.type === "skill" && params.sessionKey) {
    search.set("session_key", params.sessionKey);
  }
  if (typeof params.limit === "number" && params.limit > 0) {
    search.set("limit", String(Math.trunc(params.limit)));
  }
  if (includeMeta) {
    search.set("meta", "1");
  }
  return appURL("/api/candidates", search);
}

export async function fetchCandidatesWithMeta(
  params: FetchCandidatesParams,
): Promise<CandidateSearchResult> {
  const data = await protectedJSON<any>(buildCandidatesURL(params, true), {
    signal: params.signal,
  });
  if (Array.isArray(data)) {
    return {
      items: data,
      total: data.length,
      truncated: false,
    };
  }
  const items = Array.isArray(data?.items) ? data.items : [];
  const total =
    typeof data?.total === "number" && Number.isFinite(data.total)
      ? Math.max(items.length, Math.trunc(data.total))
      : items.length;
  const truncated = Boolean(data?.truncated) && total > items.length;
  return { items, total, truncated };
}

export async function fetchCandidates(
  params: FetchCandidatesParams,
): Promise<CandidateItem[]> {
  const data = await protectedJSON<any[]>(buildCandidatesURL(params, false), {
    signal: params.signal,
  });
  return Array.isArray(data) ? data : [];
}
