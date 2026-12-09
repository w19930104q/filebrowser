# Audit Log

File Browser keeps a persistent audit log of security-relevant operations so
you can answer "who did what, and when". The following operations are
recorded:

- Logins, both successful and failed
- File and directory creation, modification, deletion, moves and copies
- Uploads and downloads (including anonymous downloads through public share
  links, recorded with the actor `(anonymous)`)
- Share link creation and deletion
- User account creation, modification and deletion

Every record contains the operator (username), the time, the target path and
the source IP address. Records never contain secrets: passwords, password
hashes, session tokens and share download passwords are never written to the
audit log.

## Storage

Records are stored in a dedicated BoltDB database next to the main one: if
your database is `filebrowser.db`, the audit log lives in
`filebrowser.audit.db`. Records survive restarts. Writes are appended
asynchronously in small batches, so auditing adds negligible latency to file
operations; pending records are flushed on graceful shutdown.

The log is capped at `auditMaxEntries` records (default: 1,000,000). When the
cap is reached, the oldest records are dropped first. The cap can be changed
by an administrator at runtime under *Settings → Global Settings*, or via the
CLI:

```sh
filebrowser config set --auditMaxEntries 500000
```

## Querying

Administrators can browse the log under *Settings → Audit Log* and filter by
actor, action type, path prefix and time range, paginated newest-first.
Regular users can open the same page but only ever see their own records.

The same data is available through the API:

```
GET /api/audit?actor=alice&action=file_delete&path=/docs&from=2026-01-01T00:00:00Z&to=2026-02-01T00:00:00Z&page=1&pageSize=50
```

All parameters are optional. `from`/`to` accept RFC3339 timestamps or Unix
seconds; `path` is a prefix match; `pageSize` defaults to 50 and is capped at
1000. Non-administrators are always restricted to their own records,
regardless of the `actor` parameter. The response is:

```json
{
  "events": [
    {
      "id": 42,
      "time": "2026-01-15T10:30:00Z",
      "actor": "alice",
      "action": "file_delete",
      "path": "/docs/report.txt",
      "ip": "192.168.1.10"
    }
  ],
  "total": 1,
  "page": 1,
  "pageSize": 50
}
```
