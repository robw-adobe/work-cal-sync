//go:build darwin

package sync

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestNewCalDAVClient_ValidURL(t *testing.T) {
	c, err := NewCalDAVClient("https://cal.example.com", "user", "pw")
	if err != nil {
		t.Fatalf("NewCalDAVClient error: %v", err)
	}
	if c == nil {
		t.Fatal("NewCalDAVClient returned nil client")
	}
	if c.client == nil {
		t.Error("internal caldav.Client is nil")
	}
	if got := c.CalendarURL(); got != "https://cal.example.com" {
		t.Errorf("CalendarURL() = %q, want server URL stored as-is", got)
	}
}

func TestNewCalDAVClient_AcceptsCalendarURL(t *testing.T) {
	const calURL = "https://cal.example.com/calendars/user/work/"
	c, err := NewCalDAVClient(calURL, "user", "pw")
	if err != nil {
		t.Fatalf("NewCalDAVClient error: %v", err)
	}
	if c.CalendarURL() != calURL {
		t.Errorf("CalendarURL() = %q, want %q", c.CalendarURL(), calURL)
	}
}

func TestNewCalDAVClient_RejectsInvalid(t *testing.T) {
	cases := []struct {
		name string
		url  string
	}{
		{"empty", ""},
		{"no scheme", "cal.example.com"},
		{"scheme only", "https://"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewCalDAVClient(tc.url, "u", "p"); err == nil {
				t.Errorf("NewCalDAVClient(%q) succeeded, want error", tc.url)
			}
		})
	}
}

func TestSetCalendarURL(t *testing.T) {
	c, err := NewCalDAVClient("https://cal.example.com", "u", "p")
	if err != nil {
		t.Fatalf("NewCalDAVClient error: %v", err)
	}
	c.SetCalendarURL("/calendars/user/work/")
	if got := c.CalendarURL(); got != "/calendars/user/work/" {
		t.Errorf("CalendarURL() = %q, want updated value", got)
	}
}

