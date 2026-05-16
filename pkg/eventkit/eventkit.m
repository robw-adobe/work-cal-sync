/*
 * eventkit.m — Objective-C bridge to the macOS EventKit framework.
 *
 * This file is compiled by cgo on darwin only; the Go side adds the
 * required `#cgo` directives. The implementation mirrors the behaviour of
 * the Python script's request_eventkit_access, get_exchange_calendars and
 * fetch_work_events functions.
 *
 * Compiled with -fobjc-arc by cgo's default flags on darwin.
 */

#import <EventKit/EventKit.h>
#import <Foundation/Foundation.h>

#include <stdlib.h>
#include <string.h>
#include <errno.h>
#include <sys/time.h>

#include "eventkit.h"

/* ── Helpers ──────────────────────────────────────────────────────────── */

/*
 * A single EKEventStore is shared across all calls. The store is
 * thread-safe enough for our usage (single-threaded calls from Go) and
 * keeping it alive avoids re-prompting for permissions and avoids
 * re-establishing internal state on every call.
 */
static EKEventStore* WCSSharedStore(void) {
    static EKEventStore* sharedStore = nil;
    static dispatch_once_t onceToken;
    dispatch_once(&onceToken, ^{
        sharedStore = [[EKEventStore alloc] init];
    });
    return sharedStore;
}

/*
 * Returns a heap copy (strdup) of the UTF-8 encoding of `s`, or strdup("")
 * when `s` is nil. Never returns NULL — the Go side can rely on every
 * pointer being a valid C string that needs to be free()'d.
 */
static char* WCSDupString(NSString* s) {
    const char* utf8 = (s != nil) ? [s UTF8String] : "";
    if (utf8 == NULL) {
        utf8 = "";
    }
    return strdup(utf8);
}

/* ── Authorization ────────────────────────────────────────────────────── */

int wcs_authorization_status(void) {
    return (int)[EKEventStore authorizationStatusForEntityType:EKEntityTypeEvent];
}

int wcs_request_access(double timeoutSeconds) {
    EKEventStore* store = WCSSharedStore();

    /*
     * Short-circuit on already-decided states so we don't issue a
     * permission request that the OS will silently swallow:
     *
     *   3 (FullAccess / legacy Authorized) → granted, return 1.
     *   1 (Restricted) or 2 (Denied)       → return 0 immediately;
     *                                        the user must change the
     *                                        decision in System Settings.
     *
     * Only status 0 (NotDetermined) and 4 (WriteOnly, macOS 14+) fall
     * through to the actual request, where the prompt may appear.
     */
    EKAuthorizationStatus current =
        [EKEventStore authorizationStatusForEntityType:EKEntityTypeEvent];
    if ((int)current == 3) {
        return 1;
    }
    if ((int)current == 1 || (int)current == 2) {
        return 0;
    }

    dispatch_semaphore_t sem = dispatch_semaphore_create(0);
    __block BOOL granted = NO;

    void (^completion)(BOOL, NSError*) = ^(BOOL g, NSError* error) {
        (void)error;
        granted = g;
        dispatch_semaphore_signal(sem);
    };

    /*
     * Prefer requestFullAccessToEventsWithCompletion: (macOS 14+).
     * Use the runtime to look it up so this code compiles against older
     * SDKs too — same approach the Python script uses with hasattr().
     */
    SEL fullAccessSel = NSSelectorFromString(@"requestFullAccessToEventsWithCompletion:");
    if ([store respondsToSelector:fullAccessSel]) {
        typedef void (*RequestFullAccessFn)(id, SEL, void (^)(BOOL, NSError*));
        IMP imp = [store methodForSelector:fullAccessSel];
        RequestFullAccessFn fn = (RequestFullAccessFn)imp;
        fn(store, fullAccessSel, completion);
    } else {
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
        [store requestAccessToEntityType:EKEntityTypeEvent completion:completion];
#pragma clang diagnostic pop
    }

    dispatch_time_t deadline = dispatch_time(
        DISPATCH_TIME_NOW,
        (int64_t)(timeoutSeconds * (double)NSEC_PER_SEC));
    long waitResult = dispatch_semaphore_wait(sem, deadline);
    if (waitResult != 0) {
        return 0; /* timeout */
    }
    return granted ? 1 : 0;
}

