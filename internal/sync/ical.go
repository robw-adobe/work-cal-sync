//go:build darwin

package sync

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/djdead/work-cal-sync/pkg/eventkit"
	"github.com/emersion/go-ical"
)

// Custom iCalendar properties used to identify events that originated in the
// macOS work calendar and to detect when they need updating. These are the
// same X- property names used by the Python implementation so the two can,
// in principle, read each other's events.
const (
	PropWorkCalID       = "X-WORK-CAL-ID"
	PropWorkCalModified = "X-WORK-CAL-MODIFIED"
	ProductID           = "-//work-cal-sync//EN"
)

// BuildVCalendar produces a VCALENDAR containing exactly one VEVENT for the
// given EventKit event.
//
// The mapping mirrors the Python make_ical helper:
//   - PRODID is set to the package-level ProductID, VERSION to "2.0".
//   - SUMMARY defaults to "(No title)" when ev.Title is empty.
//   - All-day events encode DTSTART/DTEND as DATE values; otherwise as
//     DATE-TIME values normalised to UTC.
//   - DESCRIPTION/LOCATION are omitted when empty.
//   - X-WORK-CAL-ID carries the EventKit external identifier; X-WORK-CAL-
//     MODIFIED carries the last-modified timestamp in unix seconds (or "0"
//     when LastModified is the zero time, matching the Python sentinel for
//     a missing date).
//   - DTSTAMP is set to the current UTC time. RFC 5545 requires it on every
//     VEVENT and go-ical's encoder enforces that requirement.
//
// uid lets the caller preserve an existing UID across updates. When uid is
// empty a fresh 32-hex-char random identifier is generated; per RFC 5545
// the UID just has to be globally unique, not a UUID, so a 128-bit random
// hex string is sufficient.
func BuildVCalendar(ev eventkit.Event, uid string) ([]byte, error) {
	if uid == "" {
		generated, err := newUID()
		if err != nil {
			return nil, err
		}
		uid = generated
	}

	event := ical.NewEvent()
	event.Props.SetText(ical.PropUID, uid)
	event.Props.SetDateTime(ical.PropDateTimeStamp, time.Now().UTC())

	title := ev.Title
	if title == "" {
		title = "(No title)"
	}
	setRawText(event, ical.PropSummary, sanitizeText(title))

	setEventDate(event, ical.PropDateTimeStart, ev.Start, ev.AllDay)
	setEventDate(event, ical.PropDateTimeEnd, ev.End, ev.AllDay)

	if ev.Notes != "" {
		setRawText(event, ical.PropDescription, sanitizeText(ev.Notes))
	}
	if ev.Location != "" {
		setRawText(event, ical.PropLocation, sanitizeText(ev.Location))
	}

	// Set X- properties without a value-type parameter. SetText would
	// stamp them with VALUE=TEXT (since X- props have no default in
	// go-ical's table), and that extra parameter doesn't appear in the
	// Python output we're matching. For our purposes the values are
	// opaque ASCII identifiers and integers, so no escaping is needed.
	setRawText(event, PropWorkCalID, ev.ExternalID)
	setRawText(event, PropWorkCalModified, modifiedUnixString(ev.LastModified))

	cal := ical.NewCalendar()
	cal.Props.SetText(ical.PropProductID, ProductID)
	cal.Props.SetText(ical.PropVersion, "2.0")
	cal.Children = append(cal.Children, event.Component)

	var buf bytes.Buffer
	if err := ical.NewEncoder(&buf).Encode(cal); err != nil {
		return nil, fmt.Errorf("ical: encode calendar: %w", err)
	}
	return buf.Bytes(), nil
}