func TestCalendarPath(t *testing.T) {
	c, err := NewCalDAVClient("https://cal.example.com", "u", "p")
	if err != nil {
		t.Fatalf("NewCalDAVClient error: %v", err)
	}
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"absolute http URL with path", "http://127.0.0.1:5232/testuser/work-mirror/", "/testuser/work-mirror/"},
		{"absolute https URL with path", "https://cal.example.com/calendars/user/work/", "/calendars/user/work/"},
		{"absolute URL no trailing slash", "https://cal.example.com/calendars/user/work", "/calendars/user/work"},
		{"absolute URL bare host", "https://cal.example.com", "/"},
		{"absolute URL bare host with slash", "https://cal.example.com/", "/"},
		{"already path-relative", "/testuser/work-mirror/", "/testuser/work-mirror/"},
		{"relative without leading slash", "calendars/user/work/", "calendars/user/work/"},
		{"empty", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c.SetCalendarURL(tc.in)
			if got := c.calendarPath(); got != tc.want {
				t.Errorf("calendarPath() with %q = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestJoinCalendarPath(t *testing.T) {
	cases := []struct {
		calURL, name, want string
	}{
		{"https://cal.example.com/calendars/u/work/", "abc.ics", "https://cal.example.com/calendars/u/work/abc.ics"},
		{"https://cal.example.com/calendars/u/work", "abc.ics", "https://cal.example.com/calendars/u/work/abc.ics"},
		{"/calendars/u/work/", "abc.ics", "/calendars/u/work/abc.ics"},
		{"/calendars/u/work", "abc.ics", "/calendars/u/work/abc.ics"},
	}
	for _, tc := range cases {
		got := joinCalendarPath(tc.calURL, tc.name)
		if got != tc.want {
			t.Errorf("joinCalendarPath(%q, %q) = %q, want %q", tc.calURL, tc.name, got, tc.want)
		}
	}
}

func TestRandomICSName(t *testing.T) {
	a, err := randomICSName()
	if err != nil {
		t.Fatalf("randomICSName error: %v", err)
	}
	b, err := randomICSName()
	if err != nil {
		t.Fatalf("randomICSName error: %v", err)
	}
	if a == b {
		t.Error("randomICSName returned the same value twice")
	}
	if !strings.HasSuffix(a, ".ics") {
		t.Errorf("randomICSName = %q, want .ics suffix", a)
	}
	// 16 bytes hex-encoded = 32 chars + .ics = 36
	if len(a) != 36 {
		t.Errorf("randomICSName length = %d, want 36", len(a))
	}
}

func TestQuoteETag(t *testing.T) {
	cases := []struct{ in, want string }{
		{"abc", "\"abc\""},
		{"\"abc\"", "\"abc\""},
		{"W/\"abc\"", "W/\"abc\""},
	}
	for _, tc := range cases {
		if got := quoteETag(tc.in); got != tc.want {
			t.Errorf("quoteETag(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestFetchEventsResponseDecoding_iCloudEmptyCalendar confirms that an
// iCloud-style 207 multistatus where the only <response> entry is the
// collection itself (with calendar-data status=404) decodes into zero
// events without errors. Real iCloud sends this whenever a Work Mirror
// calendar is empty, and go-webdav's QueryCalendar treats the
// property-level 404 as fatal — which is why FetchEvents now hand-rolls
// the REPORT.
func TestFetchEventsResponseDecoding_iCloudEmptyCalendar(t *testing.T) {
	const body = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<multistatus xmlns="DAV:">
  <response>
    <href>/173375826/calendars/D156D591-659C-47FC-8338-07F9FEEED35F/</href>
    <propstat>
      <prop><getetag xmlns="DAV:">"mp7qdh5s"</getetag></prop>
      <status>HTTP/1.1 200 OK</status>
    </propstat>
    <propstat>
      <prop><calendar-data xmlns="urn:ietf:params:xml:ns:caldav"/></prop>
      <status>HTTP/1.1 404 Not Found</status>
    </propstat>
  </response>
</multistatus>`

	var ms multiStatusResponse
	if err := xml.Unmarshal([]byte(body), &ms); err != nil {
		t.Fatalf("decode iCloud empty-calendar response: %v", err)
	}
	if len(ms.Responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(ms.Responses))
	}
	r := ms.Responses[0]
	if r.Href != "/173375826/calendars/D156D591-659C-47FC-8338-07F9FEEED35F/" {
		t.Errorf("Href = %q, want collection path", r.Href)
	}
	_, data := r.flatten()
	if strings.TrimSpace(data) != "" {
		t.Errorf("calendar-data = %q, want empty (status was 404)", data)
	}
}

// TestFetchEventsResponseDecoding_TypicalEvent confirms a normal
// "got one event" response decodes its href, etag, and calendar-data.
func TestFetchEventsResponseDecoding_TypicalEvent(t *testing.T) {
	const body = `<?xml version="1.0" encoding="UTF-8"?>
<multistatus xmlns="DAV:">
  <response>
    <href>/cal/work/abc.ics</href>
    <propstat>
      <prop>
        <getetag>"etag-1"</getetag>
        <calendar-data xmlns="urn:ietf:params:xml:ns:caldav">BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//x//y
BEGIN:VEVENT
UID:abc
DTSTAMP:20240515T120000Z
SUMMARY:Hi
END:VEVENT
END:VCALENDAR
</calendar-data>
      </prop>
      <status>HTTP/1.1 200 OK</status>
    </propstat>
  </response>
</multistatus>`

	var ms multiStatusResponse
	if err := xml.Unmarshal([]byte(body), &ms); err != nil {
		t.Fatalf("decode typical response: %v", err)
	}
	if len(ms.Responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(ms.Responses))
	}
	r := ms.Responses[0]
	if r.Href != "/cal/work/abc.ics" {
		t.Errorf("Href = %q, want %q", r.Href, "/cal/work/abc.ics")
	}
	etag, data := r.flatten()
	if strings.Trim(etag, `"`) != "etag-1" {
		t.Errorf("ETag = %q, want etag-1", etag)
	}
	if !strings.Contains(data, "BEGIN:VEVENT") {
		t.Errorf("calendar-data missing VEVENT: %q", data)
	}
}