/* ── Calendars ────────────────────────────────────────────────────────── */

WCSCalendar* wcs_list_exchange_calendars(int* outCount) {
    if (outCount) {
        *outCount = 0;
    }

    EKEventStore* store = WCSSharedStore();
    NSArray<EKCalendar*>* allCalendars =
        [store calendarsForEntityType:EKEntityTypeEvent];

    NSSet<NSString*>* excluded = [NSSet setWithObjects:
                                  @"birthdays",
                                  @"holidays",
                                  @"united states holidays",
                                  nil];

    NSMutableArray<EKCalendar*>* matching = [NSMutableArray array];
    for (EKCalendar* cal in allCalendars) {
        if (cal.source == nil) {
            continue;
        }
        if (cal.source.sourceType != EKSourceTypeExchange) {
            continue;
        }
        NSString* title = cal.title ?: @"";
        if ([excluded containsObject:[title lowercaseString]]) {
            continue;
        }
        [matching addObject:cal];
    }

    NSUInteger count = matching.count;
    if (count == 0) {
        return NULL;
    }

    WCSCalendar* arr = (WCSCalendar*)calloc(count, sizeof(WCSCalendar));
    if (arr == NULL) {
        return NULL;
    }
    for (NSUInteger i = 0; i < count; i++) {
        EKCalendar* cal = matching[i];
        arr[i].identifier  = WCSDupString(cal.calendarIdentifier);
        arr[i].title       = WCSDupString(cal.title);
        arr[i].sourceTitle = WCSDupString(cal.source.title);
    }
    if (outCount) {
        *outCount = (int)count;
    }
    return arr;
}

void wcs_free_calendars(WCSCalendar* arr, int count) {
    if (arr == NULL) {
        return;
    }
    for (int i = 0; i < count; i++) {
        free(arr[i].identifier);
        free(arr[i].title);
        free(arr[i].sourceTitle);
    }
    free(arr);
}

/* ── Events ───────────────────────────────────────────────────────────── */

WCSEvent* wcs_fetch_events(const char* calendarIdentifier,
                           double startUnix,
                           double endUnix,
                           int* outCount) {
    if (outCount) {
        *outCount = 0;
    }
    if (calendarIdentifier == NULL) {
        return NULL;
    }

    EKEventStore* store = WCSSharedStore();
    NSString* identStr = [NSString stringWithUTF8String:calendarIdentifier];
    if (identStr == nil) {
        return NULL;
    }
    EKCalendar* calendar = [store calendarWithIdentifier:identStr];
    if (calendar == nil) {
        return NULL;
    }

    NSDate* startDate = [NSDate dateWithTimeIntervalSince1970:startUnix];
    NSDate* endDate   = [NSDate dateWithTimeIntervalSince1970:endUnix];
    NSPredicate* predicate =
        [store predicateForEventsWithStartDate:startDate
                                       endDate:endDate
                                     calendars:@[calendar]];
    NSArray<EKEvent*>* events = [store eventsMatchingPredicate:predicate];
    if (events == nil) {
        return NULL;
    }

    /* Mirror Python: skip events with no externalIdentifier. */
    NSMutableArray<EKEvent*>* kept = [NSMutableArray array];
    for (EKEvent* ev in events) {
        NSString* extID = ev.calendarItemExternalIdentifier;
        if (extID != nil && extID.length > 0) {
            [kept addObject:ev];
        }
    }

    NSUInteger count = kept.count;
    if (count == 0) {
        return NULL;
    }

    WCSEvent* arr = (WCSEvent*)calloc(count, sizeof(WCSEvent));
    if (arr == NULL) {
        return NULL;
    }
    for (NSUInteger i = 0; i < count; i++) {
        EKEvent* ev = kept[i];
        arr[i].externalIdentifier = WCSDupString(ev.calendarItemExternalIdentifier);
        arr[i].title              = WCSDupString(ev.title);
        arr[i].notes              = WCSDupString(ev.notes);
        arr[i].location           = WCSDupString(ev.location);
        arr[i].startUnix          = (ev.startDate != nil)
                                        ? [ev.startDate timeIntervalSince1970]
                                        : 0.0;
        arr[i].endUnix            = (ev.endDate != nil)
                                        ? [ev.endDate timeIntervalSince1970]
                                        : 0.0;
        arr[i].lastModifiedUnix   = (ev.lastModifiedDate != nil)
                                        ? [ev.lastModifiedDate timeIntervalSince1970]
                                        : 0.0;
        arr[i].isAllDay           = ev.isAllDay ? 1 : 0;
    }
    if (outCount) {
        *outCount = (int)count;
    }
    return arr;
}

