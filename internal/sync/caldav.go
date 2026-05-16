//go:build darwin

package sync

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/emersion/go-ical"
	"github.com/emersion/go-webdav"
	"github.com/emersion/go-webdav/caldav"
)

// CalendarInfo describes a single calendar collection on the CalDAV server.
type CalendarInfo struct {
	Name string
	URL  string
}

// RawEvent is a single calendar resource as it lives on the CalDAV server:
// the resource href (relative path), the raw VCALENDAR bytes, and the
// server-assigned ETag.
type RawEvent struct {
	Href string
	Data []byte
	ETag string
}

// CalDAVClient is a thin wrapper around go-webdav's caldav.Client. It adds
// HTTP basic auth, a configurable target calendar URL, and helpers for
// PUT/DELETE that operate on raw VCALENDAR bytes (so the iCalendar
// encoding/decoding logic can live in a separate file).
type CalDAVClient struct {
	client      *caldav.Client
	httpClient  webdav.HTTPClient
	baseURL     *url.URL
	calendarURL string
}

// NewCalDAVClient constructs a CalDAVClient with HTTP basic auth.
//
// serverURL may be either a server base URL (e.g. https://cal.example.com)
// or a specific calendar collection URL (e.g.
// https://cal.example.com/calendars/user/work/). The value is stored as-is;
// callers can refine the target later via SetCalendarURL or by listing
// calendars and selecting one.
//
// The constructor performs no network I/O — it only validates that the URL
// parses. Connectivity is verified lazily on the first request.
func NewCalDAVClient(serverURL, username, password string) (*CalDAVClient, error) {
	if serverURL == "" {
		return nil, errors.New("caldav: server URL is required")
	}
	u, err := url.Parse(serverURL)
	if err != nil {
		return nil, fmt.Errorf("caldav: parse server URL: %w", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("caldav: server URL must be absolute, got %q", serverURL)
	}

	httpClient := webdav.HTTPClientWithBasicAuth(http.DefaultClient, username, password)

	cc, err := caldav.NewClient(httpClient, serverURL)
	if err != nil {
		return nil, fmt.Errorf("caldav: new client: %w", err)
	}

	return &CalDAVClient{
		client:      cc,
		httpClient:  httpClient,
		baseURL:     u,
		calendarURL: serverURL,
	}, nil
}

// SetCalendarURL points subsequent FetchEvents/PutEvent/DeleteEvent calls at
// a specific calendar collection. The value may be an absolute URL or a
// path relative to the server.
func (c *CalDAVClient) SetCalendarURL(u string) {
	c.calendarURL = u
}

// CalendarURL returns the currently configured target calendar URL.
func (c *CalDAVClient) CalendarURL() string {
	return c.calendarURL
}

// ListCalendars discovers the calendars accessible to the authenticated
// principal. It chains current-user-principal → calendar-home-set →
// FindCalendars, which is the standard CalDAV discovery flow described in
// RFC 4791 §6 and RFC 5397.
func (c *CalDAVClient) ListCalendars(ctx context.Context) ([]CalendarInfo, error) {
	principal, err := c.client.FindCurrentUserPrincipal(ctx)
	if err != nil {
		return nil, fmt.Errorf("caldav: find current user principal: %w", err)
	}
	homeSet, err := c.client.FindCalendarHomeSet(ctx, principal)
	if err != nil {
		return nil, fmt.Errorf("caldav: find calendar home set: %w", err)
	}
	cals, err := c.client.FindCalendars(ctx, homeSet)
	if err != nil {
		return nil, fmt.Errorf("caldav: find calendars: %w", err)
	}

	out := make([]CalendarInfo, 0, len(cals))
	for _, cal := range cals {
		out = append(out, CalendarInfo{
			Name: cal.Name,
			URL:  c.absoluteURL(cal.Path),
		})
	}
	return out, nil
}

// FetchEvents returns all VEVENT-bearing resources in the configured
// target calendar.
//
// We hand-roll the REPORT request rather than delegating to go-webdav's
// caldav.Client.QueryCalendar because iCloud has a particular quirk:
// when the calendar is empty, iCloud responds with a 207 multistatus
// containing one <response> for the collection itself, in which the
// <calendar-data> property has status 404 Not Found. go-webdav treats
// any property-level 404 as a fatal error, which it isn't in this case
// — the calendar is simply empty. A hand-rolled implementation lets us
// skip <response> entries that lack calendar-data (instead of erroring)
// and skip the collection's own href (since it isn't an event).
func (c *CalDAVClient) FetchEvents(ctx context.Context) ([]RawEvent, error) {
	if c.calendarURL == "" {
		return nil, errors.New("caldav: no calendar URL configured")
	}
	calPath := c.calendarPath()
	resolved := c.absoluteURL(calPath)

	const reportBody = `<?xml version="1.0" encoding="utf-8"?>
<C:calendar-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav">
  <D:prop>
    <D:getetag/>
    <C:calendar-data/>
  </D:prop>
  <C:filter>
    <C:comp-filter name="VCALENDAR">
      <C:comp-filter name="VEVENT"/>
    </C:comp-filter>
  </C:filter>
</C:calendar-query>`

	req, err := http.NewRequestWithContext(ctx, "REPORT", resolved, strings.NewReader(reportBody))
	if err != nil {
		return nil, fmt.Errorf("caldav: build REPORT request: %w", err)
	}
	req.Header.Set("Content-Type", "application/xml; charset=utf-8")
	req.Header.Set("Depth", "1")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("caldav: REPORT %s: %w", calPath, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusMultiStatus {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("caldav: REPORT %s: HTTP %s: %s",
			calPath, resp.Status, strings.TrimSpace(string(body)))
	}

	var ms multiStatusResponse
	if err := xml.NewDecoder(resp.Body).Decode(&ms); err != nil {
		return nil, fmt.Errorf("caldav: decode REPORT response from %s: %w", calPath, err)
	}

	collectionPath := strings.TrimSuffix(calPath, "/")
	out := make([]RawEvent, 0, len(ms.Responses))
	for _, r := range ms.Responses {
		// Skip the collection's own href (iCloud includes it as a
		// "response" with calendar-data missing when the calendar is
		// empty).
		if strings.TrimSuffix(r.Href, "/") == collectionPath {
			continue
		}
		etag, data := r.flatten()
		// Skip entries with no event data (defensive).
		if strings.TrimSpace(data) == "" {
			continue
		}
		out = append(out, RawEvent{
			Href: r.Href,
			Data: []byte(data),
			ETag: strings.Trim(etag, `"`),
		})
	}
	return out, nil
}

// multiStatusResponse is the minimal subset of a CalDAV REPORT response
// we need: a list of <response> elements each carrying an href, an
// etag, and the calendar-data body. Property-level statuses are
// ignored on purpose — see the comment on FetchEvents for why.
type multiStatusResponse struct {
	XMLName   xml.Name              `xml:"DAV: multistatus"`
	Responses []multiStatusResource `xml:"response"`
}

// multiStatusResource captures one <response> in the REPORT result.
// CalDAV servers return propstat groups in different shapes (everything
// in one prop, or one prop per status), and the namespaced
// calendar-data child can't be addressed via Go's `>`-path syntax. The
// ETag and CalendarData fields are walked manually in flatten() below.
type multiStatusResource struct {
	Href     string             `xml:"href"`
	Propstat []multiStatusPstat `xml:"propstat"`
}

type multiStatusPstat struct {
	Prop   multiStatusProp `xml:"prop"`
	Status string          `xml:"status"`
}

type multiStatusProp struct {
	ETag         string             `xml:"getetag"`
	CalendarData calendarDataInline `xml:"urn:ietf:params:xml:ns:caldav calendar-data"`
}

// calendarDataInline captures the inner XML of <calendar-data>. Using
// InnerXML rather than CharData preserves whitespace and any nested
// (escaped) content the iCalendar text might contain.
type calendarDataInline struct {
	Value string `xml:",chardata"`
}

// flatten reduces a multiStatusResource to (etag, calendar-data) by
// scanning all propstat blocks and returning the first non-empty value
// for each.
func (r multiStatusResource) flatten() (etag, data string) {
	for _, ps := range r.Propstat {
		if etag == "" {
			etag = ps.Prop.ETag
		}
		if data == "" {
			data = ps.Prop.CalendarData.Value
		}
	}
	return etag, data
}

// PutEvent uploads a VCALENDAR resource via HTTP PUT. If href is empty, a
// random UUID-named .ics path inside the target calendar is generated. The
// returned etag is taken from the response headers when the server provides
// one (it may be empty for servers that omit it).
func (c *CalDAVClient) PutEvent(ctx context.Context, href string, data []byte) (string, error) {
	if len(data) == 0 {
		return "", errors.New("caldav: empty event data")
	}

	target := href
	if target == "" {
		name, err := randomICSName()
		if err != nil {
			return "", err
		}
		target = joinCalendarPath(c.calendarURL, name)
	}

	resolved := c.absoluteURL(target)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, resolved, bytes.NewReader(data))
	if err != nil {
		return "", fmt.Errorf("caldav: build PUT request: %w", err)
	}
	req.Header.Set("Content-Type", ical.MIMEType)
	req.ContentLength = int64(len(data))

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("caldav: PUT %s: %w", target, err)
	}
	defer resp.Body.Close()
	if err := drainAndCheck(resp); err != nil {
		return "", fmt.Errorf("caldav: PUT %s: %w", target, err)
	}

	etag := resp.Header.Get("ETag")
	if unquoted, err := strconv.Unquote(etag); err == nil {
		etag = unquoted
	}
	return etag, nil
}

