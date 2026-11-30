package call

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/config"
	"github.com/SamWang8891/agent-call/server/internal/model"
)

// checkPolicy applies quiet hours and the per-key hourly limit.
func (e *Engine) checkPolicy(ctx context.Context, keyName, priority string, now time.Time) error {
	p := e.cfg.Policy
	if p.QuietHours != nil && InQuietHours(*p.QuietHours, now) {
		switch p.DuringQuietHours {
		case "deny":
			return apiErr(423, "quiet_hours", "calls are off during quiet hours %s–%s", p.QuietHours.Start, p.QuietHours.End)
		case "urgent_only":
			if priority != model.PriorityUrgent {
				return apiErr(423, "quiet_hours", "only priority=urgent calls ring during quiet hours %s–%s", p.QuietHours.Start, p.QuietHours.End)
			}
		}
	}
	if p.MaxCallsPerHour > 0 {
		n, err := e.d.Store.CountCallsSince(ctx, keyName, now.Add(-time.Hour))
		if err != nil {
			return apiErr(500, "internal", "%v", err)
		}
		if n >= p.MaxCallsPerHour {
			return apiErr(429, "rate_limited", "API key %q already made %d calls in the last hour (limit %d)", keyName, n, p.MaxCallsPerHour)
		}
	}
	return nil
}

// InQuietHours reports whether now falls in [start, end) in the window's time
// zone. A window whose end is before its start wraps past midnight.
func InQuietHours(q config.QuietHours, now time.Time) bool {
	loc := time.Local
	if q.TZ != "" {
		if l, err := time.LoadLocation(q.TZ); err == nil {
			loc = l
		}
	}
	start, ok1 := minutes(q.Start)
	end, ok2 := minutes(q.End)
	if !ok1 || !ok2 || start == end {
		return false
	}
	t := now.In(loc)
	m := t.Hour()*60 + t.Minute()
	if start < end {
		return m >= start && m < end
	}
	return m >= start || m < end
}

func minutes(hhmm string) (int, bool) {
	h, m, ok := strings.Cut(hhmm, ":")
	if !ok {
		return 0, false
	}
	hi, err1 := strconv.Atoi(h)
	mi, err2 := strconv.Atoi(m)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return hi*60 + mi, true
}
