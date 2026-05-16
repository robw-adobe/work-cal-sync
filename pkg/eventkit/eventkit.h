/*
 * eventkit.h — C interface for the macOS EventKit bridge used by Go (cgo).
 *
 * Both `eventkit.m` (the Objective-C implementation) and `eventkit.go`
 * (the Go cgo wrapper) include this header so that struct layouts and
 * function signatures stay in sync.
 *
 * All returned strings are heap-allocated via strdup() and all returned
 * arrays are heap-allocated via calloc(). Callers MUST release them via
 * the matching wcs_free_* functions; do not call free() directly.
 */

#ifndef WCS_EVENTKIT_H
#define WCS_EVENTKIT_H

#ifdef __cplusplus
extern "C" {
#endif

typedef struct {
    char* identifier;   /* EKCalendar.calendarIdentifier */
    char* title;        /* EKCalendar.title */
    char* sourceTitle;  /* EKCalendar.source.title */
} WCSCalendar;

typedef struct {
    char*  externalIdentifier; /* EKEvent.calendarItemExternalIdentifier */
    char*  title;              /* EKEvent.title       — empty string if nil */
    char*  notes;              /* EKEvent.notes       — empty string if nil */
    char*  location;           /* EKEvent.location    — empty string if nil */
    double startUnix;          /* EKEvent.startDate.timeIntervalSince1970 */
    double endUnix;            /* EKEvent.endDate.timeIntervalSince1970 */
    double lastModifiedUnix;   /* EKEvent.lastModifiedDate.timeIntervalSince1970 */
    int    isAllDay;           /* 0 or 1 */
} WCSEvent;

/*
 * Request EventKit access. Blocks until the system grants/denies access or
 * the timeout (seconds) elapses. Returns 1 on full-access granted, 0 on
 * denial or timeout. Uses requestFullAccessToEventsWithCompletion: on
 * macOS 14+; falls back to requestAccessToEntityType:completion: on
 * earlier systems.
 */
int wcs_request_access(double timeoutSeconds);

/*
 * Returns the raw EKAuthorizationStatus int:
 *   0 = NotDetermined
 *   1 = Restricted
 *   2 = Denied
 *   3 = FullAccess (formerly Authorized)
 *   4 = WriteOnly  (macOS 14+ only)
 */
int wcs_authorization_status(void);

/*
 * Returns a heap-allocated array of WCSCalendar entries for Exchange/O365
 * calendars (source.sourceType == EKSourceTypeExchange == 1). Calendars
 * named "birthdays", "holidays", or "united states holidays" (case-insensitive)
 * are excluded. Sets *outCount to the number of entries (0 on empty/error).
 * Returns NULL when no calendars match. Caller must free with
 * wcs_free_calendars.
 */
WCSCalendar* wcs_list_exchange_calendars(int* outCount);

/* Releases the array and all strdup'd strings inside each entry. */
void wcs_free_calendars(WCSCalendar* arr, int count);

/*
 * Returns a heap-allocated array of WCSEvent entries for events in the
 * calendar with the given identifier between startUnix and endUnix.
 * Events without a calendarItemExternalIdentifier are skipped (matching
 * the Python implementation). Sets *outCount; returns NULL on no matches
 * or unknown calendar identifier. Caller must free with wcs_free_events.
 */
WCSEvent* wcs_fetch_events(const char* calendarIdentifier,
                           double startUnix,
                           double endUnix,
                           int* outCount);

/* Releases the array and all strdup'd strings inside each entry. */
void wcs_free_events(WCSEvent* arr, int count);

/*
 * Change-notification helpers for EKEventStoreChangedNotification.
 *
 * Threading model: a small Objective-C observer registered against the
 * shared EKEventStore increments a counter every time EventKit posts the
 * "store changed" notification. wcs_change_count() returns the current
 * counter value. wcs_wait_for_change() blocks until the counter exceeds
 * the value the caller saw last (or until timeoutSeconds elapses), then
 * returns the new value.
 *
 * This polling/waiting model — rather than a callback function pointer
 * back into Go — avoids the Go-routine-from-arbitrary-thread issues that
 * cgo callbacks introduce. Callers can either poll wcs_change_count()
 * from a ticker or block in wcs_wait_for_change() from a worker
 * goroutine.
 */

/*
 * Idempotent. Registers the observer the first time it is called; safe
 * to call repeatedly. Returns the current change count, which begins at
 * zero before any change has been observed.
 */
unsigned long long wcs_change_count(void);

/*
 * Block until the change counter has incremented past `lastSeen`, or
 * until `timeoutSeconds` have elapsed. Returns the current counter
 * value. If the counter has already moved past `lastSeen` when the
 * function is called, it returns immediately.
 *
 * Setting timeoutSeconds <= 0 disables the timeout (waits forever).
 *
 * The observer is registered on first call so callers do not need a
 * separate "start observing" step.
 */
unsigned long long wcs_wait_for_change(unsigned long long lastSeen, double timeoutSeconds);

#ifdef __cplusplus
}
#endif

#endif /* WCS_EVENTKIT_H */