// DeleteEvent removes a VCALENDAR resource. If etag is non-empty it is sent
// in an If-Match header so the server can reject the delete if the resource
// has changed since the caller last saw it.
func (c *CalDAVClient) DeleteEvent(ctx context.Context, href, etag string) error {
	if href == "" {
		return errors.New("caldav: href is required for delete")
	}
	resolved := c.absoluteURL(href)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, resolved, nil)
	if err != nil {
		return fmt.Errorf("caldav: build DELETE request: %w", err)
	}
	if etag != "" {
		req.Header.Set("If-Match", quoteETag(etag))
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("caldav: DELETE %s: %w", href, err)
	}
	defer resp.Body.Close()
	if err := drainAndCheck(resp); err != nil {
		return fmt.Errorf("caldav: DELETE %s: %w", href, err)
	}
	return nil
}

// calendarPath returns the path component of the configured calendar URL,
// suitable for passing to go-webdav's caldav.Client methods (which expect
// server-relative paths). If the configured value is already a relative
// path it is returned unchanged. An empty configured value returns "".
//
// go-webdav builds request URLs by joining its endpoint base with the
// supplied path; if an absolute URL is passed it gets pasted on verbatim,
// producing a malformed request like "/http:/host/...". This helper
// strips the scheme/host so the resulting path is well-formed.
func (c *CalDAVClient) calendarPath() string {
	if c.calendarURL == "" {
		return ""
	}
	u, err := url.Parse(c.calendarURL)
	if err != nil || !u.IsAbs() {
		return c.calendarURL
	}
	if u.Path == "" {
		return "/"
	}
	return u.Path
}