// ParseVCalendar walks data, finds the first VEVENT, and returns the values
// of X-WORK-CAL-ID, X-WORK-CAL-MODIFIED (as integer unix seconds), and UID.
//
// Missing properties produce zero values for the corresponding return field
// rather than an error. An error is returned only when the bytes don't
// parse as iCalendar at all, or when X-WORK-CAL-MODIFIED is present but
// not an integer.
func ParseVCalendar(data []byte) (workID string, modifiedUnix int64, uid string, err error) {
	dec := ical.NewDecoder(bytes.NewReader(data))
	cal, err := dec.Decode()
	if err != nil {
		return "", 0, "", fmt.Errorf("ical: decode calendar: %w", err)
	}

	events := cal.Events()
	if len(events) == 0 {
		return "", 0, "", nil
	}
	ev := events[0]

	if v, terr := ev.Props.Text(PropWorkCalID); terr == nil {
		workID = v
	}
	if v, terr := ev.Props.Text(ical.PropUID); terr == nil {
		uid = v
	}
	if raw, terr := ev.Props.Text(PropWorkCalModified); terr == nil && raw != "" {
		n, perr := strconv.ParseInt(raw, 10, 64)
		if perr != nil {
			return workID, 0, uid, fmt.Errorf("ical: parse %s: %w", PropWorkCalModified, perr)
		}
		modifiedUnix = n
	}
	return workID, modifiedUnix, uid, nil
}

// setRawText sets a property to a literal text value without recording a
// VALUE=TEXT parameter. go-ical's Prop.SetText helper always tags X-
// properties with their value type (since they aren't in the default-types
// table), but our X- properties are simple opaque ASCII strings/integers
// that don't need that annotation, and omitting it keeps the output
// byte-identical to what the Python implementation emits.
func setRawText(event *ical.Event, name, value string) {
	prop := ical.NewProp(name)
	prop.Value = value
	event.Props.Set(prop)
}

// sanitizeText prepares a free-form string (event title, location, notes)
// for use as a value passed to setRawText, bypassing go-ical's
// SetText. SetText cannot encode literal CR/LF — it errors with
// "contains a CR or LF" — and it escapes backslashes, so we cannot
// pre-escape CRLF as the literal "\\n" sequence and let SetText handle
// it.
//
// This helper produces an iCalendar TEXT value per RFC 5545 §3.3.11:
// CR/LF/CRLF become the two-character sequence "\\n", and
// pre-existing backslash, comma, and semicolon characters are
// escaped. The result is suitable for direct assignment to
// prop.Value via setRawText.
func sanitizeText(s string) string {
	if s == "" {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\r':
			// Skip CR; an immediately-following LF will emit the
			// "\\n" itself. A bare CR (no LF) still maps to "\\n".
			if i+1 < len(s) && s[i+1] == '\n' {
				continue
			}
			b.WriteString(`\n`)
		case '\n':
			b.WriteString(`\n`)
		case '\\':
			b.WriteString(`\\`)
		case ',':
			b.WriteString(`\,`)
		case ';':
			b.WriteString(`\;`)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// setEventDate adds a DTSTART/DTEND property to event using DATE form for
// all-day events and DATE-TIME (UTC) form otherwise. Zero times are skipped
// — RFC 5545 makes DTSTART optional when METHOD is set, and DTEND is always
// optional, so omitting them is preferable to encoding the time.Time zero
// value as "00010101T000000Z".
func setEventDate(event *ical.Event, name string, t time.Time, allDay bool) {
	if t.IsZero() {
		return
	}
	prop := ical.NewProp(name)
	if allDay {
		prop.SetDate(t)
	} else {
		prop.SetDateTime(t.UTC())
	}
	event.Props.Set(prop)
}

// modifiedUnixString renders the X-WORK-CAL-MODIFIED value. The zero
// time.Time maps to "0" rather than time.Time{}.Unix() (which is a large
// negative number for year 1) so the wire format matches the Python
// implementation, where a missing NSDate is reported as 0.
func modifiedUnixString(t time.Time) string {
	if t.IsZero() {
		return "0"
	}
	return strconv.FormatInt(t.Unix(), 10)
}

// newUID returns a 32-character hex string suitable for use as a VEVENT
// UID. RFC 5545 only requires global uniqueness, so 128 random bits is more
// than enough; using crypto/rand keeps the dependency footprint smaller
// than pulling in a UUID package.
func newUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("ical: generate uid: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}
