package ingest

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"colending/internal/contracts"
)

// Window is the business-date policy in force for a run: the zone the
// business date is computed in and the local cut-off minute past which a
// record belongs to the next date. Both come from the active ruleset, so
// changing either changes the ruleset hash and is therefore a versioned
// decision rather than an untracked edit.
type Window struct {
	Loc          *time.Location
	CutoffMinute int
}

// ParseEventTime reads a timestamp in the representation a partner's
// contract declares, and returns the absolute instant it names.
//
// Each of the three representations has its own way of going wrong, and each
// one moves a record onto the wrong business date rather than failing loudly:
//
//   - rfc3339_offset carries its own offset, so it is unambiguous.
//   - epoch_millis is an absolute instant. It must be converted into the
//     business zone before the date is read off it; reading the UTC calendar
//     date instead files an 18:04 IST record on the previous day.
//   - naive_local carries no offset at all. It must be parsed *in the
//     partner's declared zone*; parsing it as UTC shifts every record by the
//     zone offset, which for IST is five and a half hours — enough to move
//     an afternoon record across the cut-off.
func ParseEventTime(raw string, p contracts.Partner) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, fmt.Errorf("empty timestamp")
	}
	switch p.TimeFormat {
	case contracts.TimeRFC3339Offset:
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return time.Time{}, fmt.Errorf("not RFC3339: %w", err)
		}
		return t, nil

	case contracts.TimeEpochMillis:
		ms, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("not epoch milliseconds: %w", err)
		}
		return time.UnixMilli(ms).UTC(), nil

	case contracts.TimeNaiveLocal:
		t, err := time.ParseInLocation("2006-01-02 15:04:05", raw, p.Location())
		if err != nil {
			return time.Time{}, fmt.Errorf("not a naive local timestamp: %w", err)
		}
		return t, nil

	default:
		return time.Time{}, fmt.Errorf("partner %s declares no time_format", p.Code)
	}
}

// BusinessDate returns the YYYY-MM-DD business date an instant belongs to.
//
// The instant is converted into the business zone first, then compared
// against the cut-off. At or after the cut-off, the record belongs to the
// next business date: 17:59 files on D, 18:00 and 18:01 file on D+1. The
// boundary is inclusive at the cut-off minute so that "the 18:00 batch"
// belongs to exactly one date and no record can land in both.
func BusinessDate(t time.Time, w Window) string {
	local := t.In(w.Loc)
	minute := local.Hour()*60 + local.Minute()
	y, m, d := local.Date()
	date := time.Date(y, m, d, 0, 0, 0, 0, w.Loc)
	if minute >= w.CutoffMinute {
		date = date.AddDate(0, 0, 1)
	}
	return date.Format("2006-01-02")
}
