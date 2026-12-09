import { fetchJSON } from "./utils";

export function getLogs(query: AuditQuery): Promise<AuditResult> {
  const params: Record<string, string> = {};
  for (const [key, value] of Object.entries(query)) {
    if (value !== undefined && value !== null && value !== "") {
      params[key] = String(value);
    }
  }
  const qs = new URLSearchParams(params).toString();
  return fetchJSON<AuditResult>(`/api/audit?${qs}`, {});
}
