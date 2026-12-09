// Package audit provides a persistent, queryable audit log for security
// relevant operations: logins, file mutations, uploads, downloads, share
// and account management.
//
// Records are stored in a dedicated BoltDB file so that auditing never
// contends with the main database, and writes are appended asynchronously
// in batches so that recording an operation adds negligible latency to the
// operation itself.
//
// Audit records must never contain secrets: no passwords, password hashes,
// tokens or share download credentials are ever passed to this package.
package audit

import "time"

// Action describes the kind of audited operation.
type Action string

// Audited actions.
const (
	ActionLogin       Action = "login"
	ActionLoginFailed Action = "login_failed"
	ActionFileCreate  Action = "file_create"
	ActionFileUpdate  Action = "file_update"
	ActionFileDelete  Action = "file_delete"
	ActionFileMove    Action = "file_move"
	ActionFileCopy    Action = "file_copy"
	ActionUpload      Action = "upload"
	ActionDownload    Action = "download"
	ActionShareCreate Action = "share_create"
	ActionShareDelete Action = "share_delete"
	ActionUserCreate  Action = "user_create"
	ActionUserUpdate  Action = "user_update"
	ActionUserDelete  Action = "user_delete"
)

// Actions lists every valid action, e.g. for populating filter dropdowns.
var Actions = []Action{
	ActionLogin,
	ActionLoginFailed,
	ActionFileCreate,
	ActionFileUpdate,
	ActionFileDelete,
	ActionFileMove,
	ActionFileCopy,
	ActionUpload,
	ActionDownload,
	ActionShareCreate,
	ActionShareDelete,
	ActionUserCreate,
	ActionUserUpdate,
	ActionUserDelete,
}

// Event is a single audit record. It deliberately contains no sensitive
// fields: only who did what, when, on which path and from which IP.
type Event struct {
	ID     uint64    `json:"id"`
	Time   time.Time `json:"time"`
	Actor  string    `json:"actor"`
	Action Action    `json:"action"`
	Path   string    `json:"path"`
	IP     string    `json:"ip"`
}

// Filter selects a subset of events for querying. The zero value matches
// every event.
type Filter struct {
	Actor      string
	Action     Action
	PathPrefix string
	From       time.Time
	To         time.Time

	Page     int // 1-based
	PageSize int
}

func (f Filter) empty() bool {
	return f.Actor == "" && f.Action == "" && f.PathPrefix == "" &&
		f.From.IsZero() && f.To.IsZero()
}

// Result is a page of matching events plus the total number of matches.
type Result struct {
	Events   []*Event `json:"events"`
	Total    int      `json:"total"`
	Page     int      `json:"page"`
	PageSize int      `json:"pageSize"`
}
