interface AuditEvent {
  id: number;
  time: string; // ISO 8601 datetime
  actor: string;
  action: AuditAction;
  path: string;
  ip: string;
}

type AuditAction =
  | "login"
  | "login_failed"
  | "file_create"
  | "file_update"
  | "file_delete"
  | "file_move"
  | "file_copy"
  | "upload"
  | "download"
  | "share_create"
  | "share_delete"
  | "user_create"
  | "user_update"
  | "user_delete";

interface AuditResult {
  events: AuditEvent[];
  total: number;
  page: number;
  pageSize: number;
}

interface AuditQuery {
  actor?: string;
  action?: string;
  path?: string;
  from?: string;
  to?: string;
  page?: number;
  pageSize?: number;
}
