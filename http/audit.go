package fbhttp

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/tomasen/realip"

	"github.com/filebrowser/filebrowser/v2/audit"
)

const maxAuditPageSize = 1000

// auditLog records an auditable operation performed by the authenticated
// user. Only non-sensitive data is stored: actor, action, target path and
// source IP. Passwords, tokens and share credentials must never be passed
// here.
func (d *data) auditLog(r *http.Request, action audit.Action, path string) {
	d.auditLogAs(r, action, path, "")
}

// auditLogAs is auditLog with an explicit actor, used when d.user is nil
// (failed logins) or misleading (anonymous public downloads).
func (d *data) auditLogAs(r *http.Request, action audit.Action, path, actor string) {
	if d.store.Audit == nil {
		return
	}
	if actor == "" && d.user != nil {
		actor = d.user.Username
	}
	d.store.Audit.Log(&audit.Event{
		Actor:  actor,
		Action: action,
		Path:   slashClean(path),
		IP:     realip.FromRequest(r),
	})
}

// auditGetHandler serves the audit log. Administrators see every record and
// may filter freely; regular users are restricted to their own records.
var auditGetHandler = withUser(func(w http.ResponseWriter, r *http.Request, d *data) (int, error) {
	if d.store.Audit == nil {
		return http.StatusServiceUnavailable, nil
	}

	q := r.URL.Query()
	filter := audit.Filter{
		Actor:      q.Get("actor"),
		Action:     audit.Action(q.Get("action")),
		PathPrefix: q.Get("path"),
		Page:       parsePositiveInt(q.Get("page"), 1),
		PageSize:   parsePositiveInt(q.Get("pageSize"), 50),
	}

	if filter.PageSize > maxAuditPageSize {
		filter.PageSize = maxAuditPageSize
	}

	if !d.user.Perm.Admin {
		// Regular users may only ever see their own operations.
		filter.Actor = d.user.Username
	}

	var err error
	if filter.From, err = parseAuditTime(q.Get("from")); err != nil {
		return http.StatusBadRequest, err
	}
	if filter.To, err = parseAuditTime(q.Get("to")); err != nil {
		return http.StatusBadRequest, err
	}

	res, err := d.store.Audit.Query(filter)
	if err != nil {
		return http.StatusInternalServerError, err
	}

	return renderJSON(w, r, res)
})

func parsePositiveInt(s string, fallback int) int {
	if s == "" {
		return fallback
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return fallback
	}
	return n
}

// parseAuditTime accepts RFC3339 timestamps or Unix seconds; empty means
// unbounded.
func parseAuditTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if secs, err := strconv.ParseInt(s, 10, 64); err == nil {
		return time.Unix(secs, 0).UTC(), nil
	}
	return time.Time{}, fmt.Errorf("invalid time value %q: use RFC3339 or unix seconds", s)
}
