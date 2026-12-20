import { protectedJSON } from "./api";
import { appPath } from "./base";

export type AntigravityQuotaBucket = {
  id?: string;
  name?: string;
  description?: string;
  window?: string;
  remaining_fraction: number;
  remaining_percent: number;
  reset_time?: string;
  resets_at?: number;
};

export type AntigravityQuotaGroup = {
  name: string;
  description?: string;
  buckets?: AntigravityQuotaBucket[];
};

export type AntigravityQuotaStatus = {
  available: boolean;
  description?: string;
  groups?: AntigravityQuotaGroup[];
  fetched_at?: number;
};

export async function fetchAntigravityQuota(
  agent = "antigravity",
  options?: { refresh?: boolean },
): Promise<AntigravityQuotaStatus> {
  const params = new URLSearchParams({ agent });
  if (options?.refresh) {
    params.set("refresh", "1");
  }
  return protectedJSON<AntigravityQuotaStatus>(
    `${appPath("/api/agents/antigravity/quota")}?${params.toString()}`,
  );
}