void wcs_free_events(WCSEvent* arr, int count) {
    if (arr == NULL) {
        return;
    }
    for (int i = 0; i < count; i++) {
        free(arr[i].externalIdentifier);
        free(arr[i].title);
        free(arr[i].notes);
        free(arr[i].location);
    }
    free(arr);
}

/* ── Change notifications ─────────────────────────────────────────────── */

/*
 * EKEventStoreChangedNotification fires from EventKit's internal queue
 * on an arbitrary thread, but we never need to do real work in the
 * handler — only bump a counter and wake any thread blocked in
 * wcs_wait_for_change. A pthread mutex + condvar are the simplest
 * primitives that give us "many waiters, one signal" with timed waits.
 *
 * The counter is the synchronization point: callers pass in the last
 * value they observed and we wake them when our counter exceeds it.
 * That makes the API safe against missed wakeups (no event lost between
 * "I just processed change N" and "now I'm calling wait again") and
 * supports multiple concurrent waiters trivially.
 */

#import <pthread.h>

static pthread_mutex_t       gChangeMutex = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t        gChangeCond  = PTHREAD_COND_INITIALIZER;
static unsigned long long    gChangeCount = 0;
static dispatch_once_t       gObserverOnce;
static id                    gChangeObserver = nil; /* keep a strong ref */

static void WCSEnsureChangeObserver(void) {
    dispatch_once(&gObserverOnce, ^{
        EKEventStore* store = WCSSharedStore();
        gChangeObserver = [[NSNotificationCenter defaultCenter]
            addObserverForName:EKEventStoreChangedNotification
                        object:store
                         queue:nil
                    usingBlock:^(NSNotification* note) {
                        (void)note;
                        pthread_mutex_lock(&gChangeMutex);
                        gChangeCount++;
                        pthread_cond_broadcast(&gChangeCond);
                        pthread_mutex_unlock(&gChangeMutex);
                    }];
    });
}

unsigned long long wcs_change_count(void) {
    WCSEnsureChangeObserver();
    pthread_mutex_lock(&gChangeMutex);
    unsigned long long n = gChangeCount;
    pthread_mutex_unlock(&gChangeMutex);
    return n;
}

unsigned long long wcs_wait_for_change(unsigned long long lastSeen,
                                       double timeoutSeconds) {
    WCSEnsureChangeObserver();

    pthread_mutex_lock(&gChangeMutex);
    if (gChangeCount > lastSeen) {
        unsigned long long n = gChangeCount;
        pthread_mutex_unlock(&gChangeMutex);
        return n;
    }

    if (timeoutSeconds <= 0) {
        while (gChangeCount <= lastSeen) {
            pthread_cond_wait(&gChangeCond, &gChangeMutex);
        }
    } else {
        struct timespec deadline;
#if defined(__APPLE__)
        struct timeval tv;
        gettimeofday(&tv, NULL);
        deadline.tv_sec  = tv.tv_sec;
        deadline.tv_nsec = (long)tv.tv_usec * 1000L;
#else
        clock_gettime(CLOCK_REALTIME, &deadline);
#endif
        long whole = (long)timeoutSeconds;
        long nano  = (long)((timeoutSeconds - (double)whole) * 1.0e9);
        deadline.tv_sec += whole;
        deadline.tv_nsec += nano;
        if (deadline.tv_nsec >= 1000000000L) {
            deadline.tv_sec  += deadline.tv_nsec / 1000000000L;
            deadline.tv_nsec %= 1000000000L;
        }
        while (gChangeCount <= lastSeen) {
            int rc = pthread_cond_timedwait(&gChangeCond, &gChangeMutex, &deadline);
            if (rc == ETIMEDOUT) break;
        }
    }
    unsigned long long n = gChangeCount;
    pthread_mutex_unlock(&gChangeMutex);
    return n;
}
