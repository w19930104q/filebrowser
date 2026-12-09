import { fetchJSON } from "./utils";

export interface RecycleItem {
  id: string;
  userID: number;
  username?: string;
  originalPath: string;
  name: string;
  isDir: boolean;
  size: number;
  deletedAt: string;
  expiresAt: string;
}

export interface RecycleList {
  items: RecycleItem[];
  count: number;
  totalBytes: number;
  quotaBytes: number;
  retentionDays: number;
}

export interface RecycleEmptyResult {
  removed: number;
}

export interface RecycleQuery {
  all?: boolean;
  userID?: number;
}

function queryString(query: RecycleQuery): string {
  const params = new URLSearchParams();
  if (query.all) {
    params.set("all", "true");
  }
  if (query.userID && query.userID > 0) {
    params.set("userID", String(query.userID));
  }
  const encoded = params.toString();
  return encoded ? `?${encoded}` : "";
}

export function list(query: RecycleQuery = {}): Promise<RecycleList> {
  return fetchJSON<RecycleList>(`/api/recycle/items${queryString(query)}`);
}

export function restore(id: string): Promise<RecycleItem> {
  return fetchJSON<RecycleItem>(
    `/api/recycle/items/${encodeURIComponent(id)}/restore`,
    { method: "POST" }
  );
}

export function purge(id: string): Promise<{ id: string; status: string }> {
  return fetchJSON(`/api/recycle/items/${encodeURIComponent(id)}`, {
    method: "DELETE",
  });
}

export function empty(query: RecycleQuery = {}): Promise<RecycleEmptyResult> {
  return fetchJSON<RecycleEmptyResult>(
    `/api/recycle/empty${queryString(query)}`,
    { method: "DELETE" }
  );
}

export function cleanupExpired(): Promise<RecycleEmptyResult> {
  return fetchJSON<RecycleEmptyResult>("/api/recycle/cleanup", {
    method: "POST",
  });
}