// absoluteURL resolves p (which may be a path or absolute URL) against the
// server base URL. Absolute inputs are returned unchanged.
func (c *CalDAVClient) absoluteURL(p string) string {
	if p == "" {
		return ""
	}
	u, err := url.Parse(p)
	if err == nil && u.IsAbs() {
		return p
	}
	if c.baseURL == nil {
		return p
	}
	resolved := *c.baseURL
	resolved.Path = p
	resolved.RawQuery = ""
	resolved.Fragment = ""
	return resolved.String()
}

// joinCalendarPath appends a filename to a calendar URL or path, preserving
// the URL's scheme/host (if any).
func joinCalendarPath(calendarURL, name string) string {
	if calendarURL == "" {
		return name
	}
	if u, err := url.Parse(calendarURL); err == nil && u.IsAbs() {
		u.Path = path.Join(u.Path, name)
		return u.String()
	}
	if strings.HasSuffix(calendarURL, "/") {
		return calendarURL + name
	}
	return calendarURL + "/" + name
}

// randomICSName returns a 16-byte hex-encoded filename ending in .ics.
func randomICSName() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("caldav: generate event name: %w", err)
	}
	return hex.EncodeToString(b[:]) + ".ics", nil
}

// quoteETag returns the ETag wrapped in double quotes if it isn't already.
func quoteETag(etag string) string {
	if strings.HasPrefix(etag, "\"") && strings.HasSuffix(etag, "\"") {
		return etag
	}
	if strings.HasPrefix(etag, "W/") {
		return etag
	}
	return "\"" + etag + "\""
}

// drainAndCheck consumes the response body and converts non-2xx statuses
// into errors. The body is included in the error for easier debugging.
func drainAndCheck(resp *http.Response) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return fmt.Errorf("HTTP %s: %s", resp.Status, strings.TrimSpace(string(body)))
}
